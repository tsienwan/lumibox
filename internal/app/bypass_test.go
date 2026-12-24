package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/task"
)

// 换一条路去拿本来不给的东西：每个用例都从 HTTP 接口走一遍。

// get 直接取一个地址，返回状态码、响应头和内容。
func (c *client) get(p string) (int, http.Header, string) {
	c.t.Helper()
	res, err := c.c.Get(c.base + p)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

func escaped(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// davAs 用一个能读写全部目录的应用密码发 WebDAV 请求；to 是移动、复制的目标，不需要时留空。
func (g *gwEnv) davAs(u *auth.User) func(method, p, to string) (int, http.Header, string) {
	g.t.Helper()
	pwd, _, err := g.auth.CreateAppPassword(u, "dav", []string{"/"}, false)
	if err != nil {
		g.t.Fatal(err)
	}
	return func(method, p, to string) (int, http.Header, string) {
		g.t.Helper()
		req, _ := http.NewRequest(method, g.ts.URL+"/dav"+escaped(p), nil)
		if to != "" {
			req.Header.Set("Destination", g.ts.URL+"/dav"+escaped(to))
		}
		req.SetBasicAuth(u.Name, pwd)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			g.t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, string(b)
	}
}

// 用浏览器直接打开 WebDAV 地址里的网页文件：放进沙箱并且只下载，脚本不能以本站的身份运行。
func TestWebDAVInBrowser(t *testing.T) {
	g := newGW(t)
	bob := g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.WebDAV)
	dav := g.davAs(bob)
	page := "<script>alert(1)</script>"
	for _, name := range []string{"x.html", "x.svg", "x.xhtml", "x.xml", "无后缀"} {
		g.put("/甲", name, page)
		for _, m := range []string{"GET", "HEAD"} {
			code, h, body := dav(m, "/甲/"+name, "")
			if code != 200 || m == "GET" && body != page {
				t.Fatalf("%s %s 应该照常读得到：%d %q", m, name, code, body)
			}
			if csp := h.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox;") || strings.Contains(csp, "allow-scripts") ||
				h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
				t.Errorf("%s %s 没有放进沙箱：%v", m, name, h)
			}
		}
	}
	if code, h, body := dav("PROPFIND", "/甲/", ""); code != 207 || h.Get("Content-Disposition") != "" || !strings.Contains(body, "text/html") {
		t.Errorf("列目录的回复不该变：%d %v", code, h)
	}
	if code, h, _ := dav("GET", "/甲/没有.html", ""); code != 404 || h.Get("Content-Disposition") != "" {
		t.Errorf("报错的文字应该直接显示，不是下载：%d %v", code, h)
	}

	// 网页自己的预览照旧：能直接看的还是直接看，网页文件还是下载，策略不变。
	g.put("/甲", "a.pdf", "%PDF-")
	g.put("/甲", "v.mp4", "video")
	c := g.login("bob")
	const csp = "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'"
	for _, x := range [][3]string{{"a.pdf", "application/pdf", "inline"}, {"v.mp4", "video/mp4", "inline"}, {"x.html", "application/octet-stream", "attachment"}} {
		for _, pre := range []string{"/d", "/p"} {
			code, h, _ := c.get(pre + escaped("/甲/"+x[0]))
			if code != 200 || h.Get("Content-Type") != x[1] || !strings.HasPrefix(h.Get("Content-Disposition"), x[2]+";") ||
				h.Get("Content-Security-Policy") != csp || h.Get("X-Frame-Options") != "SAMEORIGIN" {
				t.Errorf("%s/%s 的响应头变了：%d %v", pre, x[0], code, h)
			}
		}
	}
	// 没有自己设策略的回复（例如找不到文件）也在沙箱里。
	if _, h, _ := c.get("/d" + escaped("/甲/没有.html")); !strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox;") {
		t.Errorf("用户文件的地址没有默认的沙箱策略：%v", h)
	}
}

