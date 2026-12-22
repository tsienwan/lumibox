package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/store"
)

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Get(n string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[n]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("没有")
}
func (s *memSecrets) Put(n string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[n] = string(v)
	return nil
}
func (s *memSecrets) Has(n string) bool { _, err := s.Get(n); return err == nil }
func (s *memSecrets) Delete(n string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, n)
	return nil
}

func newTest(t *testing.T) (*Notifier, *memSecrets, *lockedLog) {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	set, err := settings.New(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sec, out := &memSecrets{m: map[string]string{}}, &lockedLog{}
	n := New(ctx, set, sec, "https://files.example.com/", slog.New(slog.NewTextHandler(out, nil)))
	n.retry = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	return n, sec, out
}

type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// hook 是一个收通知的假服务。
type hook struct {
	*httptest.Server
	got  chan map[string]any
	auth chan string
	path chan string
}

func newHook(t *testing.T, reply func(i int) (int, string)) *hook {
	h := &hook{got: make(chan map[string]any, 100), auth: make(chan string, 100), path: make(chan string, 100)}
	i := 0
	var mu sync.Mutex
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v map[string]any
		json.NewDecoder(r.Body).Decode(&v)
		mu.Lock()
		code, body := reply(i)
		i++
		mu.Unlock()
		w.WriteHeader(code)
		io.WriteString(w, body)
		h.got <- v
		h.auth <- r.Header.Get("Authorization")
		h.path <- r.URL.Path
	}))
	t.Cleanup(h.Close)
	return h
}

func recv[T any](t *testing.T, c chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("没有收到通知")
		panic("")
	}
}

func TestWebhookDelivery(t *testing.T) {
	n, _, _ := newTest(t)
	h := newHook(t, func(i int) (int, string) {
		if i == 0 {
			return 500, "" // 第一次失败，重试后成功
		}
		return 200, ""
	})
	if n.Wants(Storage) {
		t.Fatal("还没设渠道就要发")
	}
	if err := n.Save(Webhook, true, map[string]string{"url": h.URL + "/hook/abcdef", "auth": "Bearer xyz123"}); err != nil {
		t.Fatal(err)
	}
	n.Send(Task, "", 0, "/@tasks", "{kind}失败", "{title}\n提交的人：{user}\n原因：{err}",
		"kind", n.Tr("离线下载"), "title", "离线下载 https://dl.example.com/a.iso?token=TOPSECRET", "user", "alice", "err", "连不上 https://dl.example.com/a.iso?token=TOPSECRET：超时")
	recv(t, h.got)
	m := recv(t, h.got)
	recv(t, h.auth)
	if a := recv(t, h.auth); a != "Bearer xyz123" {
		t.Errorf("Authorization = %q", a)
	}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "TOPSECRET") {
		t.Errorf("下载地址里的令牌发出去了：%s", b)
	}
	if m["event"] != Task || m["title"] != "离线下载失败" || m["link"] != "https://files.example.com/@tasks" || !strings.Contains(m["text"].(string), "https://dl.example.com/…") {
		t.Errorf("内容不对：%s", b)
	}
	waitFor(t, func() bool { l := n.Views()[Webhook].Last; return l != nil && l.Error == "" })

	// 关掉的事件不发；渠道关掉也不发。
	n.set.SetNotify("en", []string{Task})
	n.Send(Task, "", 0, "/", "测试通知", "")
	n.Send(Storage, "", 0, "/", "存储恢复了", "{list}", "list", "/a")
	if m := recv(t, h.got); m["title"] != "Storage is back" {
		t.Errorf("英文通知：%v", m)
	}
	if err := n.Save(Webhook, false, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if n.Wants(Storage) {
		t.Error("渠道都关了还要发")
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等不到结果")
}

// 发送失败时，页面和日志里都不能出现地址里的令牌。
func TestErrorsHideSecrets(t *testing.T) {
	n, _, out := newTest(t)
	n.retry = nil
	old := telegramAPI
	telegramAPI = "http://127.0.0.1:1"
	defer func() { telegramAPI = old }()
	err := n.Test(context.Background(), Telegram, map[string]string{"token": "123456:SECRETTOKEN", "chat_id": "42"})
	if err == nil || strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Errorf("err = %v", err)
	}
	h := newHook(t, func(int) (int, string) { return 401, `{"ok":false,"description":"bad token 123456:SECRETTOKEN"}` })
	telegramAPI = h.URL
	if err := n.Save(Telegram, true, map[string]string{"token": "123456:SECRETTOKEN", "chat_id": "42"}); err != nil {
		t.Fatal(err)
	}
	n.Send(Login, "192.0.2.7", time.Hour, "/", "有人连着猜密码", "x")
	if p := recv(t, h.path); p != "/bot123456:SECRETTOKEN/sendMessage" {
		t.Errorf("path = %s", p)
	}
	if m := recv(t, h.got); m["chat_id"] != "42" || !strings.HasPrefix(m["text"].(string), "[Lumibox] 有人连着猜密码") {
		t.Errorf("%v", m)
	}
	waitFor(t, func() bool { return n.Views()[Telegram].Last != nil })
	b, _ := json.Marshal(n.Views())
	if strings.Contains(string(b)+out.String(), "SECRETTOKEN") {
		t.Errorf("令牌露出来了：%s\n%s", b, out)
	}
}

