package fold

import (
	"strings"
	"testing"
)

func TestPath(t *testing.T) {
	for _, same := range [][]string{
		{"/云/private/a.txt", "/云/Private/A.TXT", "/云/PRIVATE./a.txt", "/云/Private /a.txt. ."},
		{"/caf\u00e9", "/cafe\u0301", "/CAF\u00c9", "/CAFE\u0301"},
		{"/\u01f0", "/J\u030c"},                          // 带符号之后没有对应的大写
		{"/ΟΔΟΣ", "/οδος", "/οδοσ"},                      // 词尾的 ς
		{"/한글", "/\u1112\u1161\u11ab\u1100\u1173\u11af"}, // macOS 会把韩文拆开存
		{"/", "/"},
		{"/.../x", "/.../X"}, // 全是点的名字留着，不然段数就变了
	} {
		for _, p := range same[1:] {
			if Path(p) != Path(same[0]) {
				t.Errorf("%q 和 %q 应该算成一样：%q %q", p, same[0], Path(p), Path(same[0]))
			}
		}
		for _, p := range same {
			if strings.Count(Path(p), "/") != strings.Count(p, "/") || Path(Path(p)) != Path(p) {
				t.Errorf("%q 换成 %q：段数应该不变，再换一次也不变", p, Path(p))
			}
		}
	}
	for _, p := range []string{"/云/privat", "/云/private2", "/云/.private", "/云/ private", "/雲/private", "/云/pri.vate"} {
		if Path(p) == Path("/云/private") {
			t.Errorf("%q 不该算成 /云/private", p)
		}
	}
}

func BenchmarkPath(b *testing.B) {
	for _, p := range []string{"/movies/2024/season 01/episode 01.mkv", "/电影/2024/第一季/第01集.mkv", "/Movies/2024/Season 01/Episode 01.mkv"} {
		b.Run(p, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Path(p)
			}
		})
	}
}
