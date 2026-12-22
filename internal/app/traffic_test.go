package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/settings"
)

// moved 做一件事，返回这期间收进来、发出去多少字节，按“存储 用户 入口”分开。
func (g *gwEnv) moved(admin *client, f func()) map[string][2]int64 {
	g.t.Helper()
	read := func() map[string][2]int64 {
		admin.do("GET", "/api/v1/admin/traffic", nil) // 顺带把攒着的写进库
		rs, err := g.db.Query(`SELECT COALESCE(s.mount_path, '?') || ' ' || COALESCE(u.name, '?') || ' ' || source, bytes_in, bytes_out
			FROM traffic t LEFT JOIN storages s ON s.id = t.loc_id LEFT JOIN users u ON u.id = t.user_id`)
		if err != nil {
			g.t.Fatal(err)
		}
		defer rs.Close()
		out := map[string][2]int64{}
		for rs.Next() {
			var k string
			var in, o int64
			rs.Scan(&k, &in, &o)
			out[k] = [2]int64{in, o}
		}
		return out
	}
	before := read()
	f()
	got := read()
	for k, v := range got {
		if v = [2]int64{v[0] - before[k][0], v[1] - before[k][1]}; v == [2]int64{} {
			delete(got, k)
		} else {
			got[k] = v
		}
	}
	return got
}

// about 比较流量：驱动自己的接口调用（查大小之类）也会带上一点零头。
func (g *gwEnv) about(what string, got, want map[string][2]int64) {
	g.t.Helper()
	ok := len(got) == len(want)
	for k, w := range want {
		for i := range 2 {
			if d := got[k][i] - w[i]; d < 0 || d > 4<<10 {
				ok = false
			}
		}
	}
	if !ok {
		g.t.Errorf("%s：流量是 %v，应为 %v", what, got, want)
	}
}