// 播放列表里写什么地址由放文件的人说了算：指到没解锁的密码目录、锁着的加密库里时，不能替他签好下载地址。
// 列表自己那个目录里（和下面的子目录）的分片照常能放，外部播放器没有登录也一样。
func TestPlaylistKeepsLocks(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Write)
	g.storage("/保险箱", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery",
		"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "lock_minutes": 5.0})
	g.dirs("/甲/锁", "/甲/锁/高清", "/甲/锁/里层锁", "/甲/公开", "/保险箱/影片", "/保险箱/影片/高清")
	g.put("/甲/锁", "秘密.ts", "LOCKED")
	g.put("/甲/锁/高清", "0.ts", "SEGMENT")
	g.put("/甲/锁/里层锁", "0.ts", "INNER")
	g.put("/甲/公开", "0.ts", "PUBLIC")
	g.put("/保险箱", "日记.ts", "VAULT")
	g.put("/保险箱/影片/高清", "0.ts", "VAULTSEG")
	g.lock("/甲/锁", "opensesame")
	g.lock("/甲/锁/里层锁", "another")
	g.put("/甲", "a.m3u8", "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"锁/秘密.ts\"\n锁/秘密.ts\n../保险箱/日记.ts\n公开/0.ts\n")
	g.put("/甲/锁", "主.m3u8", "#EXTM3U\n高清/index.m3u8\n里层锁/0.ts\n../公开/0.ts\n")
	g.put("/甲/锁/高清", "index.m3u8", "#EXTM3U\n0.ts\n")
	g.put("/保险箱/影片", "主.m3u8", "#EXTM3U\n高清/0.ts\n")

	anon := newClient(t, g.ts.URL)
	// open 打开一个播放列表，返回里面签好的地址（按出现的先后）和没签的行。
	open := func(c *client, p string) (signed, plain []string) {
		t.Helper()
		code, _, body := c.get(p)
		if code != 200 {
			t.Fatalf("打开播放列表 %s：%d %s", p, code, body)
		}
		for _, line := range strings.Split(strings.TrimSpace(body), "\n")[1:] {
			if i := strings.Index(line, `URI="`); i >= 0 {
				line = strings.TrimSuffix(line[i+5:], `"`)
			}
			if strings.HasPrefix(line, "/d/") {
				signed = append(signed, line)
			} else {
				plain = append(plain, line)
			}
		}
		return signed, plain
	}
	fetch := func(p string) string {
		t.Helper()
		_, _, body := anon.get(p)
		return body
	}
	eq := func(what string, got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s：%q，应为 %q", what, got, want)
		}
	}

	bob := g.login("bob")
	signed, plain := open(bob, "/d"+escaped("/甲/a.m3u8"))
	eq("没解锁时不该签的", plain, "锁/秘密.ts", "锁/秘密.ts", "../保险箱/日记.ts")
	if len(signed) != 1 || fetch(signed[0]) != "PUBLIC" {
		t.Errorf("没有锁的目录里的分片应该照常签：%v", signed)
	}
	admin := g.login("admin")
	signed, plain = open(admin, "/d"+escaped("/甲/a.m3u8"))
	eq("加密库锁着时对管理员也不签", plain, "../保险箱/日记.ts")
	if len(signed) != 3 {
		t.Errorf("管理员不受目录密码限制：%v", signed)
	}

	// 解锁之后都能签；放在上锁目录里的列表，凭签名打开时子目录里的分片照样能放，另设了密码的那层除外。
	if code, out := bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/甲/锁", "password": "opensesame"}); code != 200 {
		t.Fatalf("解锁失败：%d %v", code, out)
	}
	_, plain = open(bob, "/d"+escaped("/甲/a.m3u8"))
	eq("解锁了密码目录之后", plain, "../保险箱/日记.ts")
	signedURL := func(c *client, p string) string { // 列目录时给的签名地址，外部播放器用的就是它
		t.Helper()
		code, out := c.do("GET", "/api/v1/fs/stat?path="+url.QueryEscape(p), nil)
		sign, _ := out["sign"].(string)
		if code != 200 || sign == "" {
			t.Fatalf("取不到 %s 的签名：%d %v", p, code, out)
		}
		return "/d" + escaped(p) + "?" + sign
	}
	signed, plain = open(anon, signedURL(bob, "/甲/锁/主.m3u8"))
	eq("凭签名打开时，另设了密码的那层", plain, "里层锁/0.ts")
	if len(signed) != 2 || fetch(signed[1]) != "PUBLIC" {
		t.Fatalf("上锁目录里的列表应该能凭签名放：%v", signed)
	}
	signed, _ = open(anon, signed[0])
	if len(signed) != 1 || fetch(signed[0]) != "SEGMENT" {
		t.Fatalf("子播放列表里的分片应该能放：%v", signed)
	}

	if code, out := admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "password1"}); code != 200 {
		t.Fatalf("打开加密库失败：%d %v", code, out)
	}
	signed, plain = open(anon, signedURL(admin, "/保险箱/影片/主.m3u8"))
	if len(plain) != 0 || len(signed) != 1 || fetch(signed[0]) != "VAULTSEG" {
		t.Fatalf("打开着的加密库里的视频应该能凭签名放：%v %v", signed, plain)
	}
}

