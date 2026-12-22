package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/settings"
)

// 渠道。
const (
	Webhook  = "webhook"
	Telegram = "telegram"
	Feishu   = "feishu"
	Email    = "email"
)

// Channels 是全部渠道，按页面上的顺序。
var Channels = []string{Webhook, Telegram, Feishu, Email}

// ErrNoChannel 表示没有这种渠道。
var ErrNoChannel = errors.New("没有这种通知渠道")

type field struct {
	Name     string
	Secret   bool
	Required bool
}

type channel struct {
	fields []field
	// moved 报告这次填写是不是换了接收的地方。换了就不能再用存着的凭据：不然拿到管理员会话的人
	// 把地址改成自己的，就能把存着的密码骗出来。
	moved func(saved, in map[string]string) bool
	check func(cfg map[string]string) error
	send  func(ctx context.Context, cfg map[string]string, m Message) error
}

// lookup 返回一种渠道的定义；每台设备的推送各是一个渠道，共用一份。
func lookup(name string) (channel, bool) {
	if IsPush(name) {
		return pushChannel, true
	}
	ch, ok := channels[name]
	return ch, ok
}

// pushChannel 是一台设备的推送（见 webpush.go）。gone 记着推送服务说它已经失效。
var pushChannel = channel{
	fields: []field{{"device", false, true}, {"gone", false, false}, {"endpoint", true, true}, {"p256dh", true, true}, {"auth", true, true}},
	moved:  func(_, in map[string]string) bool { return in["endpoint"] != "" },
	check:  checkPush,
}

var channels = map[string]channel{
	Webhook: {
		// 地址本身常常就是凭据（带令牌的路径或参数），所以也放凭据库。
		fields: []field{{"url", true, true}, {"auth", true, false}},
		moved:  func(_, in map[string]string) bool { return in["url"] != "" },
		check:  func(c map[string]string) error { return checkURL(c["url"], true) },
		send:   sendWebhook,
	},
	Telegram: {
		fields: []field{{"token", true, true}, {"chat_id", false, true}},
		moved:  func(_, _ map[string]string) bool { return false },
		check: func(c map[string]string) error {
			if id, _, ok := strings.Cut(c["token"], ":"); !ok || !digits(id) || strings.ContainsAny(c["token"], "/?# ") {
				return errors.New("Bot Token 的格式不对，应该是“数字:字母”的样子")
			}
			return nil
		},
		send: sendTelegram,
	},
	Feishu: {
		fields: []field{{"url", true, true}, {"secret", true, false}},
		moved:  func(_, in map[string]string) bool { return in["url"] != "" },
		check:  func(c map[string]string) error { return checkURL(c["url"], false) },
		send:   sendFeishu,
	},
	Email: {
		fields: []field{{"host", false, true}, {"port", false, true}, {"security", false, true}, {"user", false, false}, {"password", true, false}, {"from", false, true}, {"to", false, true}},
		moved:  func(saved, in map[string]string) bool { return in["host"] != saved["host"] || in["user"] == "" },
		check:  checkEmail,
		send:   sendEmail,
	},
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// checkURL 检查接收地址：https，或者（plain 为真时）局域网里常见的 http。
func checkURL(raw string, plain bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("地址要以 https:// 或 http:// 开头")
	}
	if u.Scheme == "http" && !plain && !loopback(u.Hostname()) {
		return errors.New("地址必须是 https")
	}
	return nil
}

func loopback(h string) bool {
	ip := net.ParseIP(h)
	return h == "localhost" || (ip != nil && ip.IsLoopback())
}

