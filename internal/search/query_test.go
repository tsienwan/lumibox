package search

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// 页面上的图标和搜索的类型筛选要用同一张表，不然图标是“视频”的文件按视频筛却筛不出来。
func TestExtsMatchIcons(t *testing.T) {
	b, err := os.ReadFile("../../web/src/fileicon.tsx")
	if err != nil {
		t.Skip("没有前端源码")
	}
	seen := 0
	for _, m := range regexp.MustCompile(`(?m)^  (\w+): \[("[^\]]+)\],$`).FindAllStringSubmatch(string(b), -1) {
		want, ok := Exts[m[1]]
		if !ok { // 代码只用来选图标，筛选时算“其他”
			if m[1] != "code" {
				t.Errorf("搜索里没有 %s 这一类", m[1])
			}
			continue
		}
		seen++
		got := strings.Split(strings.ReplaceAll(m[2], `"`, ""), ", ")
		if !slices.Equal(got, want) {
			t.Errorf("%s 两边不一样：\n页面 %v\n搜索 %v", m[1], got, want)
		}
	}
	if seen != len(Exts) {
		t.Errorf("只在 fileicon.tsx 里找到 %d 类，应该有 %d 类", seen, len(Exts))
	}
}