// 限定了目录的 API 令牌签出来的链接，仍然只通得到那些目录：播放列表里写什么地址由放文件的人说了算，
// 不然往自己的目录里传一个列表，再凭它的签名打开，就能拿到范围外的文件。
func TestSignedLinksKeepScope(t *testing.T) {
	g := newGW(t)
	g.dirs("/甲/片", "/甲/片/高清", "/甲/公开", "/乙/深处")
	g.put("/乙/深处", "账本.txt", "OUTSIDE")
	g.put("/甲/公开", "0.ts", "PUBLIC")
	g.put("/甲/片/高清", "0.ts", "SEGMENT")
	g.put("/甲/片", "主.m3u8", "#EXTM3U\n高清/index.m3u8\n../公开/0.ts\n../../乙/深处/账本.txt\n#EXT-X-KEY:METHOD=AES-128,URI=\"../../乙/深处/账本.txt\"\n")
	g.put("/甲/片/高清", "index.m3u8", "#EXTM3U\n0.ts\n../../../乙/深处/账本.txt\n")
	g.rule("/", "allow", access.List, access.Read, access.Write)
	anon := newClient(t, g.ts.URL)
	// signed 不带令牌打开一个签名地址，返回列表里签好的地址。
	signed := func(what, u string) (out []string) {
		t.Helper()
		code, _, body := anon.get(u)
		if code != 200 {
			t.Fatalf("%s：凭签名打开 %s：%d %s", what, u, code, body)
		}
		for _, line := range strings.Split(body, "\n") {
			if i := strings.Index(line, `URI="`); i >= 0 {
				line = strings.TrimSuffix(line[i+5:], `"`)
			}
			if strings.HasPrefix(line, "/d/") {
				out = append(out, line)
			}
		}
		return out
	}
	const list = "/甲/片/主.m3u8"
	for _, u := range []*auth.User{g.admin, g.user("bob", "/")} {
		api, tool := g.token(u, false, "/甲/片", "/甲/公开")
		// 每一处给签名的地方都试一遍。
		urls := map[string]string{}
		pick := func(from, method, p, key string) {
			t.Helper()
			code, raw := api(method, p)
			var out struct {
				Sign  string
				Items []struct{ Name, Sign string }
			}
			json.Unmarshal([]byte(raw), &out)
			for _, it := range out.Items {
				if it.Name == key {
					out.Sign = it.Sign
				}
			}
			if code != 200 || out.Sign == "" {
				t.Fatalf("%s 没有给签名：%d %s", from, code, raw)
			}
			urls[from] = "/d" + escaped(list) + "?" + out.Sign
		}
		pick("文件信息", "GET", "/fs/stat?path="+url.QueryEscape(list), "")
		pick("列目录", "GET", "/fs/list?path="+url.QueryEscape("/甲/片"), "主.m3u8")
		isErr, text := tool("get_download_link", map[string]any{"path": list})
		var link struct{ URL string }
		if json.Unmarshal([]byte(text), &link); isErr || link.URL == "" {
			t.Fatalf("MCP 没有给下载链接：%s", text)
		}
		urls["MCP 的下载链接"] = strings.TrimSuffix(link.URL[strings.Index(link.URL, "/d/"):], "&download=1")
		for from, u := range urls {
			got := signed(from, u)
			if len(got) != 2 {
				t.Errorf("%s：范围外的不该签，范围里的都要签：%q", from, got)
				continue
			}
			if _, _, body := anon.get(got[1]); body != "PUBLIC" {
				t.Errorf("%s：范围里的分片应该照常能放：%q", from, body)
			}
			// 从列表里再打开一层，限制还在。
			if got = signed(from+"里的子列表", got[0]); len(got) != 1 {
				t.Errorf("%s：子列表里范围外的不该签：%q", from, got)
			} else if _, _, body := anon.get(got[0]); body != "SEGMENT" {
				t.Errorf("%s：子列表里的分片应该照常能放：%q", from, body)
			}
			// 签名里的范围改不得，也去不掉。
			for _, scope := range []string{"", `["/"]`} {
				at, _ := url.Parse(u)
				q := at.Query()
				if q.Del("l"); scope != "" {
					q.Set("l", scope)
				}
				at.RawQuery = q.Encode()
				if code, _, body := anon.get(at.String()); code == 200 {
					t.Errorf("%s：改了签名里的范围还能打开：%s", from, body)
				}
			}
		}
	}
}

// 没有限定目录的，签名和以前一样，发出去的链接接着能用；限定了的，链接里也看不出本人的根目录和别的限定目录叫什么。
func TestSignedLinkFormat(t *testing.T) {
	g := newGW(t)
	g.dirs("/甲/家", "/甲/家/照片", "/甲/家/日记")
	g.put("/甲/家/照片", "a.txt", "PHOTO")
	bob := g.user("bob", "/甲/家")
	g.rule("/甲", "allow", access.List, access.Read)
	const stat = "/fs/stat?path=%2F%E7%85%A7%E7%89%87%2Fa.txt" // /照片/a.txt
	sign := func(code int, raw string) url.Values {
		t.Helper()
		var out struct{ Sign string }
		json.Unmarshal([]byte(raw), &out)
		q, _ := url.ParseQuery(out.Sign)
		if code != 200 || q.Get("s") == "" {
			t.Fatalf("没有给签名：%d %s", code, raw)
		}
		if code, _, body := newClient(t, g.ts.URL).get("/d" + escaped("/照片/a.txt") + "?" + q.Encode()); code != 200 || body != "PHOTO" {
			t.Errorf("凭签名应该下载得到：%d %s", code, body)
		}
		return q
	}
	code, _, body := g.login("bob").get("/api/v1" + stat)
	want := sign(code, body)
	for _, root := range []string{"/", "/甲", "/甲/家"} { // 限定的目录包住了整个根目录，等于没有限定
		api, _ := g.token(bob, true, root)
		if q := sign(api("GET", stat)); len(q) != len(want) || q.Has("l") {
			t.Errorf("限定在 %s 的令牌，签名应该和网页上一样：%v", root, q)
		}
	}
	if len(want) != 4 || !want.Has("e") || !want.Has("k") || !want.Has("u") {
		t.Errorf("没有限定目录时，签名的格式不该变：%v", want)
	}
	api, _ := g.token(bob, true, "/甲/家/照片", "/甲/家/日记")
	if q := sign(api("GET", stat)); q.Get("l") != `["/照片"]` {
		t.Errorf("签名里只该写盖住这个文件的那个目录，而且是本人看到的路径：%v", q)
	}
}