func checkEmail(c map[string]string) error {
	if p, err := strconv.Atoi(c["port"]); err != nil || p < 1 || p > 65535 {
		return errors.New("端口不对")
	}
	if strings.ContainsAny(c["host"], "/: ") {
		return errors.New("邮件服务器只填主机名，不带协议和端口")
	}
	switch c["security"] {
	case "tls", "starttls":
	case "none":
		if c["password"] != "" && !loopback(c["host"]) {
			return errors.New("不加密的连接上不能发送密码，请选 TLS 或 STARTTLS")
		}
	default:
		return errors.New("加密方式不对")
	}
	if c["user"] != "" && c["password"] == "" {
		return errors.New("请填写邮箱密码或授权码")
	}
	if _, err := mail.ParseAddress(c["from"]); err != nil {
		return errors.New("发件人不是邮箱地址")
	}
	if _, err := mail.ParseAddressList(c["to"]); err != nil {
		return errors.New("收件人不是邮箱地址，多个用逗号隔开")
	}
	return nil
}

// ---- 配置 ----

func secretName(ch, field string) string { return "notify/" + ch + "/" + field }

// config 把凭据库里的凭据补进配置，只在发送前取。
func (n *Notifier) config(name string, plain map[string]string) map[string]string {
	cfg := map[string]string{}
	ch, _ := lookup(name)
	for _, f := range ch.fields {
		if !f.Secret {
			cfg[f.Name] = plain[f.Name]
		} else if b, err := n.secrets.Get(secretName(name, f.Name)); err == nil {
			cfg[f.Name] = string(b)
		}
	}
	return cfg
}

// merge 把填写的内容和已经保存的凭据合起来并检查。凭据留空表示不改；换了接收地址的要重新填。
func (n *Notifier) merge(name string, in map[string]string) (map[string]string, error) {
	ch, ok := lookup(name)
	if !ok {
		return nil, ErrNoChannel
	}
	cfg := map[string]string{}
	if saved := n.set.Notify().Channels[name].Config; !ch.moved(saved, in) {
		cfg = n.config(name, saved)
	}
	for _, f := range ch.fields {
		if v := strings.TrimSpace(in[f.Name]); v != "" || !f.Secret {
			cfg[f.Name] = v
		}
		if strings.ContainsAny(cfg[f.Name], "\r\n") {
			return nil, errors.New("内容里不能有换行")
		}
		if f.Required && cfg[f.Name] == "" {
			return nil, errors.New("请把必填的内容填完整")
		}
	}
	if IsPush(name) && pushName(cfg["endpoint"]) != name {
		return nil, errors.New("推送地址和设备对不上")
	}
	return cfg, ch.check(cfg)
}

// View 是给页面看的渠道配置：凭据只说有没有。
type View struct {
	Enabled    bool              `json:"enabled"`
	Saved      bool              `json:"saved"`
	Config     map[string]string `json:"config"`
	SecretsSet []string          `json:"secrets_set"`
	Host       string            `json:"host"` // 接收地址的主机名（地址本身不回显）
	Last       *Result           `json:"last,omitempty"`
}

