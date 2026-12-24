package auth

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/store"
)

func TestNormalizeScopes(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string // 逗号连接；以 ! 开头表示应该报错
	}{
		{[]string{"/a"}, "/a"},
		{[]string{"/a/", "a", `\a`}, "/a"},                    // 写法不同的同一个目录
		{[]string{"/a/b", "/a"}, "/a"},                        // 子目录被父目录包含，不管顺序
		{[]string{"/a", "/a/b/c", "/a/b"}, "/a"},              // 多层
		{[]string{"/photos2", "/photos"}, "/photos,/photos2"}, // 名字前缀相同的兄弟目录互不包含
		{[]string{"/b", "/a/x", "/c/y", "/c"}, "/a/x,/b,/c"},  // 排好序
		{[]string{"/a", "/", "/b/c"}, "/"},                    // 根目录包含一切
		{[]string{"/照片/2024", "/照片", "/文档"}, "/文档,/照片"},
		{nil, "!"},
		{[]string{}, "!"},
		{[]string{"/a/../b"}, "!"},
	} {
		got, err := NormalizeScopes(c.in)
		if strings.HasPrefix(c.want, "!") {
			if err == nil {
				t.Errorf("%q 应该报错，得到 %q", c.in, got)
			}
			continue
		}
		if err != nil || strings.Join(got, ",") != c.want {
			t.Errorf("%q → %q（%v），期望 %q", c.in, got, err, c.want)
		}
	}

	// 个数上限按整理之后算：被包含的不占名额。
	var many []string
	for i := 0; i < MaxScopes; i++ {
		many = append(many, "/d"+strconv.Itoa(i), "/d"+strconv.Itoa(i)+"/子")
	}
	if got, err := NormalizeScopes(many); err != nil || len(got) != MaxScopes {
		t.Fatalf("整理后正好 %d 个应该可以：%d %v", MaxScopes, len(got), err)
	}
	if _, err := NormalizeScopes(append(many, "/再多一个")); err == nil {
		t.Fatal("超过上限应该报错")
	}

	// 每个目录的长度按字节算，正好到上限的可以；多余的斜杠不占。
	long := "/" + strings.Repeat("照", (maxScopeLen-1)/3)
	if got, err := NormalizeScopes([]string{"//" + long + "//"}); err != nil || len(got[0]) != maxScopeLen {
		t.Fatalf("正好 %d 字节应该可以：%v", maxScopeLen, err)
	}
	for _, in := range [][]string{{long + "a"}, {"/a", long + "a"}, {"/", long + "a"}} {
		if _, err := NormalizeScopes(in); err == nil {
			t.Fatal("太长的目录应该报错")
		}
	}
}

func TestScopeMatch(t *testing.T) {
	s := []string{"/公共/文档", "/私人/照片"}
	for p, want := range map[string]bool{
		"/公共/文档": true, "/公共/文档/a": true, "/私人/照片/b/c": true,
		"/": false, "/公共": false, "/公共/文档2": false, "/私人/照片2/x": false,
	} {
		if InScopes(s, p) != want {
			t.Errorf("InScopes(%q) 应该是 %v", p, want)
		}
	}
	if got := LeadsTo(s, "/"); strings.Join(got, ",") != "/公共/文档,/私人/照片" {
		t.Errorf("根目录通往两个限定目录：%q", got)
	}
	if got := LeadsTo(s, "/私人"); strings.Join(got, ",") != "/私人/照片" {
		t.Errorf("/私人 只通往 /私人/照片：%q", got)
	}
	if got := LeadsTo(s, "/私人/照片"); len(got) != 0 {
		t.Errorf("限定目录本身不算通往：%q", got)
	}
	if InScopes(nil, "/") || InScopes([]string{"/"}, "/") != true {
		t.Error("空列表什么都不包含；根目录包含根目录")
	}
}

// 真正进得去的是根目录和限定目录的交集。
func TestScopesIn(t *testing.T) {
	for _, c := range []struct {
		root, scopes, want string // 逗号连接
	}{
		{"/", "/", "/"},
		{"/", "/a,/b/c", "/a,/b/c"},
		{"/a", "/", "/a"},                    // 限定的目录在根目录上面：整个根目录
		{"/a/b", "/a,/c", "/a/b"},            //
		{"/a/b", "/a/b", "/a/b"},             // 正好是根目录
		{"/a", "/a/b,/a/c/d", "/a/b,/a/c/d"}, // 在根目录里面
		{"/a", "/a/b,/c", "/a/b"},            // 根目录外面的去掉
		{"/a", "/ab", ""},                    // 名字开头一样的兄弟目录互不包含，两个方向都是
		{"/ab", "/a", ""},
		{"a/", "/a/b", "/a/b"}, // 根目录写法不规范
	} {
		got := ScopesIn(c.root, strings.Split(c.scopes, ","))
		if strings.Join(got, ",") != c.want {
			t.Errorf("根目录 %s、限定 %s → %q，期望 %q", c.root, c.scopes, got, c.want)
		}
	}
	if got := ScopesIn("/", nil); got == nil || len(got) != 0 {
		t.Errorf("一个目录都没有时进不去任何地方：%#v", got)
	}
}

// 存进数据库的目录列表读出来坏了时，这个凭据直接失效，不会放宽成全部目录。
func TestScopeCorruptDenies(t *testing.T) {
	db, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer db.Close()
	s := New(db)
	u, _ := s.CreateUser("erin", "password1", RoleUser, "/")
	plain, _, err := s.CreateAppPassword(u, "坏的", []string{"/a"}, false)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.CreateMCPToken(u, MCPTokenInput{Name: "坏的", Paths: []string{"/a"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"[]", "not json", `"/a"`} {
		db.Exec(`UPDATE app_passwords SET paths = ?`, raw)
		db.Exec(`UPDATE mcp_tokens SET paths = ?`, raw)
		if _, err := s.CheckAppPassword(t.Context(), "erin", plain, "192.0.2.9"); err == nil {
			t.Fatalf("目录列表是 %q 时应用密码应该失效", raw)
		}
		if _, err := s.CheckMCPToken(t.Context(), tok, "192.0.2.9"); err == nil {
			t.Fatalf("目录列表是 %q 时 API 令牌应该失效", raw)
		}
	}
}