func TestTrafficCount(t *testing.T) {
	g := newGW(t)
	g.remote("/远程")
	g.storage("/远程密", "crypt", map[string]any{"remote": "/远程", "password": "correct horse", "salt": "battery", "filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32"})
	admin := g.login("admin")
	const n = 200 << 10
	big := noise(n)
	type m = map[string][2]int64

	g.about("上传到本机", g.moved(admin, func() { g.save(admin, "/甲", "大.txt", big) }), m{"/甲 admin web": {n, 0}})
	g.about("从本机下载", g.moved(admin, func() { admin.do("GET", "/d"+escapePath("/甲/大.txt"), nil) }), m{"/甲 admin web": {0, n}})
	g.about("本机之间复制", g.moved(admin, func() {
		g.runTask(admin, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/大.txt"}, "dst": "/乙"})
	}), m{})
	g.about("复制到远程", g.moved(admin, func() {
		g.runTask(admin, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/大.txt"}, "dst": "/远程"})
	}), m{"/远程 admin task": {0, n}})
	g.about("从远程下载", g.moved(admin, func() { admin.do("GET", "/p"+escapePath("/远程/大.txt"), nil) }), m{"/远程 admin web": {n, n}})
	g.about("上传到远程上的加密库", g.moved(admin, func() { g.save(admin, "/远程密", "密.txt", big) }), m{"/远程 admin web": {n, n}})
	g.about("从加密库下载", g.moved(admin, func() { admin.do("GET", "/d"+escapePath("/远程密/密.txt"), nil) }), m{"/远程 admin web": {n, n}})
	g.about("列目录", g.moved(admin, func() { admin.do("GET", "/api/v1/fs/list?refresh=1&path=/"+escapePath("远程"), nil) }), m{})
	g.about("分享", g.moved(admin, func() {
		_, out := admin.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/大.txt"}, "allow_download": true, "allow_preview": true})
		newClient(t, g.ts.URL).do("GET", "/sd/"+out["id"].(string)+"/"+escapePath("大.txt"), nil)
	}), m{"/甲 admin share": {0, n}})
	g.about("打包", g.moved(admin, func() { g.zipGet(admin, "/甲/大.txt", "/远程/大.txt") }), m{"/甲 admin web": {0, n}, "/远程 admin web": {n, n}})

	// WebDAV 和 API 令牌各算各的入口；服务器里面自己复制不经过客户端。
	_, tok := admin.do("POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "脚本", "paths": []string{"/"}})
	_, app := admin.do("POST", "/api/v1/me/app-passwords", map[string]any{"name": "手机", "paths": []string{"/"}})
	send := func(method, p, body string, h map[string]string) {
		t.Helper()
		req, _ := http.NewRequest(method, g.ts.URL+p, strings.NewReader(body))
		if strings.HasPrefix(p, "/dav") {
			req.SetBasicAuth("admin", app["password"].(string))
		} else {
			req.Header.Set("Authorization", "Bearer "+tok["token"].(string))
		}
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if io.Copy(io.Discard, resp.Body); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s：%d", method, p, resp.StatusCode)
		}
	}
	g.about("API 令牌", g.moved(admin, func() { send("GET", "/d"+escapePath("/甲/大.txt"), "", nil) }), m{"/甲 admin api": {0, n}})
	g.about("WebDAV", g.moved(admin, func() {
		send("PUT", "/dav"+escapePath("/甲/网.txt"), big, nil)
		send("GET", "/dav"+escapePath("/甲/网.txt"), "", nil)
	}), m{"/甲 admin webdav": {n, n}})
	g.about("WebDAV 复制", g.moved(admin, func() {
		send("COPY", "/dav"+escapePath("/甲/网.txt"), "", map[string]string{"Destination": g.ts.URL + "/dav" + escapePath("/甲/网2.txt")})
	}), m{})

	_, out := admin.do("GET", "/api/v1/admin/traffic", nil)
	if days := out["days"].([]any); len(days) != 30 || days[29].(map[string]any)["out"].(float64) < 9*n {
		t.Errorf("30 天的图：%v", days[len(days)-1])
	}
	users := out["by"].(map[string]any)["users"].([]any)
	if len(users) != 1 || users[0].(map[string]any)["name"] != "admin" {
		t.Errorf("按用户：%v", users)
	}
	g.auth.CreateUser("bob", "password1", "user", "/")
	if code, _ := g.login("bob").do("GET", "/api/v1/admin/traffic", nil); code != 403 {
		t.Errorf("普通用户能看流量统计：%d", code)
	}
}

// 用到提醒线、用完各提醒一次；额度改大之后，到了新的线再提醒。
func TestTrafficAlert(t *testing.T) {
	g := newGW(t)
	got := make(chan string, 20)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got <- m["event"].(string) + " " + m["title"].(string)
	}))
	defer hook.Close()
	admin := g.login("admin")
	admin.do("PUT", "/api/v1/admin/notify/webhook", map[string]any{"enabled": true, "config": map[string]string{"url": hook.URL}})
	quota := func(gb int, count string) {
		t.Helper()
		if code, out := admin.do("PUT", "/api/v1/admin/settings/traffic", map[string]any{"quota_gb": gb, "count": count, "alert": 80, "tz": "UTC"}); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
	}
	expect := func(want string) {
		t.Helper()
		select {
		case m := <-got:
			if m != want {
				t.Fatalf("收到 %q，应为 %q", m, want)
			}
		case <-time.After(map[bool]time.Duration{true: 300 * time.Millisecond, false: 5 * time.Second}[want == ""]):
			if want != "" {
				t.Fatalf("没有收到 %q", want)
			}
		}
	}
	used := func(gb int64) {
		g.fs.Flow.Count(flow.Tag{Source: flow.Web}, gb<<30, gb<<30)
		admin.do("GET", "/api/v1/admin/traffic", nil)
	}
	used(85)
	quota(100, settings.CountOut)
	expect("traffic 本月流量用了 85%")
	quota(100, settings.CountOut)
	expect("")
	quota(100, settings.CountBoth)
	expect("traffic 本月流量用完了")
	quota(200, settings.CountOut)
	expect("")
	used(80)
	quota(200, settings.CountOut)
	expect("traffic 本月流量用了 82%")

	for _, v := range []map[string]any{{"quota_gb": -1, "count": "out", "alert": 80}, {"quota_gb": 1, "count": "x", "alert": 80}, {"quota_gb": 1, "count": "out", "alert": 0}, {"quota_gb": 1, "count": "out", "alert": 80, "tz": "火星"}} {
		if code, _ := admin.do("PUT", "/api/v1/admin/settings/traffic", v); code != 400 {
			t.Errorf("%v 应该被拒绝：%d", v, code)
		}
	}
}
