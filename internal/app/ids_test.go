package app

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
)

// ok 发一个应该成功的请求，返回结果里的编号（没有就是 0）。
func (c *client) ok(method, p string, body any) int64 {
	c.t.Helper()
	code, out := c.do(method, p, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, p, code, out)
	}
	id, _ := out["id"].(float64)
	return int64(id)
}

func userBody(name string, groups ...int64) map[string]any {
	return map[string]any{"name": name, "password": "password1", "role": "user", "root": "/", "groups": groups}
}

// 删掉用户以后，他的没到期的签名地址不能用；再新建一个用户也不会重新能用，操作记录也不会算到新用户名下。
func TestDeletedUserLinksStayDead(t *testing.T) {
	g := newGW(t)
	g.put("/甲", "a.txt", "正文")
	g.put("/甲", "0.ts", "一段")
	g.put("/甲", "片.m3u8", "#EXTM3U\n0.ts\n")
	g.rule("/甲", "allow", access.List, access.Read)
	admin := g.login("admin")
	bobID := admin.ok("POST", "/api/v1/admin/users", userBody("bob"))
	_, out := g.login("bob").do("POST", "/api/v1/fs/links", map[string]any{"paths": []string{"/甲/a.txt", "/甲/片.m3u8"}})
	files, _ := out["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("取下载地址：%v", out)
	}
	anon := newClient(t, g.ts.URL)
	links := map[string]string{} // 地址 → 内容
	open := func(u string) {
		t.Helper()
		code, _, body := anon.get(u)
		if code != 200 {
			t.Fatalf("删掉用户之前应该能下载 %s：%d %s", u, code, body)
		}
		links[u] = body
	}
	var list string
	for _, f := range files {
		u, _ := url.Parse(f.(map[string]any)["url"].(string))
		if filepath.Ext(u.Path) == ".m3u8" {
			q := u.Query()
			q.Del("download") // 播放时才改写里面的地址
			u.RawQuery = q.Encode()
			list = u.String()
		}
		open(u.String())
	}
	seg := regexp.MustCompile(`(?m)^/[dp]/.*$`).FindString(links[list])
	if seg == "" {
		t.Fatalf("播放列表里应该有签名地址：%q", links[list])
	}
	open(seg)

	dead := func(when string) {
		t.Helper()
		for u := range links {
			if code, _, body := anon.get(u); code == 200 {
				t.Errorf("%s，%s 不该还能下载：%s", when, u, body)
			}
		}
	}
	admin.ok("DELETE", fmt.Sprint("/api/v1/admin/users/", bobID), nil)
	dead("删掉用户以后")
	eveID := admin.ok("POST", "/api/v1/admin/users", userBody("eve"))
	if eveID <= bobID {
		t.Errorf("新用户拿到了用过的编号 %d", eveID)
	}
	eve := g.login("eve")
	if code, _, _ := eve.get("/d" + escaped("/甲/a.txt")); code != http.StatusOK {
		t.Fatalf("新用户自己应该能下载：%d", code) // 不然下面的“不能用”说明不了什么
	}
	dead("新建用户以后")
	var n int
	g.db.QueryRow(`SELECT COUNT(*) FROM events WHERE user_id = ? AND user_name <> 'eve'`, eveID).Scan(&n)
	if n != 0 {
		t.Errorf("有 %d 条操作记录算到了新用户名下", n)
	}
}
