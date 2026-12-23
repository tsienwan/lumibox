package transfer

import (
	"strings"
	"testing"
)

// 定时同步表单上“常用的”几项（Schedules.tsx 的 skipPresets）要真的跳得过。
func TestExcludePresets(t *testing.T) {
	x, err := ParseExcludes([]string{".*", "*.tmp", "*.temp", "*.part", "*.crdownload", "~$*",
		"Thumbs.db", "desktop.ini", ".DS_Store", "__MACOSX/", "@eaDir/", "[#]recycle/", "$RECYCLE.BIN/", "System Volume Information/"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".git/", "深/.env", "片.mkv.part", "深/包.zip.crdownload", "~$报告.docx", "深/Thumbs.db", "Desktop.ini",
		"__MACOSX/", "照片/@eaDir/", "#recycle/", "深/#recycle/", "$RECYCLE.BIN/", "System Volume Information/"} {
		if rel, dir := strings.CutSuffix(p, "/"); !x.Match(rel, dir) {
			t.Errorf("%q 应该跳过", p)
		}
	}
	for _, p := range []string{"报告.docx", "a.b/", "part/", "tmp", "recycle/", "photo.jpg"} {
		if rel, dir := strings.CutSuffix(p, "/"); x.Match(rel, dir) {
			t.Errorf("%q 不该跳过", p)
		}
	}
}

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