// 能移动、不能读取的东西，搬到能读的目录里就读到了：移动也要能读取。搬不走的留在原处并记成失败。
func TestMoveNeedsRead(t *testing.T) {
	g := newGW(t)
	u := g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Move, access.Rename, access.WebDAV)
	g.rule("/甲/禁读", "deny", access.Read)
	g.rule("/甲/相册/禁", "deny", access.Read)
	g.dirs("/甲/禁读", "/甲/公共", "/甲/相册", "/甲/相册/禁")
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		g.put("/甲/禁读", n, "SECRET")
	}
	g.put("/甲/相册", "能看.txt", "ok")
	g.put("/甲/相册/禁", "x.txt", "SECRET")
	g.put("/甲", "普通1.txt", "ok")
	g.put("/甲", "普通2.txt", "ok")
	bob := g.login("bob")
	dav := g.davAs(u)
	// move 用网页的移动任务搬一次，返回失败的那几项。
	move := func(src, dst string) []task.Failure {
		t.Helper()
		code, out := bob.do("POST", "/api/v1/fs/move", map[string]any{"src": []string{src}, "dst": dst})
		if code != 200 {
			t.Fatalf("提交移动 %s：%d %v", src, code, out)
		}
		return g.wait(int64(out["task"].(float64))).Failures
	}

	if fs := move("/甲/禁读/a.txt", "/甲/公共"); len(fs) != 1 || fs[0].Path != "/甲/禁读/a.txt" || g.exists("/甲/公共/a.txt") || !g.exists("/甲/禁读/a.txt") {
		t.Errorf("网页上不该把不能读的文件搬走：%v", fs)
	}
	if code, _, _ := dav("MOVE", "/甲/禁读/b.txt", "/甲/公共/b.txt"); code < 400 || g.exists("/甲/公共/b.txt") || !g.exists("/甲/禁读/b.txt") {
		t.Errorf("WebDAV 上不该把不能读的文件搬走：%d", code)
	}
	// 在原来的目录里改名，还是读不了，照常允许。
	if code, _, _ := dav("MOVE", "/甲/禁读/c.txt", "/甲/禁读/d.txt"); code != 201 || !g.exists("/甲/禁读/d.txt") {
		t.Errorf("同一个目录里应该能改名：%d", code)
	}
	if code, _, _ := bob.get("/d" + escaped("/甲/禁读/d.txt")); code != 403 {
		t.Errorf("改名之后应该还是读不了：%d", code)
	}
	if fs := move("/甲/禁读", "/甲/公共"); len(fs) != 1 || g.exists("/甲/公共/禁读") || !g.exists("/甲/禁读/a.txt") {
		t.Errorf("网页上不该把不能读的目录搬走：%v", fs)
	}
	// 能读的照常搬；一个目录里只有一部分不能读时，搬能读的，不能读的留下。
	if fs := move("/甲/普通1.txt", "/甲/公共"); len(fs) != 0 || !g.exists("/甲/公共/普通1.txt") || g.exists("/甲/普通1.txt") {
		t.Errorf("能读的应该搬得走：%v", fs)
	}
	if code, _, _ := dav("MOVE", "/甲/普通2.txt", "/甲/公共/普通2.txt"); code != 201 || !g.exists("/甲/公共/普通2.txt") {
		t.Errorf("WebDAV 上能读的应该搬得走：%d", code)
	}
	if fs := move("/甲/相册", "/甲/公共"); len(fs) != 1 || fs[0].Path != "/甲/相册/禁" || !g.exists("/甲/公共/相册/能看.txt") || g.exists("/甲/公共/相册/禁/x.txt") || !g.exists("/甲/相册/禁/x.txt") {
		t.Errorf("应该只留下不能读的那部分：%v", fs)
	}
}