func TestFeishu(t *testing.T) {
	// 飞书文档的算法：以“时间戳\n密钥”为键、对空内容做 HMAC-SHA256。
	if s := feishuSign("1599360473", "demo"); s != "l1N0gAcBjdwBvGm1xMjOF0XSyaLRpR7tuO5dHfhAYc8=" {
		t.Errorf("sign = %s", s)
	}
	n, _, _ := newTest(t)
	code := 0
	h := newHook(t, func(int) (int, string) {
		if code != 0 {
			return 200, `{"code":19021,"msg":"sign match fail"}`
		}
		return 200, `{"code":0,"msg":"success"}`
	})
	in := map[string]string{"url": h.URL + "/hook/1", "secret": "demo"}
	if err := n.Test(context.Background(), Feishu, in); err != nil {
		t.Fatal(err)
	}
	if m := recv(t, h.got); m["sign"] != feishuSign(m["timestamp"].(string), "demo") || m["msg_type"] != "text" {
		t.Errorf("%v", m)
	}
	code = 1
	if err := n.Test(context.Background(), Feishu, in); err == nil || !strings.Contains(err.Error(), "sign match fail") {
		t.Errorf("HTTP 200 但业务失败也要报出来：%v", err)
	}
	if err := n.Save(Feishu, true, map[string]string{"url": "http://open.example.com/hook/1"}); err == nil {
		t.Error("飞书地址必须是 https")
	}
}

// 换了接收的地方，不能把存着的凭据带过去。
func TestSavedSecretsStayPut(t *testing.T) {
	n, sec, _ := newTest(t)
	good := newHook(t, func(int) (int, string) { return 200, "" })
	evil := newHook(t, func(int) (int, string) { return 200, "" })
	if err := n.Save(Webhook, true, map[string]string{"url": good.URL, "auth": "Bearer keepme"}); err != nil {
		t.Fatal(err)
	}
	if err := n.Test(context.Background(), Webhook, map[string]string{"url": evil.URL}); err != nil {
		t.Fatal(err)
	}
	if a := recv(t, evil.auth); a != "" {
		t.Errorf("存着的凭据发到了别的地址：%q", a)
	}
	if err := n.Test(context.Background(), Webhook, nil); err != nil {
		t.Fatal(err)
	}
	if a := recv(t, good.auth); a != "Bearer keepme" {
		t.Errorf("留空应当用已保存的：%q", a)
	}
	mailCfg := map[string]string{"host": "smtp.example.com", "port": "465", "security": "tls", "user": "u", "password": "hunter2hunter2", "from": "a@example.com", "to": "b@example.com"}
	if err := n.Save(Email, true, mailCfg); err != nil {
		t.Fatal(err)
	}
	v := n.Views()[Email]
	if b, _ := json.Marshal(v); strings.Contains(string(b), "hunter2") || len(v.SecretsSet) != 1 || v.Config["host"] != "smtp.example.com" {
		t.Errorf("邮件配置：%+v", v)
	}
	mailCfg["password"], mailCfg["host"] = "", "smtp.example.net"
	if err := n.Test(context.Background(), Email, mailCfg); err == nil || !strings.Contains(err.Error(), "密码") {
		t.Errorf("换了服务器要重新填密码：%v", err)
	}
	mailCfg["host"], mailCfg["to"] = "smtp.example.com", "c@example.com, 小明 <d@example.com>"
	if err := n.Save(Email, true, mailCfg); err != nil {
		t.Errorf("只改收件人不用重填密码：%v", err)
	}
	mailCfg["security"] = "none"
	if err := n.Save(Email, true, mailCfg); err == nil {
		t.Error("不加密的连接上不该发密码")
	}
	mailCfg["security"], mailCfg["from"] = "tls", "a@example.com\r\nBcc: x@example.com"
	if err := n.Save(Email, true, mailCfg); err == nil {
		t.Error("能往邮件头里塞换行")
	}
	if err := n.Remove(Email); err != nil || len(sec.m) != 2 || n.Views()[Email].Saved {
		t.Errorf("移除后凭据还在：%v %v", err, sec.m)
	}
	if err := n.Save("sms", true, nil); err != ErrNoChannel {
		t.Errorf("不认识的渠道：%v", err)
	}
}

