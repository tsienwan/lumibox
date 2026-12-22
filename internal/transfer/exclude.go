package transfer

import (
	"fmt"
	"path"
	"strings"
)

// Excludes 是同步的排除规则，像 .gitignore 的简单写法，一条一行：
//
//	*.tmp        任何一层叫这个名字的文件和目录
//	缓存/         只算目录
//	/照片/草稿    带斜杠的从同步的目录算起
//	**/x/*.log   ** 是任意多层
//
// 不分大小写（有的存储本来就不分）；# 开头的是注释。
type Excludes []exclude

type exclude struct {
	segs    []string
	dirOnly bool
	name    bool // 只看名字，不管在哪一层
}

const (
	maxExcludes    = 200
	maxExcludeSize = 500
)

// ParseExcludes 解析排除规则。
func ParseExcludes(lines []string) (Excludes, error) {
	if len(lines) > maxExcludes {
		return nil, fmt.Errorf("排除规则最多 %d 条", maxExcludes)
	}
	var out Excludes
	for _, raw := range lines {
		l := foldName(strings.TrimSpace(raw))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		bad := func(why string) error {
			return fmt.Errorf("排除规则“%s”不对：%s", strings.TrimSpace(raw), why)
		}
		if len(l) > maxExcludeSize {
			return nil, fmt.Errorf("有一条排除规则太长，最多 %d 个字节", maxExcludeSize)
		}
		if strings.HasPrefix(l, "!") {
			return nil, bad("不支持用 ! 再加回来")
		}
		var e exclude
		l, e.dirOnly = strings.CutSuffix(l, "/")
		e.name = !strings.Contains(l, "/")
		e.segs = strings.Split(strings.TrimPrefix(l, "/"), "/")
		for _, s := range e.segs {
			if s == "" || s == "." || s == ".." {
				return nil, bad("路径里有空的一段、. 或 ..")
			}
			if _, err := path.Match(s, ""); err != nil {
				return nil, bad("方括号没有配对")
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// Match 报告 rel（从同步的目录算起，不带开头的斜杠）要不要跳过。目录跳过之后不再看它里面。
func (x Excludes) Match(rel string, isDir bool) bool {
	if len(x) == 0 {
		return false
	}
	rel = foldName(rel)
	segs := strings.Split(rel, "/")
	for _, e := range x {
		switch {
		case e.dirOnly && !isDir:
		case e.name && e.segs[0] != "**":
			if ok, _ := path.Match(e.segs[0], segs[len(segs)-1]); ok {
				return true
			}
		case matchSegs(e.segs, segs):
			return true
		}
	}
	return false
}

func matchSegs(pat, segs []string) bool {
	for i, p := range pat {
		if p == "**" {
			if i == len(pat)-1 {
				return len(segs) > i // “a/**”是 a 里面的，不包括 a 自己
			}
			for j := i; j <= len(segs); j++ {
				if matchSegs(pat[i+1:], segs[j:]) {
					return true
				}
			}
			return false
		}
		if i >= len(segs) {
			return false
		}
		if ok, _ := path.Match(p, segs[i]); !ok {
			return false
		}
	}
	return len(pat) == len(segs)
}
