package gateway

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/store"
)

// 建好凭据以后管理员把用户的根目录改成别的（变小、变大、换成兄弟目录、名字互为开头、只差大小写或空格），不管怎么组合：
// 能打开的始终是“现在的根目录 ∩ 建的时候选的目录”，显示的目录说的就是这些，照着显示的交回来、只改名字，存着的不变。
func TestScopesFollowRoot(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	users := auth.New(db)
	acc, _ := access.New(db)
	bob, err := users.CreateUser("bob", "password1", auth.RoleUser, "/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/", Actions: access.AllActions, Effect: "allow"}); err != nil {
		t.Fatal(err)
	}
	_, tok, err := users.CreateMCPToken(bob, auth.MCPTokenInput{Name: "x", Paths: []string{"/"}})
	if err != nil {
		t.Fatal(err)
	}
	_, app, err := users.CreateAppPassword(bob, "x", []string{"/"}, false)
	if err != nil {
		t.Fatal(err)
	}

	dirs := []string{"/", "/甲", "/甲/小王", "/甲/小王/照片", "/甲/小王/小王", "/甲/小王/甲", "/甲/小王二", "/甲/小王二/照片", "/甲/小王 ", "/甲/ 小王", "/甲/bob", "/甲/BOB", "/甲乙", "/甲乙/小王", "/乙/甲"}
	within := func(dirs []string, p string) bool {
		return slices.ContainsFunc(dirs, func(d string) bool { return d == "/" || p == d || strings.HasPrefix(p, d+"/") })
	}
	rooted := func(root string) *auth.User { u := *bob; u.Root = root; return &u }
	no := false
	for i, a := range dirs {
		for _, b := range dirs[i:] { // a、b 相同时就是只选了一个
			picked := []string{b, a}
			for _, before := range dirs {
				if !within([]string{before}, a) || !within([]string{before}, b) {
					continue // 在当时的根目录外面，选不到
				}
				old := rooted(before)
				all, err := joinScopes(old, []string{access.Strip(old, b), access.Strip(old, a)})
				if err != nil {
					t.Fatal(err)
				}
				stored, err := auth.NormalizeScopes(all)
				if err != nil {
					t.Fatal(err)
				}
				for _, root := range dirs {
					now := rooted(root + "/") // 根目录末尾多个斜杠不影响
					shown := shownScopes(now, stored)
					say := func(what string, got any) {
						t.Helper()
						t.Fatalf("根目录 %q 时选了 %q，根目录改成 %q：%s（存着 %q，显示 %q，得到 %v）", before, picked, root, what, stored, shown, got)
					}
					seen := []string{}
					for _, p := range shown {
						g, err := access.Join(now, p)
						if err != nil {
							say("显示的目录用不了", err)
						}
						seen = append(seen, g)
					}
					limited := (&auth.AppCredential{User: now, Paths: stored}).Limited()
					for _, p := range dirs {
						want := within([]string{root}, p) && within(picked, p)
						if got := acc.Decide(limited, p, access.Read) == nil; got != want {
							say("能不能打开 "+p+" 不对", got)
						}
						if within(seen, p) != want {
							say("显示的和真正能打开的不一样："+p, !want)
						}
					}
					back, err := newScopes(now, shown)
					if len(shown) == 0 {
						if err == nil {
							say("一个目录都没有时应该要求重新选", back)
						}
						continue
					}
					if err != nil {
						say("照着显示的交回来应该能存", err)
					}
					for table, id := range map[string]int64{"mcp_tokens": tok.ID, "app_passwords": app.ID} {
						if _, err := db.Exec(`UPDATE `+table+` SET paths = ? WHERE id = ?`, auth.EncodeScopes(stored), id); err != nil {
							t.Fatal(err)
						}
					}
					if _, v, err := users.UpdateMCPToken(now, tok.ID, auth.MCPTokenUpdate{Name: "新名字", Paths: back, ReadOnly: &no}); err != nil || !slices.Equal(v.Paths, stored) {
						say("令牌只改名字，存着的目录变了", v.Paths)
					}
					if _, v, err := users.UpdateAppPassword(now, app.ID, auth.AppPasswordUpdate{Name: "新名字", Paths: back, ReadOnly: &no}); err != nil || !slices.Equal(v.Paths, stored) {
						say("应用密码只改名字，存着的目录变了", v.Paths)
					}
				}
			}
		}
	}
}
