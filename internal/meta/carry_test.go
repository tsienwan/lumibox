package meta

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/store"
)

// 目标那里已经有设置时怎么合：整个换过来的以自己的为准；并进去的以那里的为准，已经要密码的不换，隐藏规则都算。
func TestJoin(t *testing.T) {
	str := func(v string, self bool) *Field[string] { return &Field[string]{Value: v, Self: self} }
	hide := func(self bool, v ...string) *Field[[]string] { return &Field[[]string]{Value: v, Self: self} }
	mine := &Meta{Path: "/a", Password: str("mine", false), Hide: hide(false, "x", "y"), Sort: str("size", false)}
	there := &Meta{Path: "/b", Password: str("there", true), Hide: hide(true, "y", "z"), Readme: str("r", true)}
	s := &Store{m: map[string]*Meta{"/b": there, "/up": {Password: str("up", false), Hide: hide(false, "u")}, "/self": {Password: str("self", true)}}}
	for _, c := range []struct {
		name      string
		got, want Meta
	}{
		{"换到没有设置的地方", over("/n", mine, nil), Meta{Path: "/n", Password: str("mine", false), Hide: hide(false, "x", "y"), Sort: str("size", false)}},
		{"整个换过来", over("/b", mine, there), Meta{Path: "/b", Password: str("mine", false), Hide: hide(false, "x", "y"), Readme: str("r", true), Sort: str("size", false)}},
		{"并进没有设置的地方", s.into("/n", mine), Meta{Path: "/n", Password: str("mine", false), Hide: hide(false, "x", "y"), Sort: str("size", false)}},
		{"并进有设置的地方", s.into("/b", mine), Meta{Path: "/b", Password: str("there", true), Hide: hide(false, "y", "z", "x"), Readme: str("r", true), Sort: str("size", false)}},
		{"并进继承着设置的地方", s.into("/up/n", mine), Meta{Path: "/up/n", Hide: hide(false, "u", "x", "y"), Sort: str("size", false)}},
		{"上级的密码只管它自己", s.into("/self/n", mine), Meta{Path: "/self/n", Password: str("mine", false), Hide: hide(false, "x", "y"), Sort: str("size", false)}},
	} {
		got, _ := json.Marshal(c.got)
		want, _ := json.Marshal(c.want)
		if string(got) != string(want) {
			t.Errorf("%s：\n得到 %s\n应为 %s", c.name, got, want)
		}
	}
	if there.Hide.Value[0] != "y" || len(there.Hide.Value) != 2 || !there.Password.Self {
		t.Error("不能改到原来的设置")
	}
	if encode(Meta{Path: "/x"}) != "" {
		t.Error("什么都没设时不该留下一条空的")
	}
}

