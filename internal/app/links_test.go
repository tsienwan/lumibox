package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 分享和收文件链接：“全部”里列出来的路径从整个网盘算起，自己的从自己的根目录算起。
// 根目录不是 / 的人把看到的原样存回去，指的必须还是原来那个地方，不能再拼一层根目录。
func TestLinksRootedAdmin(t *testing.T) {
	for _, k := range []struct {
		name, api string
		body      func(p string) map[string]any
	}{
		{"分享", "/api/v1/shares", func(p string) map[string]any {
			return map[string]any{"paths": []string{p}, "allow_download": true, "remark": "改过"}
		}},
		{"收文件", recvLinks, func(p string) map[string]any { return linkBody(p, "title", "改过") }},
	} {
		t.Run(k.name, func(t *testing.T) {
			g := newGW(t)
			g.fs.Mkdir(g.ctx, "/甲", "照片")
			g.fs.Mkdir(g.ctx, "/甲", "文档")
			for _, p := range []string{"/甲", "/乙"} {
				g.rule(p, "allow", access.List, access.Read, access.Write, access.Share)
			}
			g.user("bob", "/")
			g.user("eve", "/甲")
			if _, err := g.auth.CreateUser("sub", "password1", auth.RoleAdmin, "/甲"); err != nil {
				t.Fatal(err)
			}
			bob, eve, sub := g.login("bob"), g.login("eve"), g.login("sub")
			// at 是一条里写的路径；看得到的列表里没有这一条时返回空。
			at := func(m map[string]any) string {
				if l, ok := m["paths"].([]any); ok && len(l) == 1 {
					return l[0].(string)
				}
				p, _ := m["path"].(string)
				return p
			}
			listed := func(c *client, q, id string) string {
				t.Helper()
				_, out := c.do("GET", k.api+q, nil)
				items, ok := out["items"].([]any)
				if raw, isRaw := out["_raw"].(string); !ok && isRaw {
					json.Unmarshal([]byte(raw), &items)
				}
				for _, x := range items {
					if m := x.(map[string]any); m["id"] == id {
						return at(m)
					}
				}
				return ""
			}
			create := func(c *client, p string) string {
				t.Helper()
				code, out := c.do("POST", k.api, k.body(p))
				if code != 200 || at(out) != p {
					t.Fatalf("新建 %s：%d %v", p, code, out)
				}
				return out["id"].(string)
			}
			// again 把列表里看到的原样存回去两次。
			again := func(c *client, q, id, want string) {
				t.Helper()
				for range 2 {
					if p := listed(c, q, id); p != want {
						t.Fatalf("列出来是 %q，应为 %q", p, want)
					}
					if code, out := c.do("PUT", k.api+"/"+id+q, k.body(listed(c, q, id))); code != 200 || at(out) != want {
						t.Fatalf("原样存回 %s：%d %v", want, code, out)
					}
				}
				if p := listed(c, q, id); p != want {
					t.Errorf("存回去之后变成了 %q，应为 %q", p, want)
				}
			}

			id, far := create(bob, "/甲/照片"), create(bob, "/乙")
			again(sub, "?all=1", id, "/甲/照片")
			again(bob, "", id, "/甲/照片")
			// 碰巧有多拼一层的目录时不会报错，只会悄悄指到别处，也不行。
			g.fs.Mkdir(g.ctx, "/甲", "甲")
			g.fs.Mkdir(g.ctx, "/甲/甲", "照片")
			again(sub, "?all=1", id, "/甲/照片")
			if code, out := sub.do("PUT", k.api+"/"+id+"?all=1", k.body("/甲/文档")); code != 200 || listed(bob, "", id) != "/甲/文档" {
				t.Errorf("换一个目录：%d %v", code, out)
			}

			// 自己的照旧从自己的根目录算起，新建、列出来、存回去都一样。
			mine := create(sub, "/照片")
			again(sub, "", mine, "/照片")
			again(sub, "?all=1", mine, "/甲/照片")

			// 根目录外面的看得到，存不了，也存不出去。
			for _, p := range []string{"/乙", "/", "/甲/../乙", "/甲乙", "/照片"} {
				if code, out := sub.do("PUT", k.api+"/"+far+"?all=1", k.body(p)); code != 403 {
					t.Errorf("根目录外面的 %s：%d %v", p, code, out)
				}
			}
			if p := listed(bob, "", far); p != "/乙" {
				t.Errorf("根目录外面的被改成了 %q", p)
			}

			// 不是管理员时 all=1 不起作用：读和写都还是从他自己的根目录算起，也看不到别人的。
			own := create(eve, "/照片")
			again(eve, "?all=1", own, "/照片")
			if code, _ := eve.do("PUT", k.api+"/"+id+"?all=1", k.body("/甲/照片")); code != 404 || listed(eve, "?all=1", id) != "" {
				t.Errorf("普通用户碰到了别人的：%d", code)
			}
			if code, out := eve.do("POST", k.api+"?all=1", k.body("/照片")); code != 200 || !strings.HasPrefix(at(out), "/照片") {
				t.Errorf("%d %v", code, out)
			}
		})
	}
}