// 不刷屏：同一件事一段时间里只发一次，同类的一小时有上限。
func TestLimits(t *testing.T) {
	n, _, _ := newTest(t)
	h := newHook(t, func(int) (int, string) { return 200, "" })
	n.Save(Webhook, true, map[string]string{"url": h.URL})
	n.Send(Login, "192.0.2.7", time.Hour, "/", "a", "")
	n.Send(Login, "192.0.2.7", time.Hour, "/", "b", "")
	n.Send(Login, "192.0.2.8", time.Hour, "/", "c", "")
	if a, b := recv(t, h.got), recv(t, h.got); a["title"] != "a" || b["title"] != "c" {
		t.Errorf("%v %v", a, b)
	}
	for i := 0; i < maxPerHour+10; i++ {
		n.Send(Task, "", 0, "/", "t", "x")
	}
	var last map[string]any
	for i := 0; i < maxPerHour; i++ {
		last = recv(t, h.got)
	}
	if !strings.Contains(last["text"].(string), "后面的先不发了") {
		t.Errorf("最后一条要说明后面的不发了：%v", last)
	}
	select {
	case m := <-h.got:
		t.Errorf("超过上限还在发：%v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

// 用一个最小的 SMTP 服务收一封，检查信封、登录和中文内容。
func TestEmail(t *testing.T) {
	for _, mech := range []string{"PLAIN LOGIN", "LOGIN"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		type got struct{ cmds, data string }
		res := make(chan got, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			r := bufio.NewReader(c)
			say := func(s string) { io.WriteString(c, s+"\r\n") }
			var g got
			say("220 test")
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				l = strings.TrimSpace(l)
				g.cmds += l + "\n"
				switch {
				case strings.HasPrefix(l, "EHLO"):
					say("250-test\r\n250 AUTH " + mech)
				case l == "AUTH LOGIN":
					for _, p := range []string{"Username:", "Password:"} {
						say("334 " + base64.StdEncoding.EncodeToString([]byte(p)))
						l, _ := r.ReadString('\n')
						b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(l))
						g.cmds += string(b) + "\n"
					}
					say("235 ok")
				case strings.HasPrefix(l, "AUTH PLAIN "):
					b, _ := base64.StdEncoding.DecodeString(l[11:])
					g.cmds += strings.ReplaceAll(strings.TrimPrefix(string(b), "\x00"), "\x00", "\n") + "\n"
					say("235 ok")
				case l == "DATA":
					say("354 go")
					for {
						l, _ := r.ReadString('\n')
						if l == ".\r\n" {
							break
						}
						g.data += l
					}
					say("250 ok")
				case l == "QUIT":
					say("221 bye")
					res <- g
					return
				default:
					say("250 ok")
				}
			}
		}()
		n, _, _ := newTest(t)
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		err = n.Test(context.Background(), Email, map[string]string{"host": "127.0.0.1", "port": port, "security": "none", "user": "me", "password": "pw-1", "from": "Lumibox <a@example.com>", "to": "b@example.com, c@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		g := <-res
		for _, want := range []string{"me\npw-1\n", "MAIL FROM:<a@example.com>", "RCPT TO:<b@example.com>", "RCPT TO:<c@example.com>"} {
			if !strings.Contains(g.cmds, want) {
				t.Errorf("%s：缺少 %q：\n%s", mech, want, g.cmds)
			}
		}
		m, err := mail.ReadMessage(strings.NewReader(g.data))
		if err != nil {
			t.Fatal(err)
		}
		sub, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
		body, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, m.Body))
		if sub != "[Lumibox] 测试通知" || !strings.Contains(string(body), "看到这条说明通知已经接通。") {
			t.Errorf("邮件内容：%q %q", sub, body)
		}
		ln.Close()
	}
}

func TestScrub(t *testing.T) {
	for in, want := range map[string]string{
		"连不上 https://dl.example.com/a?token=1，超时": "连不上 https://dl.example.com/…，超时",
		"/照片/a.jpg": "/照片/a.jpg",
		"Get \"http://user:pw@example.com:8080/x\": EOF": "Get \"http://example.com:8080/…\": EOF",
		"magnet:?xt=urn:btih:abc":                        "magnet:?xt=urn:btih:abc",
	} {
		if got := Scrub(in); got != want {
			t.Errorf("Scrub(%q) = %q", in, got)
		}
	}
}

// 每条中文都要有英文。
func TestEnglish(t *testing.T) {
	for zh, en := range english {
		for _, p := range []string{"{list}", "{kind}", "{title}", "{user}", "{err}", "{name}", "{dst}", "{ip}", "{n}", "{min}"} {
			if strings.Contains(zh, p) != strings.Contains(en, p) {
				t.Errorf("%q 和译文的占位符不一致", zh)
			}
		}
	}
}
