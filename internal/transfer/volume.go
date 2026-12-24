package transfer

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 从漫画、小说的文件名（或装着图片的文件夹名）里读出是第几卷第几话。只用在文件名上，资源名由提交的人先拆好。
//
// Aleph 仓库里也有一份同样的规则，两边用内容相同的 testdata/volumes.txt。改规则先改表，两边一起改。

// span 是一个卷号、话号，或者连着的一段。都乘了十：第 7.5 话是 75。零值表示没写。
type span struct {
	from, to int
	ok       bool
}

func whole(from, to int) span { return span{from * 10, to * 10, true} }

// bookMark 是读出来的卷和话。before 是写着卷话的地方前面的字，书名换成了 titleMark：同一包里的外传、另一部作品靠它分开。
type bookMark struct {
	vol, ch span
	before  string
}

func (m bookMark) found() bool { return m.vol.ok || m.ch.ok }

// bookName 是卷和话的标准写法，只写在这一处：“星港漫游 Vol.01”“星港漫游 Ch.007.5”“星港漫游 Vol.02 Ch.007”“星港漫游 Vol.01-03”。
// 卷至少两位，话至少三位。换写法只改这里，Aleph 的 names 里也有一处，要一起改。
func bookName(title string, vol, ch span) string {
	part := func(prefix string, width int, s span) string {
		if !s.ok {
			return ""
		}
		num := func(n int) string {
			out := fmt.Sprintf("%0*d", width, n/10)
			if n%10 != 0 {
				out += "." + strconv.Itoa(n%10)
			}
			return out
		}
		out := " " + prefix + num(s.from)
		if s.to > s.from {
			out += "-" + num(s.to)
		}
		return out
	}
	return title + part("Vol.", 2, vol) + part("Ch.", 3, ch)
}

const (
	titleMark = "\x01" // 书名在这里
	bookNum   = `(\d{1,4}(?:\.\d)?|[零〇一二两兩三四五六七八九十百千]{1,8})`
	bookJoin  = `\s*[-~至到]\s*`
	unitChars = `([卷巻册冊集话話回章])`
)

