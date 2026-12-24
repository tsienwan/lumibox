package transfer

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// 从视频的文件名里读出是第几季第几集。只用在文件名上：资源名（种子的标题）由提交的人先拆好，用 Place 交过来。
//
// Aleph 仓库里也有一份同样的规则，两边用内容相同的 testdata/episodes.txt。改规则先改表，两边一起改。

// epMark 是读出来的季和集，没写的是 -1。
type epMark struct {
	season, ep, epTo int
	exact            bool // S01E02 这种季、集都写明的写法
}

var (
	reSE       = regexp.MustCompile(`(?i)S(\d{1,2})[ ._\-\[\]]{0,3}EP?[ ._]?(\d{1,4})`)
	reCross    = regexp.MustCompile(`(?i)(\d{1,2})x(\d{2,3})`)
	reLongSE   = regexp.MustCompile(`(?i)Season[ ._]*(\d{1,2})[ ._,\-]*Episode[ ._]*(\d{1,4})`)
	reTailE    = regexp.MustCompile(`(?i)^(?:[ ._]?-[ ._]?(?:S\d{1,2})?|[ ._]?)EP?(\d{1,4})`) // S01E01-E02、S01E01E02
	reTailN    = regexp.MustCompile(`^-(\d{1,3})`)                                            // S01E01-02
	reSeasons  = []*regexp.Regexp{regexp.MustCompile(`第\s*(` + cnNum + `)\s*季`), regexp.MustCompile(`(?i)Season[ ._]?(\d{1,2})`), regexp.MustCompile(`(?i)(\d{1,2})(?:st|nd|rd|th)[ ._]Season`), regexp.MustCompile(`(?i)S(\d{1,2})`)}
	reCnEp     = regexp.MustCompile(`第\s*(` + cnNum + `)\s*(?:[-~至到]\s*第?\s*(` + cnNum + `)\s*)?[集话話回]`)
	reEP       = regexp.MustCompile(`(?i)(?:Episode[ ._]?|EP[ ._]?|E)(\d{1,4})`)
	reDash     = regexp.MustCompile(`(?i)\s-\s(\d{1,4})(?:v\d)?(?:$|[\s\[(])`)
	reBracket  = regexp.MustCompile(`(?i)\[\s*(\d{1,4})(?:v\d)?(?:\s*(?:END|Fin|完))?\s*\]`)
	reAlone    = regexp.MustCompile(`(?i)^\s*(\d{1,4})(?:v\d)?(?:\s*(?:END|Fin|完))?\s*$`)
	reIssue    = regexp.MustCompile(`第\s*` + cnNum + `\s*期`)
	reDate     = regexp.MustCompile(`(?:19|20)\d\d[.\-_ ]?(?:0[1-9]|1[0-2])[.\-_ ]?(?:0[1-9]|[12]\d|3[01])`)
	reTotal    = regexp.MustCompile(`[全共]\s*` + cnNum + `\s*[集话話回]|` + cnNum + `\s*[集话話回]全`)
	reDecimal  = regexp.MustCompile(`(?i)^\.\d(?:v\d)?(?:$|[^0-9a-z.]|\.[^0-9]|\.\d{3,4}[pi])`)
	reVolume   = regexp.MustCompile(`(?i)(?:vol|volume|disc|disk|cd|dvd|part|pt)[ ._]*$`)
	reAudio    = regexp.MustCompile(`(?i)(?:ddp?|dd\+|e?-?ac-?3|aac|dts|hd|ma|truehd|flac|opus|l?pcm)?[ .\-]?[1-9]\.[0-2](?:ch)?`)
	reH26      = regexp.MustCompile(`(?i)h[. ]?26[456]`)
	reRun      = regexp.MustCompile(`[0-9A-Za-z]+`)
	reEpRun    = regexp.MustCompile(`(?i)^(\d{1,3})(?:v\d|END|Fin)?$`)
	reChecksum = regexp.MustCompile(`^[0-9A-Fa-f]{8}$`)
	reSizeRun  = regexp.MustCompile(`^(?:2160|1440|1080|720|576|480)$`)
)

const cnNum = `[0-9零〇一二两三四五六七八九十百]{1,6}`

