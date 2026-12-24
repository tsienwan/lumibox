package access

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/store"
)

func newEngine(t *testing.T) (*Engine, *auth.Service) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	return e, auth.New(db)
}

func TestJoinStrip(t *testing.T) {
	jailed := &auth.User{Role: auth.RoleUser, Root: "/home/alice"}
	if _, err := Join(jailed, "/a/../../etc"); err == nil {
		t.Fatal("带 .. 的路径应该被拒绝")
	}
	g, err := Join(jailed, "/docs/a.txt")
	if err != nil || g != "/home/alice/docs/a.txt" {
		t.Fatalf("拼接根目录不对：%q %v", g, err)
	}
	if Strip(jailed, g) != "/docs/a.txt" || Strip(jailed, "/home/alice") != "/" {
		t.Fatal("去掉根目录不对")
	}
	// 名字开头一样的兄弟目录不在根目录里，不能切成半个名字；根目录的上级也一样，都原样返回。
	for _, p := range []string{"/home/alice2", "/home/alice2/a.txt", "/home", "/"} {
		if got := Strip(jailed, p); got != p {
			t.Errorf("根目录外面的 %s 应该原样返回，得到 %q", p, got)
		}
	}
	if got := Strip(&auth.User{Root: "/"}, "/a/b"); got != "/a/b" {
		t.Errorf("没有限定根目录时原样返回，得到 %q", got)
	}
}

func TestDecide(t *testing.T) {
	e, au := newEngine(t)
	alice, _ := au.CreateUser("alice", "password1", auth.RoleUser, "/")
	bob, _ := au.CreateUser("bob", "password1", auth.RoleUser, "/")
	admin := &auth.User{ID: 99, Role: auth.RoleAdmin, Root: "/"}
	g, _ := au.SaveGroup(0, "家人")
	au.SaveUser(admin, bob.ID, auth.UserInput{Name: "bob", Role: auth.RoleUser, Root: "/", Groups: []int64{g.ID}})
	e.Reload()

	must := func(r Rule) {
		if _, err := e.SaveRule(r); err != nil {
			t.Fatal(err)
		}
	}
	must(Rule{SubjectKind: SubjectEveryone, Path: "/公共", Actions: []Action{List, Read}, Effect: "allow"})
	must(Rule{SubjectKind: SubjectUser, SubjectID: alice.ID, Path: "/公共/上传", Actions: []Action{Write}, Effect: "allow"})
	must(Rule{SubjectKind: SubjectEveryone, Path: "/公共/私密", Actions: []Action{List, Read}, Effect: "deny"})
	must(Rule{SubjectKind: SubjectGroup, SubjectID: g.ID, Path: "/家庭/照片", Actions: []Action{List, Read, Write}, Effect: "allow"})
	must(Rule{SubjectKind: SubjectGuest, Path: "/公开", Actions: []Action{List, Read}, Effect: "allow"})
	// 同样长的规则，拒绝优先。
	must(Rule{SubjectKind: SubjectUser, SubjectID: bob.ID, Path: "/公共/文档", Actions: []Action{Read}, Effect: "allow"})
	must(Rule{SubjectKind: SubjectGroup, SubjectID: g.ID, Path: "/公共/文档", Actions: []Action{Read}, Effect: "deny"})

	cases := []struct {
		u    *auth.User
		p    string
		a    Action
		want bool
	}{
		{alice, "/公共/a.txt", Read, true},
		{alice, "/公共/a.txt", Write, false},
		{alice, "/公共/上传/x", Write, true},
		{bob, "/公共/上传/x", Write, false},
		{alice, "/公共/私密/x", Read, false},
		{bob, "/家庭/照片/1.jpg", Write, true},
		{alice, "/家庭/照片/1.jpg", Read, false},
		{bob, "/公共/文档/a", Read, false},
		{alice, "/公共/文档/a", Read, true},
		{auth.Guest("/"), "/公开/x", Read, true},
		{auth.Guest("/"), "/公共/x", Read, false},
		{alice, "/其他", List, false},
		{admin, "/任何地方", Delete, true},
		{&auth.User{ID: 5, Role: auth.RoleAdmin, Root: "/a"}, "/b", Read, false},
		{nil, "/", List, false},
	}
	for _, c := range cases {
		got := e.Decide(c.u, c.p, c.a) == nil
		if got != c.want {
			name := "nil"
			if c.u != nil {
				name = c.u.Name
			}
			t.Errorf("%s %s %s = %v，期望 %v", name, c.a, c.p, got, c.want)
		}
	}
	// 走向被授权的深层目录时，上级目录要能看见。
	if !e.CanSee(bob, "/") || !e.CanSee(bob, "/家庭") || e.CanSee(alice, "/家庭") {
		t.Fatal("CanSee 对上级目录的判断不对")
	}
}