// 管理员把用户的根目录换到别处以后，原来的分享和收文件链接到了外面，已经不能用。只改备注、把看到的路径原样存回去，
// 不能再拼一层根目录：碰巧有同名目录时，已经发出去的链接会悄悄换成另一个目录。根目录改回来，原来的照样能用、能改。
func TestLinksAfterRootChange(t *testing.T) {
	for _, k := range []struct {
		name, api string
		body      func(p string) map[string]any
	}{
		{"分享", "/api/v1/shares", func(p string) map[string]any {
			return map[string]any{"paths": []string{p}, "allow_download": true, "remark": "改过"}
		}},
		{"收文件", recvLinks, func(p string) map[string]any { return linkBody(p, "title", "改过") }},
	} {
		t.Run(k.name, func(t *testing.T) {
			g := newGW(t)
			for _, d := range [][2]string{{"/甲", "旧家"}, {"/甲/旧家", "照片"}, {"/甲", "新家"}, {"/甲/新家", "甲"}, {"/甲/新家/甲", "旧家"}, {"/甲/新家/甲/旧家", "照片"}} {
				g.fs.Mkdir(g.ctx, d[0], d[1])
			}
			g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Share)
			u := g.user("bob", "/甲/旧家")
			code, out := g.login("bob").do("POST", k.api, k.body("/照片"))
			if code != 200 {
				t.Fatalf("%d %v", code, out)
			}
			id := out["id"].(string)
			// 换根目录，把列表里看到的原样存回去。
			again := func(root string, want int) {
				t.Helper()
				if _, err := g.auth.SaveUser(g.admin, u.ID, auth.UserInput{Name: "bob", Role: auth.RoleUser, Root: root}); err != nil {
					t.Fatal(err)
				}
				bob := g.login("bob")
				_, out := bob.do("GET", k.api, nil)
				raw, _ := out["_raw"].(string)
				if raw == "" {
					b, _ := json.Marshal(out["items"])
					raw = string(b)
				}
				var l []struct {
					Path  string
					Paths []string
				}
				if err := json.Unmarshal([]byte(raw), &l); err != nil || len(l) != 1 {
					t.Fatalf("列不出来：%v %s", err, raw)
				}
				if code, out := bob.do("PUT", k.api+"/"+id, k.body(strings.Join(append(l[0].Paths, l[0].Path), ""))); code != want {
					t.Errorf("根目录是 %s 时原样存回 %+v：%d %v，应为 %d", root, l[0], code, out, want)
				}
				if _, out := g.login("admin").do("GET", k.api+"?all=1", nil); !strings.Contains(fmt.Sprint(out), "/甲/旧家/照片") || strings.Contains(fmt.Sprint(out), "新家") {
					t.Errorf("根目录是 %s 时链接指到了别处：%v", root, out)
				}
			}
			again("/甲/新家", 403)
			again("/甲/旧家", 200)
			again("/甲", 200)
			again("/甲/旧家/照片", 200)
		})
	}
}