// Views 返回全部渠道的配置。
func (n *Notifier) Views() map[string]View {
	saved := n.set.Notify().Channels
	out := map[string]View{}
	names := slices.Clone(Channels)
	for name := range saved {
		if IsPush(name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		ch, _ := lookup(name)
		c, ok := saved[name]
		v := View{Enabled: c.Enabled, Saved: ok, Config: map[string]string{}, SecretsSet: []string{}}
		for _, f := range ch.fields {
			switch {
			case !f.Secret:
				v.Config[f.Name] = c.Config[f.Name]
			case n.secrets.Has(secretName(name, f.Name)):
				v.SecretsSet = append(v.SecretsSet, f.Name)
			}
		}
		for _, f := range []string{"url", "endpoint"} {
			if !ok || !slices.Contains(v.SecretsSet, f) {
				continue
			}
			if u, err := url.Parse(n.config(name, nil)[f]); err == nil {
				v.Host = u.Hostname()
			}
		}
		n.mu.Lock()
		if r, sent := n.last[name]; ok && sent {
			v.Last = &r
		}
		n.mu.Unlock()
		out[name] = v
	}
	return out
}

// Save 保存一个渠道。
func (n *Notifier) Save(name string, enabled bool, in map[string]string) error {
	cfg, err := n.merge(name, in)
	if err != nil {
		return err
	}
	saved := n.set.Notify().Channels
	if _, old := saved[name]; IsPush(name) && !old {
		devices := 0
		for k := range saved {
			if IsPush(k) {
				devices++
			}
		}
		if devices >= maxDevices {
			return fmt.Errorf("最多 %d 台设备，先移除不用的", maxDevices)
		}
	}
	plain := map[string]string{}
	ch, _ := lookup(name)
	for _, f := range ch.fields {
		if !f.Secret {
			plain[f.Name] = cfg[f.Name]
			continue
		}
		if cfg[f.Name] == "" {
			err = n.secrets.Delete(secretName(name, f.Name))
		} else {
			err = n.secrets.Put(secretName(name, f.Name), []byte(cfg[f.Name]))
		}
		if err != nil {
			return err
		}
	}
	n.mu.Lock()
	delete(n.last, name) // 换了配置，上次的结果不再说明问题
	n.mu.Unlock()
	return n.set.SetNotifyChannel(name, &settings.NotifyChannel{Enabled: enabled, Config: plain})
}

// Remove 删掉一个渠道和它的凭据。
func (n *Notifier) Remove(name string) error {
	ch, ok := lookup(name)
	if !ok {
		return ErrNoChannel
	}
	if err := n.set.SetNotifyChannel(name, nil); err != nil {
		return err
	}
	for _, f := range ch.fields {
		if f.Secret {
			n.secrets.Delete(secretName(name, f.Name))
		}
	}
	return nil
}

// ---- 发送 ----

// 发往局域网里的服务也常见，所以不拦内网地址；地址只有管理员能填。
var client = &http.Client{
	Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func plainText(m Message) string {
	s := m.Title + "\n" + m.Text
	if m.Site != "" {
		s = "[" + m.Site + "] " + s
	}
	if m.Link != "" {
		s += "\n" + m.Link
	}
	return s
}

// postJSON 发一个 JSON，返回响应的前 64 KiB。
func postJSON(ctx context.Context, u, auth string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Lumibox")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, out, nil
}

func sendWebhook(ctx context.Context, c map[string]string, m Message) error {
	code, _, err := postJSON(ctx, c["url"], c["auth"], m)
	if err == nil && code/100 != 2 {
		err = fmt.Errorf("对方返回 %d", code)
	}
	return err
}

// telegramAPI 是 Telegram 的接口地址，测试时指向本机。
var telegramAPI = "https://api.telegram.org"

func sendTelegram(ctx context.Context, c map[string]string, m Message) error {
	code, out, err := postJSON(ctx, telegramAPI+"/bot"+c["token"]+"/sendMessage", "",
		map[string]any{"chat_id": c["chat_id"], "text": plainText(m), "link_preview_options": map[string]bool{"is_disabled": true}})
	if err != nil {
		return err
	}
	var r struct {
		OK   bool   `json:"ok"`
		Desc string `json:"description"`
	}
	json.Unmarshal(out, &r)
	if !r.OK {
		return fmt.Errorf("Telegram 拒绝了（%d）：%s", code, orElse(r.Desc, "没有说明原因"))
	}
	return nil
}

func sendFeishu(ctx context.Context, c map[string]string, m Message) error {
	body := map[string]any{"msg_type": "text", "content": map[string]string{"text": plainText(m)}}
	if c["secret"] != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		body["timestamp"], body["sign"] = ts, feishuSign(ts, c["secret"])
	}
	code, out, err := postJSON(ctx, c["url"], "", body)
	if err != nil {
		return err
	}
	r := struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}{Code: -1}
	json.Unmarshal(out, &r)
	if code/100 != 2 || r.Code != 0 {
		return fmt.Errorf("飞书拒绝了（%d）：%s", code, orElse(r.Msg, "没有说明原因"))
	}
	return nil
}

// feishuSign 按飞书自定义机器人的“签名校验”规则算签名：密钥是“时间戳\n密钥”，内容为空。
func feishuSign(ts, secret string) string {
	h := hmac.New(sha256.New, []byte(ts+"\n"+secret))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func orElse(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
