package meta

import (
	"encoding/json"
	"testing"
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