// token 给 u 建一个限定在 paths 里的 API 令牌，返回两种用法：调 HTTP 接口，调 MCP 工具（出错时 isErr 为真）。
func (g *gwEnv) token(u *auth.User, readOnly bool, paths ...string) (api func(method, p string) (int, string), tool func(name string, args any) (isErr bool, text string)) {
	g.t.Helper()
	tok, _, err := g.auth.CreateMCPToken(u, auth.MCPTokenInput{Name: strings.Join(paths, "、"), Paths: paths, ReadOnly: readOnly})
	if err != nil {
		g.t.Fatal(err)
	}
	send := func(method, p, body string) (int, string) {
		g.t.Helper()
		req, _ := http.NewRequest(method, g.ts.URL+p, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			g.t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	api = func(method, p string) (int, string) { return send(method, "/api/v1"+p, "") }
	tool = func(name string, args any) (bool, string) {
		g.t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		_, raw := send("POST", "/mcp", string(body))
		var out struct {
			Error  *struct{ Message string }
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			g.t.Fatalf("%s：%v %s", name, err, raw)
		}
		if out.Error != nil {
			return true, out.Error.Message
		}
		return out.Result.IsError, out.Result.Content[0].Text
	}
	return api, tool
}

// 限定了目录的令牌列上级目录时，只看得到通往限定目录的那一条路，旁边的不露出名字：MCP 和 HTTP 接口一样。
// 根目录改大以后也是：原来的“全部目录”现在只是其中一个目录，新露出来的那些不归这个令牌。
func TestMCPListInScope(t *testing.T) {
	g := newGW(t)
	for _, d := range []string{"小王", "小王二", "公共"} {
		g.fs.Mkdir(g.ctx, "/甲", d)
	}
	g.fs.Mkdir(g.ctx, "/甲/小王", "照片")
	g.put("/甲", "工资.txt", "x")
	g.put("/甲/小王/照片", "a.txt", "x")
	g.rule("/甲", "allow", access.List, access.Read)
	bob := g.user("bob", "/甲/小王")
	for _, c := range []struct {
		u     *auth.User
		scope string
		want  map[string]string // 目录 → 看得到的名字
	}{
		{g.admin, "/甲/小王/照片", map[string]string{"/": "甲", "/甲": "小王", "/甲/小王": "照片", "/甲/小王/照片": "a.txt"}},
		{bob, "/甲/小王", map[string]string{"/": "小王", "/小王": "照片"}},
	} {
		api, tool := g.token(c.u, true, c.scope)
		if c.u == bob {
			if _, err := g.auth.SaveUser(g.admin, bob.ID, auth.UserInput{Name: "bob", Role: auth.RoleUser, Root: "/甲"}); err != nil {
				t.Fatal(err)
			}
		}
		for dir, want := range c.want {
			_, web := api("GET", "/fs/list?path="+url.QueryEscape(dir))
			isErr, text := tool("list_directory", map[string]any{"path": dir})
			for from, raw := range map[string]string{"HTTP": web, "MCP": text} {
				var out struct{ Items []struct{ Name string } }
				if err := json.Unmarshal([]byte(raw), &out); isErr || err != nil {
					t.Fatalf("%s %s：%s", from, dir, raw)
				}
				got := []string{}
				for _, it := range out.Items {
					got = append(got, it.Name)
				}
				if s := strings.Join(got, ","); s != want {
					t.Errorf("%s 用限定在 %s 的令牌列 %s，看到的是 %s，应为 %s", from, c.scope, dir, s, want)
				}
			}
		}
	}
}

// 限定了目录的令牌，经 MCP 也看不到、删不掉范围外的分享。
func TestMCPSharesInScope(t *testing.T) {
	g := newGW(t)
	g.put("/甲", "说明.txt", "in")
	g.put("/乙", "账本.txt", "out")
	create := func(paths ...string) string {
		t.Helper()
		sh, err := g.shares.Create(g.admin.ID, share.Input{Paths: paths, AllowDownload: true}, auth.HashPassword)
		if err != nil {
			t.Fatal(err)
		}
		return sh.ID
	}
	in, out, both := create("/甲/说明.txt"), create("/乙/账本.txt"), create("/甲/说明.txt", "/乙/账本.txt")
	_, ro := g.token(g.admin, true, "/甲")
	_, rw := g.token(g.admin, false, "/甲")
	_, all := g.token(g.admin, false, "/")

	if isErr, text := ro("list_shares", map[string]any{}); isErr || !strings.Contains(text, in) || strings.Contains(text, out) || strings.Contains(text, both) || strings.Contains(text, "账本") {
		t.Errorf("只该列出范围里的分享：%s", text)
	}
	for _, id := range []string{out, both} {
		if isErr, text := rw("delete_share", map[string]any{"id": id}); !isErr || !strings.Contains(text, "不存在") {
			t.Errorf("范围外的分享不该删得掉：%s", text)
		}
		if _, err := g.shares.Get(id); err != nil {
			t.Error("范围外的分享被删了")
		}
	}
	if isErr, text := rw("delete_share", map[string]any{"id": in}); isErr {
		t.Errorf("范围里的分享应该删得掉：%s", text)
	}
	if isErr, text := all("list_shares", map[string]any{}); isErr || !strings.Contains(text, out) || !strings.Contains(text, both) {
		t.Errorf("不限目录的令牌应该都看得到：%s", text)
	}
	if isErr, text := all("delete_share", map[string]any{"id": out}); isErr {
		t.Errorf("不限目录的令牌应该删得掉：%s", text)
	}
}

// MCP 搜索和网页搜索看到的一样，用户的根目录不是 / 时也是：禁止的、隐藏的、要密码的不露出名字，限定目录的令牌搜得到范围里的。
func TestMCPSearchSameAsWeb(t *testing.T) {
	g := newGW(t)
	for _, p := range []string{"公/公开计划.txt", "公/藏起来的计划.txt", "禁/机密计划.txt", "锁/上锁计划.txt", "别处/另一个计划.txt"} {
		g.indexed("/甲/家/"+p, false, 1, 1)
	}
	g.indexed("/甲/外面的计划.txt", false, 1, 1)
	bob := g.user("bob", "/甲/家")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/甲/家/禁", "deny", access.List, access.Read)
	g.lock("/甲/家/锁", "opensesame")
	if err := g.metas.Save(meta.Meta{Path: "/甲/家/公", Hide: &meta.Field[[]string]{Value: []string{"^藏"}}}, auth.HashPassword); err != nil {
		t.Fatal(err)
	}
	const open = "/公/公开计划.txt,/别处/另一个计划.txt"
	if got := hits(g.login("bob"), "q=计划&sort=name"); got != open {
		t.Fatalf("网页上搜到的是 %s，应为 %s", got, open)
	}
	for _, c := range []struct {
		u     *auth.User
		paths []string
		want  string
	}{
		{bob, []string{"/甲/家"}, open},
		{bob, []string{"/"}, open},
		{bob, []string{"/甲/家/公"}, "/公/公开计划.txt"},
		{bob, []string{"/甲/家/禁"}, ""},
		{bob, []string{"/甲/家/公", "/甲/家/别处"}, open},
		{g.admin, []string{"/甲/家/公"}, "/甲/家/公/公开计划.txt,/甲/家/公/藏起来的计划.txt"},
	} {
		_, tool := g.token(c.u, true, c.paths...)
		isErr, text := tool("search", map[string]any{"query": "计划"})
		var out struct{ Hits []struct{ Path string } }
		if err := json.Unmarshal([]byte(text), &out); isErr || err != nil {
			t.Fatal(text)
		}
		got := []string{}
		for _, h := range out.Hits {
			got = append(got, h.Path)
		}
		slices.Sort(got)
		if s := strings.Join(got, ","); s != c.want {
			t.Errorf("%s 限定在 %v 的令牌搜到 %q，应为 %q", c.u.Name, c.paths, s, c.want)
		}
	}
}

// 限定了目录的令牌，只看得到、动得了路径都在范围里的任务：标题和失败项里写着文件名。HTTP 接口和 MCP 一样。
func TestTasksInScope(t *testing.T) {
	g := newGW(t)
	add := func(kind, state, title, params string) int64 {
		t.Helper()
		res, err := g.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, created_at) VALUES (?, ?, ?, ?, ?, 1)`, kind, state, g.admin.ID, title, params)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	const done, waiting = "succeeded", "waiting" // 离线下载在测试里没有注册，会一直等着
	inside := map[string]int64{}
	outside := map[string]int64{}
	for _, x := range [][3]string{ // 种类、都在 /甲 里的参数、有一处不在 /甲 里的参数
		{"copy", `{"src":["/甲/a"],"dst":"/甲/b"}`, `{"src":["/甲/a","/乙/a"],"dst":"/甲/b"}`},
		{"move", `{"src":["/甲/a"],"dst":"/甲/b"}`, `{"src":["/甲/a"],"dst":"/乙"}`},
		{"rename", `{"dir":"/甲/a","pairs":[{"from":"x","to":"y"}]}`, `{"dir":"/","pairs":[{"from":"甲","to":"y"}]}`},
		{"decompress", `{"archive":"/甲/a.zip","dst":"/甲"}`, `{"archive":"/乙/a.zip","dst":"/甲"}`},
		{"compress", `{"src":["/甲/a"],"dst":"/甲","name":"a.zip"}`, `{"src":["/乙/a"],"dst":"/甲","name":"a.zip"}`},
		{"sync", `{"src":"/甲/a","dst":"/甲/b"}`, `{"src":"/甲/a","dst":"/甲乙"}`},
		{"usage", `{"path":"/甲/a"}`, `{"path":"/乙"}`},
		{"duplicates", `{"path":"/甲"}`, `{"path":"/"}`},
		{"hash", `{"path":"/甲/a"}`, `{"path":"/乙/a"}`},
		{"index", `{"paths":["/甲"]}`, `{"paths":[]}`},
	} {
		inside[x[0]] = add(x[0], done, "里面的"+x[0], x[1])
		outside[x[0]] = add(x[0], done, "外面的"+x[0], x[2])
	}
	outside["backup"] = add("backup", done, "外面的backup", `{"dst":"/甲"}`) // 备份的是整个站点
	outside["trash"] = add("trash", done, "外面的trash", `{"ids":[1]}`)
	inside["offline"] = add("offline", waiting, "里面的offline", `{"url":"https://example.com/a","dst":"/甲"}`)
	outside["offline"] = add("offline", waiting, "外面的offline", `{"url":"https://example.com/a","dst":"/乙"}`)
	g.db.Exec(`UPDATE tasks SET state = 'failed' WHERE id IN (?, ?)`, inside["hash"], outside["hash"])

	api, tool := g.token(g.admin, false, "/甲")
	state := func(id int64) string {
		tk, err := g.tasks.Get(id)
		if err != nil {
			return ""
		}
		return tk.State
	}
	at := func(id int64, what string) string { return "/tasks/" + strconv.FormatInt(id, 10) + what }
	for what, text := range map[string]string{
		"HTTP": func() string { _, s := api("GET", "/tasks"); return s }(),
		"全部":   func() string { _, s := api("GET", "/tasks?all=1"); return s }(),
		"MCP":  func() string { _, s := tool("list_tasks", map[string]any{}); return s }(),
	} {
		if strings.Contains(text, "外面的") || strings.Count(text, "里面的") != len(inside) {
			t.Errorf("%s 只该列出范围里的 %d 个任务：%s", what, len(inside), text)
		}
	}
	for kind, id := range outside {
		if code, s := api("GET", at(id, "")); code != 404 {
			t.Errorf("范围外的 %s 任务不该看得到：%d %s", kind, code, s)
		}
		if isErr, s := tool("get_task", map[string]any{"id": id}); !isErr {
			t.Errorf("范围外的 %s 任务经 MCP 不该看得到：%s", kind, s)
		}
	}
	for kind, id := range inside {
		if code, s := api("GET", at(id, "")); code != 200 {
			t.Errorf("范围里的 %s 任务应该看得到：%d %s", kind, code, s)
		}
		if isErr, s := tool("get_task", map[string]any{"id": id}); isErr {
			t.Errorf("范围里的 %s 任务经 MCP 应该看得到：%s", kind, s)
		}
	}

	// 取消、重试、删除、清空也一样。
	if code, _ := api("POST", at(outside["offline"], "/cancel")); code != 404 || state(outside["offline"]) != waiting {
		t.Errorf("范围外的任务不该取消得了：%d", code)
	}
	if isErr, _ := tool("cancel_task", map[string]any{"id": outside["offline"]}); !isErr || state(outside["offline"]) != waiting {
		t.Error("范围外的任务经 MCP 不该取消得了")
	}
	if code, _ := api("POST", at(outside["hash"], "/retry")); code != 404 || state(outside["hash"]) != "failed" {
		t.Errorf("范围外的任务不该能重试：%d", code)
	}
	if code, _ := api("DELETE", at(outside["copy"], "")); code != 404 || state(outside["copy"]) == "" {
		t.Errorf("范围外的任务不该删得掉：%d", code)
	}
	if isErr, s := tool("cancel_task", map[string]any{"id": inside["offline"]}); isErr || state(inside["offline"]) != "canceled" {
		t.Errorf("范围里的任务应该取消得了：%s", s)
	}
	if code, s := api("DELETE", at(inside["copy"], "")); code != 200 || state(inside["copy"]) != "" {
		t.Errorf("范围里的任务应该删得掉：%d %s", code, s)
	}
	if code, s := api("POST", "/tasks/clear"); code != 200 {
		t.Errorf("清空失败：%d %s", code, s)
	}
	for kind, id := range inside {
		if state(id) != "" {
			t.Errorf("范围里的 %s 任务应该清掉", kind)
		}
	}
	for kind, id := range outside {
		if state(id) == "" {
			t.Errorf("范围外的 %s 任务不该被清掉", kind)
		}
	}

	// 不限目录的令牌和网页上一样，什么任务都有；根目录在下面的用户，令牌覆盖了他的根目录也算不限。
	all, _ := g.token(g.admin, false, "/")
	if _, s := all("GET", "/tasks"); strings.Count(s, "外面的") != len(outside) {
		t.Errorf("不限目录的令牌应该都看得到：%s", s)
	}
	if code, s := all("POST", "/tasks/clear"); code != 200 || state(outside["trash"]) != "" || state(outside["offline"]) != waiting {
		t.Errorf("不限目录的令牌应该能清掉已经结束的：%d %s", code, s)
	}
	bob := g.user("bob", "/乙")
	g.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, created_at) VALUES ('trash', 'succeeded', ?, '清空回收站', '{"ids":[1]}', 1)`, bob.ID)
	own, _ := g.token(bob, false, "/乙")
	if _, s := own("GET", "/tasks"); !strings.Contains(s, "清空回收站") {
		t.Errorf("令牌能访问用户的全部目录时，应该和网页上一样：%s", s)
	}
}

// 不分大小写的存储上，/云/Private 和 /云/private 是同一个目录：换个大小写写法，禁止规则和目录密码照样管用；
// 按另一种写法改名、移动之后，限制也跟着过去。
func TestOtherCaseKeepsLocks(t *testing.T) {
	g := newGW(t)
	os.MkdirAll(filepath.Join(g.dir, "c"), 0o755)
	g.storage("/云", "test-nocase", map[string]any{"root": filepath.Join(g.dir, "c")})
	u := g.user("bob", "/")
	g.rule("/云", "allow", access.AllActions...)
	g.dirs("/云/Private", "/云/Locked", "/云/Locked/Inner", "/云/Wrap", "/云/Wrap/Deny", "/云/Box", "/云/Box/Key", "/云/Open", "/云/Dst")
	g.rule("/云/Private", "deny", access.AllActions...)
	g.rule("/云/Wrap/Deny", "deny", access.Read)
	g.lock("/云/Locked", "opensesame")
	g.lock("/云/Box/Key", "boxkey")
	g.put("/云/Private", "p.txt", "DENIED")
	g.put("/云/Locked", "l.txt", "PWLOCKED")
	g.put("/云/Locked/Inner", "i.txt", "PWLOCKED")
	g.put("/云/Wrap/Deny", "d.txt", "DENIED")
	g.put("/云/Box/Key", "k.txt", "PWLOCKED")
	g.put("/云/Box", "ok.txt", "public")
	g.put("/云/Open", "a.m3u8", "#EXTM3U\n../locked/l.txt\n../private/p.txt\n../Open/o.txt\n")
	g.put("/云/Open", "o.txt", "public")
	bob, admin, dav := g.login("bob"), g.login("admin"), g.davAs(u)

	for _, p := range []string{"/云/Private/p.txt", "/云/private/p.txt", "/云/PRIVATE/P.TXT", "/云/wrap/deny/d.txt", "/云/WRAP/Deny/d.txt"} {
		if code, _, body := bob.get("/d" + escaped(p)); code != 403 || strings.Contains(body, "DENIED") {
			t.Errorf("禁止的文件换个写法 %s 就能下载：%d %s", p, code, body)
		}
		if code, _, body := dav("GET", p, ""); code < 400 || strings.Contains(body, "DENIED") {
			t.Errorf("禁止的文件换个写法 %s，WebDAV 就能读：%d", p, code)
		}
	}
	for _, p := range []string{"/云/Locked/l.txt", "/云/locked/l.txt", "/云/LOCKED/inner/i.txt", "/云/box/KEY/k.txt"} {
		if code, _, body := bob.get("/d" + escaped(p)); code != 403 || !strings.Contains(body, "password_required") {
			t.Errorf("要密码的文件换个写法 %s 就能下载：%d %s", p, code, body)
		}
		if code, out := bob.do("GET", "/api/v1/fs/stat?path="+url.QueryEscape(p), nil); code != 403 {
			t.Errorf("要密码的文件换个写法 %s 就给了签名：%d %v", p, code, out)
		}
		if code, _, body := dav("GET", p, ""); code < 400 || strings.Contains(body, "PWLOCKED") {
			t.Errorf("要密码的文件换个写法 %s，WebDAV 就能读：%d", p, code)
		}
	}
	for p, want := range map[string]string{"/云/private": "", "/云/locked": "password_required", "/云/locked/INNER": "password_required"} {
		if code, out := list(bob, p); code != 403 || want != "" && errCode(out) != want {
			t.Errorf("换个写法就能列出 %s：%d %v", p, code, out)
		}
	}
	if _, _, body := bob.get("/d" + escaped("/云/open/a.m3u8")); strings.Count(body, "/d/") != 1 || !strings.Contains(body, "o.txt?") {
		t.Errorf("播放列表里换个写法就签了名：%s", body)
	}
	// 整个目录带走时，下面的限制换个写法也要核对；统计时跳过没解锁的。
	if code, out := bob.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/云/wrap", "name": "w2"}); code != 403 {
		t.Errorf("下面有禁止规则，不该能整个改名：%d %v", code, out)
	}
	if code, out := bob.do("POST", "/api/v1/fs/copy", map[string]any{"src": []string{"/云/box"}, "dst": "/云/Open"}); code != 403 || errCode(out) != "password_required" {
		t.Errorf("下面有要密码的目录，不该能整个复制：%d %v", code, out)
	}
	if rep := g.usage(bob, "/云/box", "/云/box", true); rep.n("files") != 1 || strings.Contains(fmt.Sprint(rep), "Key") {
		t.Errorf("没解锁的目录不该算进占用分析：%v", rep)
	}
	g.wantLocked("bob", "/云/locked", "opensesame") // 同一个密码，哪种写法都能解锁
	if code, _, body := bob.get("/d" + escaped("/云/box/ok.txt")); code != 200 || body != "public" {
		t.Errorf("没有限制的文件换个写法应该照常：%d", code)
	}

	// 按另一种写法改名、移动。
	g.rename(admin, "/云/locked", "Opened")
	g.wantLocked("bob", "/云/Opened", "opensesame")
	g.wantLocked("bob", "/云/opened/Inner", "opensesame")
	g.rename(admin, "/云/private", "Shown")
	if code, _, _ := bob.get("/d" + escaped("/云/Shown/p.txt")); code != 403 {
		t.Errorf("按另一种写法改名之后，禁止规则应该还在：%d", code)
	}
	g.move(admin, "/云/Dst", "/云/box", "/云/wrap")
	g.wantLocked("bob", "/云/Dst/box/Key", "boxkey")
	if code, _, _ := bob.get("/d" + escaped("/云/Dst/wrap/Deny/d.txt")); code != 403 {
		t.Errorf("按另一种写法移动之后，禁止规则应该还在：%d", code)
	}
}

