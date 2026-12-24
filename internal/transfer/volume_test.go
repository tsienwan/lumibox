package transfer

import (
	"os"
	"path"
	"strings"
	"testing"
)

// num 把 span 写成测试表里的样子：3、7.5、1-3。
func (s span) String() string {
	if !s.ok {
		return ""
	}
	return strings.TrimLeft(strings.TrimPrefix(trimZeros(bookName("", s, span{})), " Vol."), " ")
}

func trimZeros(s string) string {
	parts := strings.Split(strings.TrimPrefix(s, " Vol."), "-")
	for i, p := range parts {
		if p = strings.TrimLeft(p, "0"); p == "" || p[0] == '.' {
			p = "0" + p
		}
		parts[i] = p
	}
	return strings.Join(parts, "-")
}

// 逐条核对 testdata/volumes.txt。那张表和 Aleph 仓库里的一样，两边认的写法才一样。
func TestParseVolume(t *testing.T) {
	raw, err := os.ReadFile("testdata/volumes.txt")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		in, want, ok := strings.Cut(line, "→")
		f := strings.Split(in, "|")
		vol, ch, ok2 := strings.Cut(want, "|")
		if !ok || !ok2 || len(f) != 3 {
			t.Fatalf("第 %d 行写法不对：%s", i+1, line)
		}
		for k := range f {
			f[k] = strings.TrimSpace(f[k])
		}
		name, folder := strings.CutSuffix(f[0], "/")
		if !folder {
			name = strings.TrimSuffix(name, path.Ext(name))
		}
		bare, ok := map[string]byte{"": 0, "卷": 'v', "话": 'c'}[f[2]]
		if !ok {
			t.Fatalf("第 %d 行写法不对：%s", i+1, line)
		}
		m := parseVolume(name, f[1], bare)
		if m.vol.String() != strings.TrimSpace(vol) || m.ch.String() != strings.TrimSpace(ch) {
			t.Errorf("第 %d 行 %s：读出来是第 %q 卷第 %q 话", i+1, line, m.vol, m.ch)
		}
		n++
	}
	if n < 110 {
		t.Errorf("测试表只读到 %d 条", n)
	}
}

func TestBookName(t *testing.T) {
	for want, s := range map[string][2]span{
		"星港漫游":                 {},
		"星港漫游 Vol.01":          {whole(1, 1)},
		"星港漫游 Vol.120":         {whole(120, 120)},
		"星港漫游 Vol.01-03":       {whole(1, 3)},
		"星港漫游 Ch.001":          {{}, whole(1, 1)},
		"星港漫游 Ch.001-1200":     {{}, whole(1, 1200)},
		"星港漫游 Vol.02 Ch.007.5": {whole(2, 2), {75, 75, true}},
		"星港漫游 Vol.00 Ch.000":   {whole(0, 0), whole(0, 0)},
		"星港漫游 Vol.02.5 Ch.010": {{25, 25, true}, whole(10, 10)},
	} {
		if got := bookName("星港漫游", s[0], s[1]); got != want {
			t.Errorf("%s，应该是 %s", got, want)
		}
	}
}
