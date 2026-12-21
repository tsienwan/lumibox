package app

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
)

type client struct {
	t    *testing.T
	base string
	c    *http.Client
}

func (c *client) do(method, p string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if s, ok := body.(string); ok {
		r = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, c.base+p, r)
	req.Header.Set("Origin", c.base)
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, out
}

func newClient(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: base, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func TestHTTPSecurityFlows(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	e.put("/甲", "公开.txt", "hello")
	e.fs.Mkdir(e.ctx, "/甲", "锁")
	e.put("/甲/锁", "秘密.txt", "secret")
	metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)

	admin := newClient(t, ts.URL)
	if code, _ := admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"}); code != 200 {
		t.Fatalf("管理员登录失败：%d", code)
	}
	// 跨站写请求被拒绝。
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/fs/mkdir", strings.NewReader(`{"path":"/甲","name":"x"}`))
	req.Header.Set("Origin", "https://evil.example.com")
	if resp, _ := admin.c.Do(req); resp.StatusCode != 403 {
		t.Fatalf("跨站请求应该被拒绝：%d", resp.StatusCode)
	}

	// 普通用户：没有规则时什么都看不到；给了规则才能读。
	e.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	bob := newClient(t, ts.URL)
	bob.do("POST", "/api/v1/auth/login", map[string]string{"name": "bob", "password": "password1"})
	if code, _ := bob.do("GET", "/api/v1/fs/list?path=/甲", nil); code != 403 {
		t.Fatalf("没有规则时应该被拒绝：%d", code)
	}
	e.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/甲", Actions: []access.Action{access.List, access.Read}, Effect: "allow"})
	code, list := bob.do("GET", "/api/v1/fs/list?path=/甲", nil)
	if code != 200 {
		t.Fatalf("有规则后应该能列目录：%d %v", code, list)
	}
	if code, _ := bob.do("POST", "/api/v1/fs/mkdir", map[string]string{"path": "/甲", "name": "x"}); code != 403 {
		t.Fatalf("没有写权限不能新建：%d", code)
	}

	// 签名链接：不带会话也能下载；改路径或主体就失效。
	var sign string
	for _, it := range list["items"].([]any) {
		m := it.(map[string]any)
		if m["name"] == "公开.txt" {
			sign, _ = m["sign"].(string)
		}
	}
	if sign == "" {
		t.Fatal("列表里应该带签名")
	}
	anon := newClient(t, ts.URL)
	pth := "/d/" + url.PathEscape("甲") + "/" + url.PathEscape("公开.txt")
	resp, _ := anon.c.Get(ts.URL + pth + "?" + sign)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello" {
		t.Fatalf("签名链接下载失败：%d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Security-Policy") == "" || !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("用户文件应该带沙箱策略")
	}
	tampered := strings.Replace(sign, "u=u%3A2", "u=u%3A1", 1)
	if resp, _ := anon.c.Get(ts.URL + "/d/" + url.PathEscape("甲") + "/" + url.PathEscape("锁") + "/" + url.PathEscape("秘密.txt") + "?" + sign); resp.StatusCode == 200 {
		t.Fatal("签名不能用在别的路径上")
	}
	if tampered != sign {
		if resp, _ := anon.c.Get(ts.URL + pth + "?" + tampered); resp.StatusCode == 200 {
			t.Fatal("改了主体的签名应该失效")
		}
	}
	if resp, _ := anon.c.Get(ts.URL + pth); resp.StatusCode != 401 {
		t.Fatalf("没有会话也没有签名时应该要求登录：%d", resp.StatusCode)
	}

	// 目录密码：没解锁时 403 password_required；解锁后能列；管理员不受限。
	code, out := bob.do("GET", "/api/v1/fs/list?path=/甲/锁", nil)
	if code != 403 || out["error"].(map[string]any)["code"] != "password_required" {
		t.Fatalf("有密码的目录应该要求密码：%d %v", code, out)
	}
	if code, _ := bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/甲/锁", "password": "wrong"}); code != 403 {
		t.Fatal("错误的目录密码应该被拒绝")
	}
	bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/甲/锁", "password": "opensesame"})
	if code, _ := bob.do("GET", "/api/v1/fs/list?path=/甲/锁", nil); code != 200 {
		t.Fatalf("解锁后应该能列目录：%d", code)
	}
	if code, _ := admin.do("GET", "/api/v1/fs/list?path=/甲/锁", nil); code != 200 {
		t.Fatal("管理员不受目录密码限制")
	}

	// 分享：带密码，只读，能下载。
	code, sh := admin.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/公开.txt"}, "password": "pw-1234", "allow_download": true, "allow_preview": true, "proxy": true})
	if code != 200 {
		t.Fatalf("创建分享失败：%d %v", code, sh)
	}
	id := sh["id"].(string)
	visitor := newClient(t, ts.URL)
	if code, info := visitor.do("GET", "/api/v1/s/"+id, nil); code != 200 || info["unlocked"] != false {
		t.Fatalf("分享信息不对：%d %v", code, info)
	}
	if code, _ := visitor.do("GET", "/api/v1/s/"+id+"/list", nil); code != 403 {
		t.Fatal("没输入分享密码不能列")
	}
	visitor.do("POST", "/api/v1/s/"+id+"/unlock", map[string]string{"password": "pw-1234"})
	resp, _ = visitor.c.Get(ts.URL + "/sd/" + id + "/" + url.PathEscape("公开.txt") + "?download=1")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello" {
		t.Fatalf("分享下载失败：%d %q", resp.StatusCode, body)
	}
	// 分享不能越出分享的路径。
	if resp, _ := visitor.c.Get(ts.URL + "/sd/" + id + "/..%2F" + url.PathEscape("锁") + "/x"); resp.StatusCode == 200 {
		t.Fatal("分享不能越界")
	}

	// 访客：关闭时 401；打开后按访客规则判定。
	if code, _ := anon.do("GET", "/api/v1/fs/list?path=/", nil); code != 401 {
		t.Fatalf("访客关闭时应该要求登录：%d", code)
	}
	st.SetGuest(settings.Guest{Enabled: true, Root: "/"})
	if code, _ := anon.do("GET", "/api/v1/fs/list?path=/甲", nil); code != 403 {
		t.Fatal("没有访客规则时访客应该被拒绝")
	}
	e.acc.SaveRule(access.Rule{SubjectKind: access.SubjectGuest, Path: "/乙", Actions: []access.Action{access.List, access.Read}, Effect: "allow"})
	if code, _ := anon.do("GET", "/api/v1/fs/list?path=/乙", nil); code != 200 {
		t.Fatal("有访客规则时访客应该能列")
	}
	if code, _ := anon.do("POST", "/api/v1/fs/copy", map[string]any{"src": []string{"/乙"}, "dst": "/甲"}); code != 401 {
		t.Fatal("访客不能提交任务")
	}

	// WebDAV：登录密码不行，应用密码可以；只读的应用密码不能写。
	davReq := func(method, p, user, pass string, body io.Reader) int {
		req, _ := http.NewRequest(method, ts.URL+"/dav"+p, body)
		req.SetBasicAuth(user, pass)
		if method == "PROPFIND" {
			req.Header.Set("Depth", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := davReq("PROPFIND", "/", "admin", "password1", nil); code != 401 {
		t.Fatalf("WebDAV 不能用登录密码：%d", code)
	}
	plain, _, _ := e.auth.CreateAppPassword(e.admin, "测试", []string{"/"}, true)
	if code := davReq("PROPFIND", "/"+url.PathEscape("甲")+"/", "admin", plain, nil); code != 207 {
		t.Fatalf("应用密码应该能列目录：%d", code)
	}
	if code := davReq("PUT", "/"+url.PathEscape("甲")+"/new.txt", "admin", plain, strings.NewReader("x")); code < 400 {
		t.Fatalf("只读的应用密码不能写：%d", code)
	}
	rw, _, _ := e.auth.CreateAppPassword(e.admin, "读写", []string{"/"}, false)
	if code := davReq("PUT", "/"+url.PathEscape("甲")+"/new.txt", "admin", rw, strings.NewReader("dav!")); code != 201 && code != 204 {
		t.Fatalf("应用密码应该能上传：%d", code)
	}
	if e.read("/甲/new.txt") != "dav!" {
		t.Fatal("WebDAV 上传的内容不对")
	}
	// 经明文代理来的 WebDAV 请求：密码对也拒绝，并且不要求认证（客户端不会弹框让人把密码填进明文连接）。
	for _, h := range []map[string]string{{"X-Forwarded-Proto": "http"}, {"X-Forwarded-For": "203.0.113.5"}} {
		req, _ := http.NewRequest("PROPFIND", ts.URL+"/dav/", nil)
		req.SetBasicAuth("admin", rw)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 403 || resp.Header.Get("WWW-Authenticate") != "" {
			t.Fatalf("明文连接上的 WebDAV 应该直接拒绝（%v）：%d %q", h, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
}

// 加密层里的视频：浏览器按范围请求（拖动进度条）和 HLS 播放列表都要能用；外部播放器没有 cookie，靠改写后的签名地址。
func TestEncryptedMediaPlayback(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	video := strings.Repeat("frame-data-", 30000) // 约 330 KB，跨多个加密块
	e.fs.Mkdir(e.ctx, "/私密", "影片")
	e.put("/私密/影片", "电影.mp4", video)
	e.put("/私密/影片", "seg0.ts", "SEGMENT-ZERO")
	e.put("/私密/影片", "index.m3u8", "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXT-X-KEY:METHOD=NONE,URI=\"key.bin\"\n#EXTINF:10,\nseg0.ts\n#EXT-X-ENDLIST\n")

	admin := newClient(t, ts.URL)
	admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})
	base := ts.URL + "/d/" + url.PathEscape("私密") + "/" + url.PathEscape("影片") + "/"

	req, _ := http.NewRequest("GET", base+url.PathEscape("电影.mp4"), nil)
	req.Header.Set("Range", "bytes=100000-100019")
	resp, err := admin.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || string(body) != video[100000:100020] {
		t.Fatalf("加密视频的范围请求不对：%d %q", resp.StatusCode, body)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "video/") || resp.Header.Get("Content-Disposition")[:6] != "inline" {
		t.Fatalf("视频应该能在浏览器里直接播放：%s %s", resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"))
	}

	// 播放列表：分片地址被改写成带签名的 /d/ 地址。
	resp, _ = admin.c.Get(base + "index.m3u8")
	pl, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var segURL string
	for _, line := range strings.Split(string(pl), "\n") {
		if strings.Contains(line, "seg0.ts") {
			segURL = line
		}
	}
	if !strings.HasPrefix(segURL, "/d/") || !strings.Contains(segURL, "s=") || !strings.Contains(string(pl), `URI="/d/`) {
		t.Fatalf("播放列表没有改写：\n%s", pl)
	}
	// 没有 cookie 的外部播放器用改写后的地址取分片。
	resp, _ = http.Get(ts.URL + segURL)
	seg, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(seg) != "SEGMENT-ZERO" {
		t.Fatalf("用签名地址取加密分片失败：%d %q", resp.StatusCode, seg)
	}
}

func TestMCP(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	e.put("/甲", "说明.txt", "你好 MCP")

	call := func(tok, method string, params any) (int, map[string]any) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	tool := func(tok, name string, args any) (bool, string) {
		_, out := call(tok, "tools/call", map[string]any{"name": name, "arguments": args})
		if e, ok := out["error"].(map[string]any); ok {
			return true, e["message"].(string)
		}
		r := out["result"].(map[string]any)
		text := r["content"].([]any)[0].(map[string]any)["text"].(string)
		return r["isError"].(bool), text
	}

	full, _, _ := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "全部", Paths: []string{"/"}, AllowSettings: true})
	ro, _, _ := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "只读", Paths: []string{"/甲"}, ReadOnly: true})

	if code, _ := call("", "initialize", map[string]any{}); code != 401 {
		t.Fatalf("没有令牌应该被拒绝：%d", code)
	}
	if code, _ := call("password1", "initialize", map[string]any{}); code != 401 {
		t.Fatalf("登录密码不能当 MCP 令牌：%d", code)
	}
	_, init := call(full, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
	if init["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("协议版本协商不对：%v", init)
	}
	countTools := func(tok string) map[string]bool {
		_, out := call(tok, "tools/list", map[string]any{})
		names := map[string]bool{}
		for _, x := range out["result"].(map[string]any)["tools"].([]any) {
			names[x.(map[string]any)["name"].(string)] = true
		}
		return names
	}
	if n := countTools(full); !n["write_file"] || !n["update_settings"] || !n["delete"] {
		t.Fatalf("管理员的全权令牌应该能看到写入和设置工具：%v", n)
	}
	if n := countTools(ro); n["write_file"] || n["delete"] || n["update_settings"] || !n["read_file"] {
		t.Fatalf("只读令牌不应该看到写入和设置工具：%v", n)
	}

	// 增删改查
	if isErr, msg := tool(full, "create_directory", map[string]any{"parent": "/甲", "name": "笔记"}); isErr {
		t.Fatal(msg)
	}
	if isErr, msg := tool(full, "write_file", map[string]any{"directory": "/甲/笔记", "name": "a.md", "content": "# 标题\n内容"}); isErr {
		t.Fatal(msg)
	}
	if isErr, msg := tool(full, "write_file", map[string]any{"directory": "/甲/笔记", "name": "bin.dat", "content": "AAEC/w==", "encoding": "base64"}); isErr {
		t.Fatal(msg)
	}
	if _, text := tool(full, "read_file", map[string]any{"path": "/甲/笔记/a.md"}); !strings.Contains(text, "# 标题") {
		t.Fatalf("读取文本不对：%s", text)
	}
	if _, text := tool(full, "read_file", map[string]any{"path": "/甲/笔记/bin.dat"}); !strings.Contains(text, `"base64"`) || !strings.Contains(text, "AAEC/w==") {
		t.Fatalf("二进制应该以 base64 返回：%s", text)
	}
	if _, text := tool(full, "list_directory", map[string]any{"path": "/甲/笔记"}); !strings.Contains(text, "a.md") || !strings.Contains(text, "bin.dat") {
		t.Fatalf("列目录不对：%s", text)
	}
	if isErr, msg := tool(full, "rename", map[string]any{"path": "/甲/笔记/a.md", "new_name": "b.md"}); isErr {
		t.Fatal(msg)
	}
	// 下载链接：不带任何登录状态也能下载。
	_, text := tool(full, "get_download_link", map[string]any{"path": "/甲/说明.txt"})
	var link struct {
		URL string `json:"url"`
	}
	json.Unmarshal([]byte(text), &link)
	resp, err := http.Get(link.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "你好 MCP" {
		t.Fatalf("下载链接不能用：%d %q", resp.StatusCode, b)
	}
	if isErr, msg := tool(full, "delete", map[string]any{"paths": []string{"/甲/笔记"}}); isErr {
		t.Fatal(msg)
	}
	if _, err := e.fs.Stat(e.ctx, "/甲/笔记"); err == nil {
		t.Fatal("删除没有生效")
	}

	// 只读令牌：范围外不能读，范围内能读，写工具调用不了。
	if isErr, _ := tool(ro, "read_file", map[string]any{"path": "/乙/x"}); !isErr {
		t.Fatal("只读令牌不能读范围外的文件")
	}
	if isErr, msg := tool(ro, "read_file", map[string]any{"path": "/甲/说明.txt"}); isErr {
		t.Fatal(msg)
	}
	if isErr, _ := tool(ro, "write_file", map[string]any{"directory": "/甲", "name": "x", "content": "x"}); !isErr {
		t.Fatal("只读令牌不能写")
	}

	// 设置：只有管理员加 allow_settings 的令牌可以改；没给的字段保持原值。
	st.SetSite(settings.Site{Title: "旧名字", Welcome: "欢迎"})
	if isErr, msg := tool(full, "update_settings", map[string]any{"section": "site", "values": map[string]any{"title": "我的网盘"}}); isErr {
		t.Fatal(msg)
	}
	if s := st.Site(); s.Title != "我的网盘" || s.Welcome != "欢迎" {
		t.Fatalf("设置合并不对：%+v", s)
	}
	bob, _ := e.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	bobTok, item, _ := e.auth.CreateMCPToken(bob, auth.MCPTokenInput{Name: "x", Paths: []string{"/"}, AllowSettings: true})
	_ = item
	if n := countTools(bobTok); n["update_settings"] {
		t.Fatal("普通用户的令牌不应该有设置工具")
	}
	if isErr, _ := tool(bobTok, "list_directory", map[string]any{"path": "/甲"}); !isErr {
		t.Fatal("没有授权规则的普通用户不能列目录")
	}

	// 浏览器跨站请求被拒绝。
	req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+full)
	req.Header.Set("Origin", "https://evil.example.com")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 403 {
		t.Fatalf("跨站的 MCP 请求应该被拒绝：%d", resp.StatusCode)
	}
	// 吊销后失效。
	toks, _ := e.auth.ListMCPTokens(e.admin.ID)
	for _, tk := range toks {
		e.auth.DeleteMCPToken(e.admin.ID, tk.ID)
	}
	if code, _ := call(full, "ping", nil); code != 401 {
		t.Fatalf("吊销后的令牌应该失效：%d", code)
	}
}