var (
	reBookRange  = regexp.MustCompile(`第?\s*` + bookNum + bookJoin + `第?\s*` + bookNum + `\s*` + unitChars)                                  // 第01-12卷、1-5卷
	reBookPair   = regexp.MustCompile(`第\s*` + bookNum + `\s*` + unitChars + `(?:` + bookJoin + `第\s*` + bookNum + `\s*` + unitChars + `)?`) // 第1卷、第1卷-第12卷
	reBookAll    = regexp.MustCompile(`[全共]\s*` + bookNum + `\s*` + unitChars)                                                               // 全12卷
	reBookAllEnd = regexp.MustCompile(bookNum + `\s*` + unitChars + `\s*全`)                                                                  // 12卷全
	reBookPlain  = regexp.MustCompile(`(\d{1,4}(?:\.\d)?)\s*` + unitChars)                                                                   // 12话
	reBookAfter  = regexp.MustCompile(`卷\s?` + bookNum)                                                                                      // 卷三
	reBookVol    = regexp.MustCompile(`(?i)(?:volumes?|vols?|book)[.\s_]*(\d{1,4}(?:\.\d)?)(?:[-~](?:v(?:ol(?:ume)?)?[.\s_]*)?(\d{1,4}(?:\.\d)?))?`)
	reBookV      = regexp.MustCompile(`(?i)v(\d{1,3})(?:[-~]v?(\d{1,3}))?`)
	reBookCh     = regexp.MustCompile(`(?i)(?:chapters?|chap|chs?|episode|ep|c|#)[.\s_]*(\d{1,4}(?:\.\d)?)(?:[-~](?:c(?:h(?:apter)?)?[.\s_]*)?(\d{1,4}(?:\.\d)?))?`)
	reBookIssue  = regexp.MustCompile(`(\d{3})(?:-(\d{3}))?\s*\((?:19|20)\d\d`) // 英文漫画：Star Harbor 012 (2021)
	reBookBare   = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)(?:-(\d+))?(?:v\d)?`)
	reParens     = regexp.MustCompile(`\([^()]*\)`)

	// 编号和正篇对不上的。外传是另一部作品。
	reBookExtraCn = regexp.MustCompile(`番外|特典|附录|附錄|小册子|小冊子|外传|外傳`)
	reBookExtra   = regexp.MustCompile(`(?i)^(?:extras?|omake|sps?|specials?|bonus|appendix)\d*$`)
	// “卷”“话”后面连着这些字时是别的词：第九卷宗、第三集团。
	bookWords = regexp.MustCompile(`^(?:卷[宗轴軸]|[话話][剧劇题題筒]|回合|集[团團合锦錦]|册子|冊子|章[鱼魚节節])`)
)

// found 是名字里的一处卷或话。
type bookHit struct {
	ch       bool
	n        span
	at, end  int
	total    bool // “全12卷”：另外写明了是哪一卷时不算
	revision bool // 第12话 v2 的 v2
}

// parseVolume 从名字里读出卷和话。title 是书名，里面的数字和字不算。bare 是 'v' 或 'c' 时，光秃秃的数字当作卷或话；是 0 时不认。
// 说不准的一律当作没有：认错了会顶着别的一卷的名字，认不出只是保持原名。
func parseVolume(name, title string, bare byte) bookMark {
	s := bookText(name, title)
	var none, m bookMark
	hits := bookHits(s)
	for _, h := range hits {
		slot := &m.vol
		if h.ch {
			slot = &m.ch
		}
		if h.revision || h.total && otherwise(hits, h) {
			continue
		}
		if slot.ok && *slot != h.n {
			return none // 写了两处、说的不一样
		}
		if !m.found() || h.at < len(m.before) {
			m.before = s[:h.at]
		}
		*slot = h.n
	}
	if !m.found() && bare != 0 {
		n, before := bareNumber(s)
		if bare == 'c' {
			m = bookMark{ch: n, before: before}
		} else {
			m = bookMark{vol: n, before: before}
		}
	}
	if extraBook(s) && m.ch.from%10 == 0 { // 话数带小数的在正篇中间，照认
		return none
	}
	return m
}

// otherwise 报告除了 h 这个总数以外，有没有写明是哪一卷（哪一话）。
func otherwise(hits []bookHit, h bookHit) bool {
	for _, x := range hits {
		if x.ch == h.ch && !x.total && !x.revision {
			return true
		}
	}
	return false
}

// bookText 把名字理成好认的样子：全角换半角，书名换成 titleMark。
func bookText(name, title string) string {
	half := func(s string) string {
		return strings.NewReplacer("〜", "~", "–", "-", "—", "-").Replace(halfWidth(s))
	}
	return swapTitle(half(name), half(title), titleMark)
}

// extraBook 报告名字里有没有番外、特典这类字样。s 是 bookText 的结果。
func extraBook(s string) bool {
	if reBookExtraCn.MatchString(s) {
		return true
	}
	for _, run := range reRun.FindAllString(s, -1) {
		if reBookExtra.MatchString(run) {
			return true
		}
	}
	return false
}

func bookHits(s string) []bookHit {
	var out []bookHit
	add := func(h bookHit) {
		for _, o := range out {
			if h.at < o.end && o.at < h.end {
				return // 这一处已经用别的写法认过了
			}
		}
		out = append(out, h)
	}
	isCh := func(unit string) bool { return strings.Contains("话話回章", unit) }
	// each 找出 re 的每一处，group 是它的几个分组，没有的是空的。left 要求前面没有连着字母、数字和小数点。
	each := func(re *regexp.Regexp, left bool, f func(at, end int, g []string)) {
		for from := 0; from < len(s); {
			x := re.FindStringSubmatchIndex(s[from:])
			if x == nil {
				return
			}
			at, end := from+x[0], from+x[1]
			if left && at > 0 && (isAlnum(s[at-1]) || s[at-1] == '.') {
				_, n := utf8.DecodeRuneInString(s[at:])
				from = at + n
				continue
			}
			g := make([]string, len(x)/2)
			for i := range g {
				if x[2*i] >= 0 {
					g[i] = s[from+x[2*i] : from+x[2*i+1]]
				}
			}
			f(at, end, g)
			from = end
		}
	}
	// word 报告 end 前面的那个“卷”“话”是不是别的词的一半。
	word := func(end int, unit string) bool { return bookWords.MatchString(s[end-len(unit):]) }

	each(reBookRange, false, func(at, end int, g []string) {
		if at > 0 && !strings.HasPrefix(g[0], "第") && (isAlnum(s[at-1]) || s[at-1] == '.' || strings.HasSuffix(s[:at], "第")) {
			return
		}
		if n := spanOf(g[1], g[2]); n.ok && n.to > n.from && !word(end, g[3]) {
			add(bookHit{ch: isCh(g[3]), n: n, at: at, end: end})
		}
	})
	each(reBookPair, false, func(at, end int, g []string) {
		if word(end, g[2]) {
			return
		}
		a, b := spanOf(g[1], ""), spanOf(g[3], "")
		switch {
		case !a.ok:
		case !b.ok:
			add(bookHit{ch: isCh(g[2]), n: a, at: at, end: end})
		case isCh(g[2]) == isCh(g[4]) && b.from > a.from:
			add(bookHit{ch: isCh(g[2]), n: span{a.from, b.to, true}, at: at, end: end})
		default: // 第1卷-第3话
			add(bookHit{ch: isCh(g[2]), n: a, at: at, end: end - 1})
			out = append(out, bookHit{ch: isCh(g[4]), n: b, at: end - 1, end: end})
		}
	})
	total := func(at, end int, g []string) {
		if n := spanOf(g[1], ""); n.ok && n.from > 0 && n.from%10 == 0 {
			add(bookHit{ch: isCh(g[2]), n: span{10, n.from, true}, at: at, end: end, total: true})
		}
	}
	each(reBookAll, false, total)
	each(reBookAllEnd, true, func(at, end int, g []string) {
		if !startsHan(s[end:]) { // 第12话 全彩
			total(at, end, g)
		}
	})
	each(reBookPlain, true, func(at, end int, g []string) {
		if n := spanOf(g[1], ""); n.ok && !isYear(n.from/10) && !word(end, g[2]) {
			add(bookHit{ch: isCh(g[2]), n: n, at: at, end: end})
		}
	})
	each(reBookAfter, false, func(at, end int, g []string) {
		if n := spanOf(g[1], ""); n.ok && !startsHan(s[end:]) && ends(s, end) && !strings.HasSuffix(s[:at], "上") && !strings.HasSuffix(s[:at], "中") && !strings.HasSuffix(s[:at], "下") {
			add(bookHit{n: n, at: at, end: end})
		}
	})
	latin := func(ch bool) func(at, end int, g []string) {
		return func(at, end int, g []string) {
			if ch && at > 0 && s[at-1] == '(' && end < len(s) && s[end] == ')' && len(g[1]) < 4 { // (C99) 是展会的届数
				return
			}
			n := spanOf(g[1], g[2])
			if !n.ok || !ends(s, end) {
				return
			}
			add(bookHit{ch: ch, n: n, at: at, end: end})
		}
	}
	each(reBookVol, true, latin(false))
	each(reBookCh, true, latin(true))
	each(reBookV, false, func(at, end int, g []string) {
		if at > 0 && isAlnum(s[at-1]) && !isDigit(s[at-1]) || at > 0 && s[at-1] == '.' && len(g[1]) == 1 && g[2] == "" {
			return
		}
		if !ends(s, end) {
			return
		}
		// 话数后面的 v2 是修正版
		last, _ := utf8.DecodeLastRuneInString(strings.TrimRight(s[:at], " ])_"))
		if len(g[1]) == 1 && g[2] == "" && (unicode.IsDigit(last) || strings.ContainsRune("话話回章卷巻", last)) {
			add(bookHit{at: at, end: end, revision: true})
			return
		}
		if n := spanOf(g[1], g[2]); n.ok && (at == 0 || !isDigit(s[at-1])) {
			add(bookHit{n: n, at: at, end: end})
		}
	})
	each(reBookIssue, true, func(at, end int, g []string) {
		if n := spanOf(g[1], g[2]); n.ok {
			add(bookHit{ch: true, n: n, at: at, end: end})
		}
	})
	return out
}

// bareNumber 处理“星港漫游 05”“[05]”这种：去掉书名和括号里的说明以后，只剩一处数字才算。before 是它前面的字。
func bareNumber(s string) (n span, before string) {
	s = reParens.ReplaceAllString(s, " ")
	for _, x := range reBookBare.FindAllStringSubmatchIndex(s, -1) {
		at, end := x[0], x[1]
		if at > 0 && (isAlnum(s[at-1]) || s[at-1] == '.') || end < len(s) && isAlnum(s[end]) || startsHan(s[end:]) {
			continue
		}
		a, b := s[x[2]:x[3]], ""
		if x[4] >= 0 {
			b = s[x[4]:x[5]]
		}
		if v, err := strconv.ParseFloat(a, 64); err != nil || len(a) > 6 || v >= 10000 || v >= 1900 && v <= 2100 {
			continue
		}
		if n.ok || b != "" && (len(a) != len(b) || len(b) < 2) { // “2-05”多半是第 2 卷第 5 话，不猜
			return span{}, ""
		}
		if n = spanOf(a, b); !n.ok {
			return span{}, ""
		}
		before = s[:at]
	}
	return n, before
}

// spanOf 把一个或一头一尾两个数字换成 span。看不懂、后一个不比前一个大时没有。
func spanOf(a, b string) span {
	from, ok := tenths(a)
	if !ok || b == "" {
		return span{from, from, ok}
	}
	to, ok := tenths(b)
	if !ok || to <= from {
		return span{}
	}
	return span{from, to, true}
}

func tenths(s string) (int, bool) {
	head, tail, dot := strings.Cut(s, ".")
	n := cnAtoi(head)
	if s == "" || n < 0 || n > 9999 {
		return 0, false
	}
	n *= 10
	if dot {
		if len(tail) != 1 || !isDigit(tail[0]) {
			return 0, false
		}
		n += int(tail[0] - '0')
	}
	return n, true
}

// ends 报告数字到 end 就完了：后面不接着数字、字母，也不是 v1.02 这样的小数。话数后面的 v2 不算。
func ends(s string, end int) bool {
	rest := s[end:]
	if rest == "" {
		return true
	}
	if (rest[0] == 'v' || rest[0] == 'V') && len(rest) > 1 && isDigit(rest[1]) && (len(rest) == 2 || !isAlnum(rest[2])) {
		return true
	}
	return !isAlnum(rest[0]) && !(rest[0] == '.' && len(rest) > 1 && isDigit(rest[1]))
}

func startsHan(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.Is(unicode.Han, r)
}