// 分大小写的存储上，只差大小写的两个目录一起受限；放行的规则、列表、没有这种重名的目录都和原来一样。
func TestCaseSensitiveStorage(t *testing.T) {
	g := newGW(t)
	g.put("/甲", "Probe", "")
	if g.exists("/甲/probe") {
		t.Skip("跑测试的硬盘不分大小写")
	}
	g.user("bob", "/")
	g.dirs("/甲/Pub", "/甲/pub", "/甲/Secret", "/甲/secret", "/甲/Pub/Sub", "/甲/Key", "/甲/key")
	for _, d := range []string{"Pub", "pub", "Secret", "secret", "Key", "key"} {
		g.put("/甲/"+d, "a.txt", d)
	}
	g.rule("/甲/Pub", "allow", access.List, access.Read)
	g.rule("/甲/Secret", "allow", access.List, access.Read)
	g.rule("/甲/secret", "allow", access.List, access.Read)
	g.rule("/甲/Key", "allow", access.List, access.Read)
	g.rule("/甲/key", "allow", access.List, access.Read)
	bob, admin := g.login("bob"), g.login("admin")
	names := func() string {
		t.Helper()
		code, out := list(bob, "/甲")
		if code != 200 {
			t.Fatalf("列目录：%d %v", code, out)
		}
		var ns []string
		for _, it := range out["items"].([]any) {
			ns = append(ns, it.(map[string]any)["name"].(string))
		}
		slices.Sort(ns)
		return strings.Join(ns, " ")
	}
	if got := names(); got != "Key Pub Secret key secret" {
		t.Errorf("允许规则按原样的大小写算：%s", got)
	}
	for p, want := range map[string]int{"/甲/Pub/a.txt": 200, "/甲/pub/a.txt": 403, "/甲/Secret/a.txt": 200, "/甲/secret/a.txt": 200} {
		if code, _, _ := bob.get("/d" + escaped(p)); code != want {
			t.Errorf("%s：%d，应为 %d", p, code, want)
		}
	}

	g.rule("/甲/Secret", "deny", access.Read)
	g.lock("/甲/Key", "opensesame")
	if got := names(); got != "Key Pub Secret key secret" {
		t.Errorf("禁止读取不影响列出名字：%s", got)
	}
	for _, p := range []string{"/甲/Secret/a.txt", "/甲/secret/a.txt", "/甲/Key/a.txt", "/甲/key/a.txt"} {
		if code, _, _ := bob.get("/d" + escaped(p)); code != 403 {
			t.Errorf("只差大小写的一起受限：%s %d", p, code)
		}
	}
	// 动的是另一个目录时，原来那一个的限制要留在原处。
	g.rename(admin, "/甲/secret", "x")
	g.rename(admin, "/甲/key", "y")
	if code, _, _ := bob.get("/d" + escaped("/甲/Secret/a.txt")); code != 403 {
		t.Errorf("给 secret 改名之后，Secret 的禁止规则不能丢：%d", code)
	}
	g.wantLocked("bob", "/甲/Key", "opensesame")

	// 上级要密码时，只知道旁边那个目录的密码，不能进原来要上级密码的目录：两个都要。
	g.dirs("/甲/Up", "/甲/Up/Box", "/甲/Up/box")
	g.put("/甲/Up/box", "a.txt", "UP")
	g.rule("/甲/Up", "allow", access.List, access.Read)
	g.lock("/甲/Up", "parentpw")
	g.lock("/甲/Up/Box", "siblingpw")
	fetch := func() int { code, _, _ := bob.get("/d" + escaped("/甲/Up/box/a.txt")); return code }
	unlock := func(pwd string) int {
		t.Helper()
		code, _ := bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/甲/Up/box", "password": pwd})
		return code
	}
	if fetch() != 403 || unlock("siblingpw") != 200 || fetch() != 403 {
		t.Error("只输了旁边那个目录的密码，不该进得去")
	}
	if unlock("wrong") != 403 || unlock("parentpw") != 200 || fetch() != 200 {
		t.Error("两个密码都输过之后应该进得去")
	}
}