// parseEpisode 从文件名（不带扩展名）里读出季和集。title 是片名，里面的数字不算集数。
// 说不准的一律当作没有：认错了会存成别的一集，认不出只是保持原名。
func parseEpisode(name, title string) epMark {
	name = halfWidth(name)
	none := epMark{season: -1, ep: -1, epTo: -1}
	m := epMark{season: parseSeason(name), ep: -1, epTo: -1}
	var found []epMark
	for _, re := range []*regexp.Regexp{reSE, reCross, reLongSE} {
		for _, at := range re.FindAllStringSubmatchIndex(name, -1) {
			if !bounded(name, at[0], at[1]) {
				continue
			}
			if decimal(name[at[1]:]) {
				return none
			}
			x := epMark{season: atoi(name[at[2]:at[3]]), ep: atoi(name[at[4]:at[5]]), epTo: -1, exact: true}
			x.epTo = tail(name[at[1]:], x.ep)
			if n := len(found); n > 0 && x.season == found[n-1].season && x.ep == found[n-1].epTo {
				continue // S01E01-S01E02 的后一半
			}
			found = append(found, x)
		}
		if len(found) > 0 {
			break
		}
	}
	if len(found) > 0 {
		for _, x := range found[1:] {
			if x != found[0] {
				return none // 写了两处、说的不一样
			}
		}
		return found[0]
	}

	// one 报告有没有这种写法。只说了一个集数时记下来；找到几处、说的不一样，或者是 07.5 这样的，就是说不准，不再试别的写法。
	one := func(re *regexp.Regexp, latin bool) (hit bool) {
		for _, at := range re.FindAllStringSubmatchIndex(name, -1) {
			if latin && !bounded(name, at[0], at[3]) {
				continue
			}
			if decimal(name[at[3]:]) {
				m.ep, m.epTo = -1, -1
				return true
			}
			ep, to := cnAtoi(name[at[2]:at[3]]), -1
			switch {
			case ep < 0 || isYear(ep) || re == reBracket && reSizeRun.MatchString(name[at[2]:at[3]]):
				continue
			case len(at) > 4 && at[4] >= 0:
				if to = cnAtoi(name[at[4]:at[5]]); to <= ep {
					to = -1
				}
			case latin:
				to = tail(name[at[3]:], ep)
			}
			if hit && (ep != m.ep && ep != m.epTo) {
				m.ep, m.epTo = -1, -1
				return true
			} else if !hit {
				m.ep, m.epTo, hit = ep, to, true
			}
		}
		return hit
	}
	if one(reAlone, false) || one(reCnEp, false) || one(reEP, true) {
		return m
	}
	// 剩下的写法只有一个光秃秃的数字。“第几期”有时指季有时指集，按日期的更不是集数，都不猜。
	if reIssue.MatchString(name) || hasDate(name) {
		return m
	}
	if one(reDash, false) || one(reBracket, false) {
		return m
	}
	m.ep = bareEpisode(name, title)
	return m
}

// bareEpisode 处理“群星渡口05”这种：去掉清晰度、编码、校验码、年份、季和片名以后，只剩一处一到三位的数字才算。
func bareEpisode(name, title string) int {
	name = cutTitle(name, halfWidth(title))
	for _, re := range append([]*regexp.Regexp{reTotal, reH26}, reSeasons...) {
		name = re.ReplaceAllString(name, " ")
	}
	for _, at := range backward(reAudio.FindAllStringIndex(name, -1)) {
		if (at[0] == 0 || !isDigit(name[at[0]-1])) && (at[1] == len(name) || !isDigit(name[at[1]])) {
			name = name[:at[0]] + " " + name[at[1]:]
		}
	}
	ep := -1
	for _, at := range reRun.FindAllStringIndex(name, -1) {
		run := name[at[0]:at[1]]
		n, err := strconv.Atoi(run)
		if reSizeRun.MatchString(run) || reChecksum.MatchString(run) || err == nil && isYear(n) {
			continue
		}
		if err == nil && len(run) > 3 {
			return -1
		}
		x := reEpRun.FindStringSubmatch(run)
		if x == nil {
			continue
		}
		if ep >= 0 || reVolume.MatchString(name[:at[0]]) {
			return -1
		}
		ep = atoi(x[1])
	}
	return ep
}

// parseSeason 从文件名或文件夹名里读出是第几季，没写、写了几季的都是 -1。
func parseSeason(name string) int {
	name = halfWidth(name)
	season := -1
	for i, re := range reSeasons {
		for _, at := range re.FindAllStringSubmatchIndex(name, -1) {
			if i > 0 && !bounded(name, at[0], at[1]) {
				continue
			}
			// “S2特工”是片名。
			if r, _ := utf8.DecodeRuneInString(name[at[1]:]); i == len(reSeasons)-1 && unicode.Is(unicode.Han, r) && r != '第' {
				continue
			}
			n := cnAtoi(name[at[2]:at[3]])
			if n < 0 || n > 99 {
				continue
			}
			if season >= 0 && n != season {
				return -1
			}
			season = n
		}
	}
	return season
}

