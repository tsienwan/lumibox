// Package fold 把路径换成只用来比较的写法。
//
// SMB、OneDrive、Dropbox，以及 Windows 和 macOS 上的本地目录不分大小写：Private 和 private 是同一个目录。
// 限制（拒绝规则、目录密码）要是按原样比较，换个写法就绕过去了，所以这一类先换成同一个写法再比；
// 放行的（允许规则、令牌限定的目录、用户的根目录）仍然按原样比较，这样比较的结果只会更严。
// 代价是在分大小写的存储上，同一个目录里只差大小写的两项会一起受限。
package fold

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Path 把大小写、Unicode 组合方式（macOS 会改写）、每段结尾的点和空格（Windows 会去掉）不同的路径换成同一个写法。
// 段数和原来一样，可以一层一层对着往上走。结果只用来比较，不能拿去访问文件。
func Path(p string) string {
	if strings.IndexFunc(p, func(r rune) bool { return r > unicode.MaxASCII }) < 0 {
		p = strings.ToLower(p)
	} else {
		// 先拆开组合再换大小写：有的字母带上符号之后没有对应的大写。先大写再小写，σ 和 ς 这类才会一样。
		p = strings.Map(func(r rune) rune { return unicode.ToLower(unicode.ToUpper(r)) }, norm.NFD.String(p))
	}
	if !strings.Contains(p, "./") && !strings.Contains(p, " /") && !strings.HasSuffix(p, ".") && !strings.HasSuffix(p, " ") {
		return p
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if t := strings.TrimRight(s, ". "); t != "" {
			segs[i] = t
		}
	}
	return strings.Join(segs, "/")
}
