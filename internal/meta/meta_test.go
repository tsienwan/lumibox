package meta

import (
	"path/filepath"
	"testing"

	"github.com/tsienwan/lumibox/internal/store"
)

func TestFieldInheritance(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, _ := New(db)
	hash := func(p string) (string, error) { return "h:" + p, nil }
	must := func(m Meta) {
		if err := s.Save(m, hash); err != nil {
			t.Fatal(err)
		}
	}
	must(Meta{Path: "/a", Password: &Field[string]{Value: "pw"}, Hide: &Field[[]string]{Value: []string{`^\.`}}, Readme: &Field[string]{Value: "A"}})
	must(Meta{Path: "/a/b", Readme: &Field[string]{Value: "B", Self: true}})
	must(Meta{Path: "/c", Password: &Field[string]{Value: "c", Self: true}})

	// 子目录只设了 readme，父目录的密码和隐藏规则照样生效（OpenList 在这里会整体失效）。
	e := s.Resolve("/a/b")
	if e.PasswordHash != "h:pw" || e.PasswordPath != "/a" || !e.Hidden(".git") || e.Readme != "B" {
		t.Fatalf("/a/b 的生效结果不对：%+v", e)
	}
	// “只作用于本目录”的 readme 不往下继承，回退到更上层的。
	if e := s.Resolve("/a/b/c"); e.Readme != "A" {
		t.Fatalf("/a/b/c 应该继承 /a 的 readme：%q", e.Readme)
	}
	// 只作用于本目录的密码不影响子目录。
	if e := s.Resolve("/c/d"); e.PasswordHash != "" {
		t.Fatal("只作用于本目录的密码不应该往下继承")
	}
	if e := s.Resolve("/c"); e.PasswordHash != "h:c" {
		t.Fatal("本目录的密码应该生效")
	}
	// 留空密码表示保留原来的。
	must(Meta{Path: "/a", Password: &Field[string]{}, Readme: &Field[string]{Value: "A2"}})
	if e := s.Resolve("/a"); e.PasswordHash != "h:pw" || e.Readme != "A2" {
		t.Fatal("保存时应该保留原来的密码")
	}
	if err := s.Save(Meta{Path: "/x", Hide: &Field[[]string]{Value: []string{"("}}}, hash); err == nil {
		t.Fatal("坏正则应该被拒绝")
	}
	for _, m := range s.List() {
		if m.Password != nil && m.Password.Value != "" {
			t.Fatal("列表里不应该带密码哈希")
		}
	}
}