func TestSaveRuleValidation(t *testing.T) {
	e, _ := newEngine(t)
	bad := []Rule{
		{SubjectKind: "x", Path: "/", Actions: []Action{List}, Effect: "allow"},
		{SubjectKind: SubjectUser, Path: "/", Actions: []Action{List}, Effect: "allow"},
		{SubjectKind: SubjectEveryone, Path: "/", Actions: []Action{"fly"}, Effect: "allow"},
		{SubjectKind: SubjectEveryone, Path: "/", Effect: "allow"},
		{SubjectKind: SubjectEveryone, Path: "/a/../b", Actions: []Action{List}, Effect: "allow"},
		{SubjectKind: SubjectEveryone, Path: "/", Actions: []Action{List}, Effect: "maybe"},
	}
	for _, r := range bad {
		if _, err := e.SaveRule(r); err == nil {
			t.Errorf("规则应该被拒绝：%+v", r)
		}
	}
}

func TestMountGroups(t *testing.T) {
	e, au := newEngine(t)
	alice, _ := au.CreateUser("alice", "password1", auth.RoleUser, "/")
	bob, _ := au.CreateUser("bob", "password1", auth.RoleUser, "/")
	admin := &auth.User{ID: 99, Role: auth.RoleAdmin, Root: "/"}
	g, _ := au.SaveGroup(0, "家人")
	au.SaveUser(admin, bob.ID, auth.UserInput{Name: "bob", Role: auth.RoleUser, Root: "/", Groups: []int64{g.ID}})
	now := int64(1)
	for _, mp := range []string{"/家庭", "/公共", "/家庭/外挂"} {
		if _, err := e.db.Exec(`INSERT INTO storages(mount_path, driver, config, remark, sort_order, cache_ttl, disabled, created_at, updated_at) VALUES (?, 'local', '{}', '', 0, 0, 0, ?, ?)`, mp, now, now); err != nil {
			t.Fatal(err)
		}
	}
	// 只有“家人”组能用 /家庭；嵌在里面的 /家庭/外挂 是另一个存储，没有限定。
	if _, err := e.db.Exec(`INSERT INTO storage_groups(storage_id, group_id) SELECT id, ? FROM storages WHERE mount_path = '/家庭'`, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SaveRule(Rule{SubjectKind: SubjectEveryone, Path: "/", Actions: []Action{List, Read}, Effect: "allow"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SaveRule(Rule{SubjectKind: SubjectGuest, Path: "/", Actions: []Action{List, Read}, Effect: "allow"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		u    *auth.User
		p    string
		want bool
	}{
		{bob, "/家庭/a.jpg", true},
		{alice, "/家庭/a.jpg", false},
		{alice, "/家庭", false},
		{auth.Guest("/"), "/家庭/a.jpg", false},
		{alice, "/家庭/外挂/x", true},
		{alice, "/公共/x", true},
		{alice, "/", true},
		{admin, "/家庭/a.jpg", true},
	}
	for _, c := range cases {
		if got := e.Decide(c.u, c.p, Read) == nil; got != c.want {
			t.Errorf("%s 读 %s = %v，期望 %v", c.u.Name, c.p, got, c.want)
		}
	}
	if e.CanSee(alice, "/家庭") || !e.CanSee(bob, "/家庭") {
		t.Fatal("被限定的存储不该出现在别人的列表里")
	}
	// 组还被存储限定使用时不能删，免得限定跟着消失、存储对所有人放开。
	if err := au.DeleteGroup(g.ID); err == nil {
		t.Fatal("被存储限定使用的组不该能删除")
	}
}

func TestTokenLimit(t *testing.T) {
	e, au := newEngine(t)
	alice, _ := au.CreateUser("alice", "password1", auth.RoleUser, "/")
	if _, err := e.SaveRule(Rule{SubjectKind: SubjectEveryone, Path: "/公共", Actions: []Action{List, Read, Write, Delete}, Effect: "allow"}); err != nil {
		t.Fatal(err)
	}
	admin := &auth.User{ID: 99, Role: auth.RoleAdmin, Root: "/"}

	cred := &auth.AppCredential{User: alice, Paths: []string{"/公共/文档"}}
	lu := cred.Limited()
	if alice.Limit != nil {
		t.Fatal("Limited 不能改动原来的用户")
	}
	if e.Decide(lu, "/公共/文档/a.txt", Write) != nil || e.Decide(lu, "/公共/文档", Delete) != nil {
		t.Fatal("限定目录里应该照常按规则放行")
	}
	if e.Decide(lu, "/公共/照片/a.jpg", Read) == nil || e.Decide(lu, "/公共/文档2", List) == nil {
		t.Fatal("限定目录外面不能访问（包括名字有相同前缀的兄弟目录）")
	}
	if !e.CanSee(lu, "/") || !e.CanSee(lu, "/公共") || !e.CanSee(lu, "/公共/文档") {
		t.Fatal("通往限定目录的上级目录应该看得见")
	}
	if e.CanSee(lu, "/公共/照片") || e.CanSee(lu, "/私人") {
		t.Fatal("范围外的兄弟目录不该看得见")
	}

	ro := (&auth.AppCredential{User: alice, Paths: []string{"/"}, ReadOnly: true}).Limited()
	if e.Decide(ro, "/公共/a.txt", Read) != nil || e.Decide(ro, "/公共", List) != nil {
		t.Fatal("只读令牌应该能浏览和读取")
	}
	for _, a := range []Action{Write, Rename, Move, Copy, Delete, Share, Offline, Archive} {
		if e.Decide(ro, "/公共/a.txt", a) == nil {
			t.Fatalf("只读令牌不该能 %s", a)
		}
	}

	// 多个目录：在任意一个里面就按规则放行；上级目录只露出通往它们的路；整个改动上级目录要逐项判定。
	two := (&auth.AppCredential{User: admin, Paths: []string{"/公共/文档", "/私人/照片"}}).Limited()
	if e.Decide(two, "/公共/文档/a.txt", Delete) != nil || e.Decide(two, "/私人/照片/b.jpg", Write) != nil {
		t.Fatal("两个限定目录里都应该能操作")
	}
	if e.Decide(two, "/私人/日记.txt", Read) == nil || e.Decide(two, "/公共", Delete) == nil || e.Decide(two, "/私人/照片2", List) == nil {
		t.Fatal("限定目录外面、它们的上级目录本身、名字有相同前缀的兄弟目录都不能访问")
	}
	if !e.CanSee(two, "/") || !e.CanSee(two, "/公共") || !e.CanSee(two, "/私人") || e.CanSee(two, "/公共/照片") {
		t.Fatal("通往每个限定目录的上级都应该看得见，旁边的目录看不见")
	}
	if e.Uniform(two, "/私人") || !e.Uniform(two, "/私人/照片") {
		t.Fatal("上级目录下面有限定目录时不能整个处理；限定目录本身可以")
	}
	if (&auth.AppCredential{User: admin}).Limited().Allows("/公共") {
		t.Fatal("一个目录都没有的令牌什么都不能访问")
	}

	la := (&auth.AppCredential{User: admin, Paths: []string{"/公共"}, ReadOnly: true}).Limited()
	if e.Decide(la, "/私人/a.txt", Read) == nil || e.Decide(la, "/公共/a.txt", Delete) == nil {
		t.Fatal("管理员的令牌也受目录和只读限制")
	}
	if e.Decide(la, "/私人/a.txt", Read) == nil || e.Decide(admin, "/私人/a.txt", Delete) != nil {
		t.Fatal("不带令牌的管理员不受影响")
	}
}

// 有的存储不分大小写：拒绝规则连只差大小写、结尾多了点和空格的写法也管；允许规则、列表、令牌限定的目录只认原样的写法。
func TestDenyFoldsCase(t *testing.T) {
	e, au := newEngine(t)
	bob, _ := au.CreateUser("bob", "password1", auth.RoleUser, "/")
	rule := func(p, effect string, acts ...Action) int64 {
		t.Helper()
		r, err := e.SaveRule(Rule{SubjectKind: SubjectUser, SubjectID: bob.ID, Path: p, Actions: acts, Effect: effect})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	check := func(p string, act Action, want bool) {
		t.Helper()
		if got := e.Decide(bob, p, act) == nil; got != want {
			t.Errorf("%s %s = %v，应为 %v", act, p, got, want)
		}
	}
	rule("/Nas", "allow", List, Read, Move)
	rule("/Nas/Café", "deny", Read)
	rule("/Nas/Café/Menu", "allow", Read)
	for _, p := range []string{"/Nas/Café", "/Nas/café/a", "/Nas/CAFÉ/a", "/Nas/Cafe\u0301/a", "/Nas/Café./a", "/Nas/Café /a"} {
		check(p, Read, false)
		check(p, List, true)
	}
	check("/Nas/Café/Menu/a", Read, true) // 更具体的允许照旧管用，但要写得一样
	check("/Nas/café/menu/a", Read, false)
	check("/Nas/Café2/a", Read, true)
	check("/Nas/Caf/a", Read, true)
	check("/nas/a", List, false) // 允许规则不分大小写的话就放多了
	rule("/Nas/new", "allow", Read)
	check("/Nas/New/a", Read, true) // 继承 /Nas 的
	// 同一层上原样的允许和换个写法的拒绝：拒绝优先。
	rule("/Nas/Both", "allow", Read)
	rule("/Nas/both", "deny", Read)
	check("/Nas/Both/a", Read, false)

	if e.Uniform(bob, "/Nas") || e.Uniform(bob, "/NAS") || !e.Uniform(bob, "/Nas/café") || !e.Uniform(bob, "/Nas/New") {
		t.Error("下面有没有更严的限制，也要不分大小写地看")
	}
}

// 按另一种大小写写法改名、移动：拒绝规则复制一份过去、原来的留着；允许规则不动。没动成就撤回。
func TestCarryFoldsCase(t *testing.T) {
	e, _ := newEngine(t)
	for _, r := range []Rule{{Path: "/a/Big", Effect: "deny"}, {Path: "/a/Big/Sub", Effect: "deny"}, {Path: "/a/Big", Effect: "allow"}, {Path: "/a/big/own", Effect: "deny"}} {
		r.SubjectKind, r.Actions = SubjectEveryone, []Action{Read}
		if _, err := e.SaveRule(r); err != nil {
			t.Fatal(err)
		}
	}
	paths := func() string {
		var out []string
		for _, r := range e.Rules() {
			out = append(out, r.Effect+" "+r.Path)
		}
		slices.Sort(out)
		return strings.Join(out, "，")
	}
	before := paths()
	const stay = "allow /a/Big，deny /a/Big，deny /a/Big/Sub，"
	for _, c := range []struct {
		res  follow.Result
		want string
	}{
		{follow.Undone, before},
		{follow.Done, stay + "deny /a/x，deny /a/x/Sub，deny /a/x/own"},
	} {
		settle, err := e.Carry(follow.Move{From: "/a/big", To: "/a/x"})
		if err != nil || settle == nil {
			t.Fatal(err)
		}
		if got := paths(); got != stay+"deny /a/big/own，deny /a/x，deny /a/x/Sub，deny /a/x/own" {
			t.Errorf("动文件之前两边都要有：%s", got)
		}
		if err := settle(c.res); err != nil {
			t.Fatal(err)
		}
		if got := paths(); got != c.want {
			t.Errorf("结果 %v：%s\n应为 %s", c.res, got, c.want)
		}
	}
	// 改回去：目录自己带着的跟着走，不能因为旁边有只差大小写的一样的规则就省掉。
	settle, err := e.Carry(follow.Move{From: "/a/x", To: "/a/big"})
	if err != nil || settle == nil {
		t.Fatal(err)
	}
	if err := settle(follow.Done); err != nil {
		t.Fatal(err)
	}
	if got := paths(); got != stay+"deny /a/big，deny /a/big/Sub，deny /a/big/own" {
		t.Errorf("改回去之后目录自己要有一份：%s", got)
	}
	// 之后再来回改，不再增加。
	for range 3 {
		for _, mv := range []follow.Move{{From: "/a/big", To: "/a/x"}, {From: "/a/x", To: "/a/big"}} {
			if settle, err = e.Carry(mv); err != nil || settle == nil || settle(follow.Done) != nil {
				t.Fatal(err)
			}
		}
	}
	if got := paths(); got != stay+"deny /a/big，deny /a/big/Sub，deny /a/big/own" {
		t.Errorf("来回改名越改越多：%s", got)
	}
	if _, err := e.SaveRule(Rule{SubjectKind: SubjectEveryone, Path: "/a/y", Effect: "deny", Actions: []Action{Read, List}}); err != nil {
		t.Fatal(err)
	}
	if settle, err = e.Carry(follow.Move{From: "/a/y", To: "/a/big"}); err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatal(err)
	}
	if got := paths(); got != stay+"deny /a/big，deny /a/big，deny /a/big/Sub，deny /a/big/own" {
		t.Errorf("限制的内容不一样，两条都要在：%s", got)
	}
	// 只是换个大小写写法：不用再复制一份。
	if settle, err := e.Carry(follow.Move{From: "/a/BIG", To: "/a/bIG"}); err != nil || settle != nil {
		t.Errorf("本来就管着新的写法，不该再动：%v", err)
	}
	// 几条只差大小写的规则带到同一处，只要一条。
	if _, err := e.SaveRule(Rule{SubjectKind: SubjectEveryone, Path: "/a/BIG", Effect: "deny", Actions: []Action{Read}}); err != nil {
		t.Fatal(err)
	}
	if settle, err = e.Carry(follow.Move{From: "/a/biG", To: "/a/z"}); err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatal(err)
	}
	if got := strings.Count(paths()+"，", "deny /a/z，"); got != 2 { // 内容有两种
		t.Errorf("应该只带两条：%s", paths())
	}
}

// 规则太多时不再复制；没有要复制的照常能改名。
func TestCarryTooMany(t *testing.T) {
	e, _ := newEngine(t)
	if err := e.write(func(tx *sql.Tx) error {
		for i := range maxCopied - 1 {
			if _, err := tx.Exec(`INSERT INTO rules(subject_kind, subject_id, path, actions, effect, created_at) VALUES ('everyone', 0, ?, 'read', 'deny', 0)`, fmt.Sprintf("/a/Big%d", i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []error{nil, ErrTooMany} { // 第一次正好到上限
		settle, err := e.Carry(follow.Move{From: "/a/big1", To: fmt.Sprintf("/a/x%d", i)})
		if !errors.Is(err, want) || want == nil && (settle == nil || settle(follow.Done) != nil) {
			t.Fatalf("第 %d 次：%v", i+1, err)
		}
	}
	if settle, err := e.Carry(follow.Move{From: "/a/Big2", To: "/a/y"}); err != nil || settle == nil || settle(follow.Done) != nil {
		t.Fatalf("自己的规则跟着走，不受上限影响：%v", err)
	}
	if n := len(e.Rules()); n != maxCopied {
		t.Errorf("应该有 %d 条：%d", maxCopied, n)
	}
}

// 只改大小写、换到自己下面：新位置上那条自己也在动，不能算“已经有了”而把它去掉。
func TestCarryOntoMoving(t *testing.T) {
	for _, c := range []struct{ name, from, to, want string }{
		{"只改大小写", "/a/Big", "/a/big", "/a/big，/a/big/Big"},
		{"换到自己下面", "/a/Big", "/a/Big/Big", "/a/Big/Big，/a/Big/Big/Big"},
	} {
		e, _ := newEngine(t)
		for _, p := range []string{"/a/Big", "/a/Big/Big"} {
			if _, err := e.SaveRule(Rule{SubjectKind: SubjectEveryone, Path: p, Effect: "deny", Actions: []Action{Read}}); err != nil {
				t.Fatal(err)
			}
		}
		settle, err := e.Carry(follow.Move{From: c.from, To: c.to})
		if err != nil || settle == nil {
			t.Fatal(err)
		}
		if err := settle(follow.Done); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range e.Rules() {
			got = append(got, r.Path)
		}
		slices.Sort(got)
		if strings.Join(got, "，") != c.want {
			t.Errorf("%s：%v，应为 %s", c.name, got, c.want)
		}
	}
}
