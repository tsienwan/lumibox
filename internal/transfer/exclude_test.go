package transfer

import (
	"strings"
	"testing"
)

func TestExcludes(t *testing.T) {
	for _, c := range []struct {
		rule string
		yes  string // 用空格隔开，目录以斜杠结尾
		no   string
	}{
		{"*.tmp", "a.tmp 深/b.TMP 目录.tmp/", "a.tmpx tmp"},
		{"缓存/", "缓存/ 深/缓存/", "缓存 缓存2/"},
		{"/照片/草稿", "照片/草稿/ 照片/草稿", "别处/照片/草稿 照片/草稿2"},
		{"照片/*.raw", "照片/1.raw", "照片/深/1.raw 1.raw"},
		{"/顶.txt", "顶.txt", "深/顶.txt"},
		{"**/x/*.log", "x/1.log a/b/x/1.log", "x/y/1.log 1.log"},
		{"a/**/z", "a/z a/b/c/z", "z b/a/z"},
		{"a/**", "a/b a/b/c", "a/ b"},
		{"[ab]?.txt", "a1.txt 深/b2.txt", "c1.txt a.txt"},
		{"Thumbs.db", "thumbs.db", ""},
		{"# 注释", "", "# a"},
		{"  ", "", "a"},
	} {
		x, err := ParseExcludes([]string{c.rule})
		if err != nil {
			t.Fatal(err)
		}
		for want, list := range map[bool]string{true: c.yes, false: c.no} {
			for _, p := range strings.Fields(list) {
				rel, dir := strings.CutSuffix(p, "/")
				if got := x.Match(rel, dir); got != want {
					t.Errorf("规则 %q 对 %q：得到 %v", c.rule, p, got)
				}
			}
		}
	}
	for _, bad := range []string{"!留着", "a//b", "../x", "a/./b", "[a", "/", strings.Repeat("长", 300)} {
		if _, err := ParseExcludes([]string{bad}); err == nil {
			t.Errorf("%.20q 应该报错", bad)
		}
	}
	if _, err := ParseExcludes(make([]string, 201)); err == nil {
		t.Error("太多条应该报错")
	}
}