// tail 看集数后面是不是还连着一集（S01E01-E02），返回最后一集，没有时是 -1。
func tail(rest string, ep int) int {
	for i, re := range []*regexp.Regexp{reTailE, reTailN} {
		at := re.FindStringSubmatchIndex(rest)
		if at == nil || at[1] < len(rest) && isAlnum(rest[at[1]]) {
			continue
		}
		if to := atoi(rest[at[2]:at[3]]); to > ep && (i == 0 || to-ep < 10) {
			return to
		}
	}
	return -1
}

// bounded 报告 s[from:to] 前后没有连着别的字母和数字（集数后面的 v2、连着的下一集 E02 不算）。
func bounded(s string, from, to int) bool {
	if from > 0 && isAlnum(s[from-1]) {
		return false
	}
	rest := s[to:]
	if rest == "" || !isAlnum(rest[0]) {
		return true
	}
	if len(rest) > 1 && (rest[0] == 'v' || rest[0] == 'V') && isDigit(rest[1]) && (len(rest) == 2 || !isAlnum(rest[2])) {
		return true
	}
	at := reTailE.FindStringIndex(rest)
	return at != nil && (at[1] == len(rest) || !isAlnum(rest[at[1]]))
}

// hasDate 报告名字里有没有日期，例如 2024.03.08、20240308。
func hasDate(name string) bool {
	for _, at := range reDate.FindAllStringIndex(name, -1) {
		if (at[0] == 0 || !isDigit(name[at[0]-1])) && (at[1] == len(name) || !isDigit(name[at[1]])) {
			return true
		}
	}
	return false
}

// decimal 报告数字后面跟着的是不是小数：07.5 不是第 7 集。
func decimal(rest string) bool { return reDecimal.MatchString(rest) }

// cutTitle 去掉名字里的片名，分隔符写得不一样也认得。
func cutTitle(name, title string) string { return swapTitle(name, title, " ") }

// swapTitle 把名字里的片名换成 with。
func swapTitle(name, title, with string) string {
	words := strings.FieldsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 {
		return name
	}
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	re, err := regexp.Compile(`(?i)` + strings.Join(words, `[^\p{L}\p{N}]*`))
	if err != nil {
		return name
	}
	for _, at := range re.FindAllStringIndex(name, -1) {
		if (at[0] == 0 || !isDigit(name[at[0]-1]) || !isDigit(name[at[0]])) && (at[1] == len(name) || !isDigit(name[at[1]]) || !isDigit(name[at[1]-1])) {
			return name[:at[0]] + with + name[at[1]:]
		}
	}
	return name
}

// halfWidth 把全角的字母、数字、标点换成半角的，方头括号换成方括号。
func halfWidth(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= '！' && r <= '～':
			return r - 0xFEE0
		case r == '　':
			return ' '
		case r == '【':
			return '['
		case r == '】':
			return ']'
		}
		return r
	}, s)
}

// isYear 报告 n 像不像年份：1900 到明年。
func isYear(n int) bool { return n >= 1900 && n <= time.Now().Year()+1 }

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isAlnum(b byte) bool { return isDigit(b) || b|0x20 >= 'a' && b|0x20 <= 'z' }

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// cnAtoi 认阿拉伯数字和一万以内的中文数字，认不出是 -1。
func cnAtoi(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	total, cur, units := 0, -1, false
	for _, r := range s {
		if d := strings.IndexRune("零一二三四五六七八九", r); d >= 0 || r == '〇' || r == '两' || r == '兩' {
			d /= len("零")
			switch r {
			case '〇':
				d = 0
			case '两', '兩':
				d = 2
			}
			if cur > 0 && !units { // “一二”写成 12
				d += cur * 10
			}
			cur = d
			continue
		}
		unit := map[rune]int{'十': 10, '百': 100, '千': 1000}[r]
		if unit == 0 {
			return -1
		}
		total += max(cur, 1) * unit
		cur, units = -1, true
	}
	return total + max(cur, 0)
}

func backward(s [][]int) [][]int {
	slices.Reverse(s)
	return s
}