// 有的存储不分大小写：目录密码连只差大小写的写法也管，跟着走时复制一份、原来的留着；其余字段只管原样的写法。
func TestPasswordFoldsCase(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, _ := New(db)
	set := func(p, pwd, readme string, self bool) {
		t.Helper()
		m := Meta{Path: p}
		if pwd != "" {
			m.Password = &Field[string]{Value: pwd, Self: self}
		}
		if readme != "" {
			m.Readme = &Field[string]{Value: readme}
		}
		if err := s.Save(m, func(x string) (string, error) { return x, nil }); err != nil {
			t.Fatal(err)
		}
	}
	// 生效的密码写成“密码@设在哪里”，还要另一个时写在加号后面。
	pwd := func(p string) string {
		e := s.Resolve(p)
		out := e.PasswordHash + "@" + e.PasswordPath
		if e.AlsoHash != "" {
			out += "+" + e.AlsoHash
		}
		return out
	}
	want := func(p, w string) {
		t.Helper()
		if got := pwd(p); got != w {
			t.Errorf("%s 的密码是 %s，应为 %s", p, got, w)
		}
	}
	set("/n/Big", "big", "说明", false)
	set("/n/Big/In", "in", "", false)
	set("/n/Self", "self", "", true)
	set("/up", "up", "", false)
	set("/up/Side", "side", "", false)
	want("/n/Big/x", "big@/n/Big")
	want("/n/big/x", "big@/n/Big")
	want("/N/BIG./in/x", "in@/n/Big/In")
	want("/n/bigger", "@")
	want("/n/SELF", "self@/n/Self")
	want("/n/SELF/x", "@")
	want("/up/Side/x", "side@/up/Side") // 原样写着的，只要它自己的，和原来一样
	want("/up/side/x", "side@/up/Side+up")
	want("/UP/x", "up@/up")
	if e := s.Resolve("/n/big"); e.Readme != "" {
		t.Error("说明只管原样的写法")
	}
	if got := strings.Join(s.LockedUnder("/N"), " "); got != "/n/Big /n/Big/In /n/Self" {
		t.Errorf("下面设了密码的：%s", got)
	}
	if got := strings.Join(s.LockedUnder("/n/BIG"), " "); got != "/n/Big/In" {
		t.Errorf("它自己不算在下面：%s", got)
	}

	// 两种写法都有设置时，正好写着的优先。
	set("/n/big", "small", "", false)
	want("/n/big/x", "small@/n/big")
	want("/n/Big/x", "big@/n/Big")
	want("/n/BIG/x", "big@/n/Big")
	s.Delete("/n/big")

	// 按另一种写法改名：没动成就撤回；动成了两边都有，自己的说明等其他设置照旧跟着走。
	set("/n/big", "", "小写的说明", false)
	mv := follow.Move{From: "/n/big", To: "/n/New"}
	for _, r := range []follow.Result{follow.Undone, follow.Done} {
		settle, err := s.Carry(mv)
		if err != nil || settle == nil {
			t.Fatal(err)
		}
		want("/n/New/x", "big@/n/New")
		if err := settle(r); err != nil {
			t.Fatal(err)
		}
		if r == follow.Undone {
			want("/n/New/x", "@")
		}
	}
	want("/n/New/x", "big@/n/New")
	want("/n/New/In/x", "in@/n/New/In")
	want("/n/Big/x", "big@/n/Big")
	want("/n/Big/In/x", "in@/n/Big/In")
	if s.Resolve("/n/New").Readme != "小写的说明" {
		t.Error("自己的说明应该跟着走")
	}
	if _, ok := s.Get("/n/big"); ok {
		t.Error("正好写着旧路径的设置应该搬走了")
	}

	// 改回去：目录自己带着的那份照样跟着走，不能因为旁边有只差大小写的同一个密码就省掉。
	settle, err := s.Carry(follow.Move{From: "/n/New", To: "/n/big"})
	if err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatal(err)
	}
	want("/n/big/x", "big@/n/big")
	want("/n/big/In/x", "in@/n/big/In")
	if m, _ := s.Get("/n/big"); m.Readme == nil {
		t.Errorf("说明要带上：%+v", m)
	}
	// 换密码时两份一起换，去掉时只去掉那一份。
	set("/n/Big", "big2", "说明", true)
	want("/n/big/x", "big2@/n/big")
	set("/n/big", "big", "", false)
	want("/n/Big", "big@/n/Big")
	if m, _ := s.Get("/n/Big"); m.Readme == nil || !m.Password.Self {
		t.Errorf("一起换密码时，别的设置不能动：%+v", m)
	}
	set("/n/Big", "big", "说明", false)
	// 途中换过密码的，两边不一样了，要带上。
	if settle, err = s.Carry(follow.Move{From: "/n/big", To: "/n/New"}); err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatal(err)
	}
	set("/n/New", "changed", "", false)
	if settle, err = s.Carry(follow.Move{From: "/n/New", To: "/n/big"}); err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatal(err)
	}
	want("/n/big/x", "changed@/n/big")
	want("/n/Big/x", "big@/n/Big")
	s.Delete("/n/big")
	// 只改大小写：密码跟着换成新的写法，不能把正在搬走的那一份当成已经有了。
	set("/m/Only", "only", "", false)
	if settle, err = s.Carry(follow.Move{From: "/m/Only", To: "/m/only"}); err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatal(err)
	}
	want("/m/only/x", "only@/m/only")

	// 并进已有的目录：两边的密码按同样的办法比。
	set("/t/box", "other", "", false)
	if _, err := s.Carry(follow.Move{From: "/n/BIG", To: "/t/Box", Merge: true}); !errors.Is(err, ErrPasswords) {
		t.Errorf("两边的密码不一样，不该合到一起：%v", err)
	}
	set("/t/box", "big", "", false)
	s.Delete("/n/Big/In")
	s.Delete("/n/big/In")
	settle, err = s.Carry(follow.Move{From: "/n/BIG", To: "/t/Box", Merge: true})
	if err != nil || settle == nil {
		t.Fatalf("两边的密码一样，应该能合：%v", err)
	}
	settle(follow.Done)
	want("/t/Box/x", "big@/t/box") // 那里本来就要这个密码，不用再写一份
	if _, ok := s.Get("/t/Box"); ok {
		t.Error("没有别的设置要带，不该留下一条空的")
	}
}
