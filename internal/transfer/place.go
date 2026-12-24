package transfer

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// 离线下载的东西存进网盘时直接写成标准的名字：不动下好的文件（下载工具还认得它们），也不用事后再改名、移动。
// 作品的文件夹（“片名 (年份)”）由提交的人写在目标目录里，这里只管它下面：视频叫什么、放不放进季文件夹。

// Place 是提交离线下载时一起交来的命名规则。
type Place struct {
	Kind   string `json:"kind"`             // movie、series、comic、novel、item
	Name   string `json:"name"`             // movie：“片名 (年份)”；series：片名；comic、novel：书名，不带作者；item：想叫的名字
	Author string `json:"author,omitempty"` // 只用在 comic、novel 上：整本一个文件时叫“书名 (作者)”
	Keep   bool   `json:"keep,omitempty"`   // 只放进文件夹，里面的都保持原名；种子最外面那层文件夹照样去掉
	// 只用在 series 上，不写就是“按文件里的”。只写 season、不写 season_to 表示就是这一季，两个都写是多季包，每个文件看它自己的。
	// comic、novel 借这四个数：season、season_to 是第几卷，episode、episode_to 是第几话。
	Season   *int `json:"season,omitempty"`
	SeasonTo *int `json:"season_to,omitempty"`
	// 只在里面就一个视频时用；episode_to 是双集的后一集。
	Episode   *int   `json:"episode,omitempty"`
	EpisodeTo *int   `json:"episode_to,omitempty"`
	Label     string `json:"label,omitempty"` // 清晰度，例如 2160p：和已有的撞名时加在后面。只用在 movie、series 上
}

const (
	placeMovie  = "movie"
	placeSeries = "series"
	placeComic  = "comic"
	placeNovel  = "novel"
	placeItem   = "item"
)

// Check 核对规则写得对不对。
func (p *Place) Check() error {
	switch p.Kind {
	case placeMovie, placeSeries, placeComic, placeNovel:
	case placeItem:
		if p.Keep {
			return errors.New("place.kind 是 item 时不能写 keep：要原样存，不带 place 就行")
		}
	default:
		return errors.New("place.kind 只能是 movie、series、comic、novel 或 item")
	}
	if !plainName(p.Name) || len(p.Name) > 200 {
		return errors.New("place.name 不合法：不能是空的，不能带斜杠和首尾空格，最多 200 字节")
	}
	if p.Label != "" && (!plainName(p.Label) || len(p.Label) > 20) {
		return errors.New("place.label 不合法：不能带斜杠和首尾空格，最多 20 字节")
	}
	if p.Author != "" && (!plainName(p.Author) || len(p.Author) > 40) {
		return errors.New("place.author 不合法：不能带斜杠和首尾空格，最多 40 字节")
	}
	seasons := 99
	if p.book() {
		seasons = 9999 // 卷
	}
	in := func(n *int, most int) bool { return n == nil || *n >= 0 && *n <= most }
	if !in(p.Season, seasons) || !in(p.SeasonTo, seasons) || !in(p.Episode, 9999) || !in(p.EpisodeTo, 9999) {
		return errors.New("place 里的季是 0 到 99，集、卷、话是 0 到 9999")
	}
	if p.SeasonTo != nil && (p.Season == nil || *p.SeasonTo < *p.Season) || p.EpisodeTo != nil && (p.Episode == nil || *p.EpisodeTo < *p.Episode) {
		return errors.New("place 里的 season_to、episode_to 要和前一个一起写，而且不能更小")
	}
	return nil
}

// book 报告是不是漫画、小说。
func (p *Place) book() bool { return p.Kind == placeComic || p.Kind == placeNovel }

func plainName(n string) bool {
	return n != "" && n != "." && n != ".." && n == strings.TrimSpace(n) && utf8.ValidString(n) &&
		!strings.ContainsFunc(n, func(r rune) bool { return r == '/' || r == '\\' || r < 0x20 || r == 0x7f })
}

// oneSeason 返回说定了的那一季；没写、或者是多季包时没有。
func (p *Place) oneSeason() (int, bool) {
	if p.Season == nil || p.SeasonTo != nil && *p.SeasonTo != *p.Season {
		return 0, false
	}
	return *p.Season, true
}

// gotFile 是下好的一个文件：在任务目录里的路径（用“/”分隔）和大小。
type gotFile struct {
	path string
	size int64
}

var (
	videoExts = map[string]bool{".mkv": true, ".mp4": true, ".avi": true, ".ts": true, ".m2ts": true, ".mts": true, ".mov": true, ".wmv": true, ".rmvb": true, ".rm": true,
		".flv": true, ".webm": true, ".m4v": true, ".mpg": true, ".mpeg": true, ".ogm": true, ".divx": true, ".f4v": true, ".3gp": true, ".asf": true}
	// 跟着视频一起改名的：字幕和外挂的音轨。
	followExts = map[string]bool{".srt": true, ".ass": true, ".ssa": true, ".vtt": true, ".sub": true, ".idx": true, ".sup": true, ".mka": true}

	reExtra   = regexp.MustCompile(`(?i)^(?:sample|trailers?|teasers?|ncop|nced|pv|cm|menu)\d*$`)
	reExtraCn = regexp.MustCompile(`花絮|预告|預告|特典`)
	// 编号和正片对不上的：不猜是第几集，保持原名。
	reSpecial   = regexp.MustCompile(`(?i)^(?:sps?|ova|oad|specials?)\d*$`)
	reSpecialCn = regexp.MustCompile(`番外|特辑|特輯|特别篇|特別篇|特典|总集篇|總集篇|剧场版|劇場版|电影版|電影版`)
	reQuality   = regexp.MustCompile(`(?i)(?:2160|1440|1080|720|576|480)[pi]|[48]k`)
	reTarExt    = regexp.MustCompile(`(?i)\.tar\.[a-z0-9]{1,4}$`)
)

// videoGroup 是一个视频和跟着它改名的字幕：换名字时整组一起换。
type videoGroup struct {
	files []int // 第一个是视频
	tails []string
	dir   string
	base  string
	label string // 已经加上的清晰度
}

// arrange 定下每个文件存到目标目录下的哪里。纯函数：结果和 files 一一对应，路径合法、互不重名；files 里路径为空的（工具给的不合法）结果也是空的。
// taken 返回目标目录下的 dir 里已经有哪些名字，看不了时返回错误。
//
// 认不出、说不准的一律保持原名：认错了会存成别的东西，保持原名只是不好看。
func arrange(files []gotFile, p *Place, taken func(dir string) ([]string, error)) ([]string, error) {
	to := make([]string, len(files))
	for i, f := range files {
		to[i] = cleanRel(f.path)
	}
	from := slices.Clone(to) // 原来的路径
	outer := outerDir(to)
	disc := slices.ContainsFunc(to, onDisc)
	if p.Kind == placeItem {
		n := len(files)
		for i, t := range to {
			switch {
			case t == "":
			case outer != "" && !isDisc(outer):
				to[i] = p.Name + t[len(outer):]
			case n == 1:
				to[i] = p.Name + fileExt(t)
			default:
				to[i] = p.Name + "/" + t
			}
		}
		return unique(to), nil
	}
	if outer != "" && !isDisc(outer) {
		for i, t := range to {
			if t != "" {
				to[i] = t[len(outer)+1:]
			}
		}
	}
	if p.book() {
		return arrangeBook(to, outer, p, taken)
	}
	if disc || p.Keep { // 蓝光、DVD 原盘：里面的名字一个都不能改
		return unique(to), nil
	}
	stay := slices.Clone(to) // 不改名时放在哪里

	var videos, isos []int
	for i, t := range to {
		switch ext := strings.ToLower(path.Ext(t)); {
		case videoExts[ext]:
			videos = append(videos, i)
		case ext == ".iso":
			isos = append(isos, i)
		}
	}
	if len(videos) == 0 && len(isos) == 1 {
		videos = isos
	}
	if len(videos) == 0 {
		return unique(to), nil
	}
	words := map[int]bool{} // 名字里有花絮、样片这类词的
	biggest := videos[0]
	for _, i := range videos {
		words[i] = hasWord(path.Base(stay[i]), p.Name, reExtra, reExtraCn)
		if files[i].size > files[biggest].size {
			biggest = i
		}
	}
	var mains, extras []int
	for _, i := range videos {
		if words[i] && i != biggest && files[i].size < files[biggest].size/4 { // 三条都满足才算：不然片名里有 Trailer 的正片也会被当成花絮
			extras = append(extras, i)
		} else {
			mains = append(mains, i)
		}
	}

	groups := map[int]*videoGroup{}
	if p.Kind == placeMovie {
		slices.SortStableFunc(mains, func(a, b int) int { return cmp.Compare(files[b].size, files[a].size) })
		if len(mains) > 1 && files[mains[1]].size > files[mains[0]].size/2 {
			return unique(to), nil // 上下集，或者装着两部：说不准哪个是主片
		}
		groups[mains[0]] = &videoGroup{base: p.Name}
	} else {
		common := 0 // 一大半视频都带着这个词，说明它是片名的一部分
		for _, has := range words {
			if has {
				common++
			}
		}
		for i, name := range episodes(mains, from, stay, outer, p, func(i int) bool { return words[i] && common*2 <= len(videos) }) {
			groups[i] = &videoGroup{dir: path.Dir(name), base: path.Base(name)}
		}
	}
	for _, i := range extras {
		if !strings.Contains(stay[i], "/") {
			groups[i] = &videoGroup{dir: "Other", base: stem(stay[i])}
		}
	}
	attach(groups, videos, stay)

	order := []int{}
	for i, g := range groups {
		if g.dir == "." {
			g.dir = ""
		}
		order = append(order, i)
	}
	slices.Sort(order)
	order = splitVersions(groups, order, from)

	// 名字已经有了的整组换一个。existing 是目标里每个目录已有的和这次已经用掉的名字，视频还记着去掉扩展名的，已有 mkv、新来 mp4 也算撞名。
	existing := map[string]map[string]bool{}
	for _, i := range order {
		g := groups[i]
		used := existing[g.dir]
		if used == nil {
			used = map[string]bool{}
			existing[g.dir] = used
			if g.dir != "Other" { // 花絮撞名时存的时候加编号就行
				names, err := taken(g.dir)
				if err != nil {
					return nil, err
				}
				for _, n := range names {
					use(used, n)
				}
			}
		}
		if g.dir != "Other" {
			label := g.label
			if label == "" {
				if label = p.Label; label == "" {
					label = quality(from[i])
				}
			}
			base := g.base
			for n := 1; g.clash(used); n++ {
				g.base = base
				if g.label == "" && label != "" {
					g.base += " - " + label
				}
				if n > 1 || g.base == base {
					g.base += fmt.Sprintf(" (%d)", max(n, 2))
				}
			}
		}
		names := g.names()
		if slices.ContainsFunc(names, func(n string) bool { return len(n) > 255 }) {
			continue // 加上集数、语言以后太长：保持原名
		}
		for k, f := range g.files {
			use(used, names[k])
			to[f] = path.Join(g.dir, names[k])
		}
	}
	return unique(to), nil
}

// episodes 给剧集里认得出第几集的视频定名字：“Season 01/片名 S01E02”。认不出的不在结果里。
func episodes(mains []int, from, stay []string, outer string, p *Place, extra func(int) bool) map[int]string {
	type found struct {
		i   int
		own int // 文件自己说的季：先看文件名，再看它所在的文件夹
		epMark
	}
	var list []found
	for _, i := range mains {
		name := stem(from[i])
		x := found{i: i, epMark: parseEpisode(name, p.Name)}
		x.own = x.season
		dirs := []string{}
		if d := path.Dir(from[i]); d != "." {
			dirs = strings.Split(d, "/")
		}
		for k := len(dirs) - 1; k >= 0 && x.own < 0; k-- {
			x.own = parseSeason(dirs[k])
		}
		if len(mains) == 1 && p.Episode != nil { // 只有一个视频：以提交时定好的为准，不再听文件名的
			x.ep, x.epTo = *p.Episode, -1
			if p.EpisodeTo != nil && *p.EpisodeTo > *p.Episode {
				x.epTo = *p.EpisodeTo
			}
			if s, ok := p.oneSeason(); ok {
				x.own = s
			}
			list = append(list, x)
			continue
		}
		if outer != "" { // 最外层文件夹写的是整个种子，“TV + SP”不说明每个文件都是 SP
			dirs = dirs[1:]
		}
		odd := extra(i) || slices.ContainsFunc(dirs, func(d string) bool {
			return parseSeason(d) < 0 && (special(d, p.Name) || hasWord(d, p.Name, reExtra, reExtraCn))
		})
		if x.exact || x.ep >= 0 && !odd && !special(name, p.Name) {
			list = append(list, x)
		}
	}
	// 说定了是第几季、文件又都说是同一季时，照说定的：弹窗里看到什么就存成什么。文件里有好几季时才各看各的。第 0 季（特别篇）单算。
	want, fixed := p.oneSeason()
	said := map[int]bool{}
	for _, x := range list {
		if x.own != 0 {
			said[x.own] = true
		}
	}
	out := map[int]string{}
	for _, x := range list {
		s := x.own
		if fixed && (s < 0 || len(said) == 1 && s != 0) {
			s = want
		}
		if s < 0 {
			continue
		}
		name := fmt.Sprintf("Season %02d/%s S%02dE%02d", s, p.Name, s, x.ep)
		if x.epTo > x.ep {
			name += fmt.Sprintf("-E%02d", x.epTo)
		}
		out[x.i] = name
	}
	return out
}

// attach 把字幕归到同一个文件夹里、名字和它开头一样的视频。同时合得上几个时跟名字最长的：旁边有 05.mkv 和 05.5.mkv 时，05.5.ass 跟 05.5。
func attach(groups map[int]*videoGroup, videos []int, stay []string) {
	for _, i := range videos {
		if g := groups[i]; g != nil {
			g.files, g.tails = []int{i}, []string{path.Ext(stay[i])}
		}
	}
	for i, t := range stay {
		if !followExts[strings.ToLower(path.Ext(t))] {
			continue
		}
		best, size := -1, 0
		for _, v := range videos {
			base := stem(stay[v])
			name := path.Base(t)
			if path.Dir(t) == path.Dir(stay[v]) && len(name) > len(base) && name[len(base)] == '.' && strings.EqualFold(name[:len(base)], base) && len(base) > size {
				best, size = v, len(base)
			}
		}
		if g := groups[best]; g != nil {
			g.files, g.tails = append(g.files, i), append(g.tails, path.Base(t)[size:])
		}
	}
}

// splitVersions 处理一个种子里就撞名的：同一集有几个清晰度时各加各的，分不清的几个都保持原名。返回还要改名的。
func splitVersions(groups map[int]*videoGroup, order []int, from []string) []int {
	same := map[string][]int{}
	for _, i := range order {
		k := strings.ToLower(groups[i].dir + "/" + groups[i].base)
		same[k] = append(same[k], i)
	}
	return slices.DeleteFunc(order, func(i int) bool {
		g := groups[i]
		if g.dir == "Other" || g.label != "" {
			return false
		}
		list := same[strings.ToLower(g.dir+"/"+g.base)]
		if len(list) < 2 {
			return false
		}
		seen := map[string]bool{}
		for _, k := range list {
			q := quality(from[k])
			if q == "" || seen[q] {
				return true
			}
			seen[q] = true
		}
		for _, k := range list {
			groups[k].label = quality(from[k])
			groups[k].base += " - " + groups[k].label
		}
		return false
	})
}

// names 返回组里每个文件改成什么名字。
func (g *videoGroup) names() []string {
	out := make([]string, len(g.files))
	for k := range g.files {
		out[k] = g.base + g.tails[k]
	}
	return out
}

// clash 报告组里有没有哪个名字已经被占了。
func (g *videoGroup) clash(used map[string]bool) bool {
	if used["\x00"+strings.ToLower(g.base)] {
		return true
	}
	return slices.ContainsFunc(g.names(), func(n string) bool { return used[strings.ToLower(n)] })
}

// use 记下一个用掉的名字。有的存储不分大小写，所以都按小写比。
func use(used map[string]bool, name string) {
	low := strings.ToLower(name)
	used[low] = true
	if ext := path.Ext(low); videoExts[ext] || ext == ".iso" {
		used["\x00"+strings.TrimSuffix(low, ext)] = true
	}
}

// unique 让结果互不重名：后面的加编号。
func unique(to []string) []string {
	used := map[string]bool{}
	for i, t := range to {
		if t == "" {
			continue
		}
		dir, name := path.Split(t)
		for n := 1; used[strings.ToLower(t)]; n++ {
			t = dir + strings.TrimSpace(Numbered(name, n))
		}
		used[strings.ToLower(t)] = true
		to[i] = t
	}
	return to
}

// cleanRel 把工具报告的路径理成目标目录下的相对路径：每一段去掉首尾空格，不会跳到外面去。不合法时返回空。
func cleanRel(p string) string {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" {
		return ""
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if s = strings.TrimSpace(s); s == "" || s == "." || s == ".." { // “.. ”去掉空格就成了上一级
			s = "_"
		}
		segs[i] = s
	}
	return strings.Join(segs, "/")
}

// outerDir 返回把所有东西装在一起的那一层文件夹，没有时为空。
func outerDir(list []string) string {
	outer := ""
	for _, t := range list {
		if t == "" {
			continue
		}
		top, _, ok := strings.Cut(t, "/")
		if !ok || outer != "" && top != outer {
			return ""
		}
		outer = top
	}
	return outer
}

func isDisc(dir string) bool {
	return strings.EqualFold(dir, "BDMV") || strings.EqualFold(dir, "VIDEO_TS")
}

func onDisc(t string) bool { return slices.ContainsFunc(strings.Split(path.Dir(t), "/"), isDisc) }

func stem(p string) string { return strings.TrimSuffix(path.Base(p), path.Ext(p)) }

func fileExt(p string) string {
	if tar := reTarExt.FindString(p); tar != "" {
		return tar
	}
	return path.Ext(p)
}

// special 报告名字里有没有番外、特辑这类字样：它们的编号和正片对不上。
func special(name, title string) bool { return hasWord(name, title, reSpecial, reSpecialCn) }

// hasWord 报告名字里有没有单独成词的外文标记，或者中文标记。片名里本来就有的不算。
func hasWord(name, title string, latin, cn *regexp.Regexp) bool {
	name = cutTitle(halfWidth(name), halfWidth(title))
	return cn.MatchString(name) || slices.ContainsFunc(reRun.FindAllString(name, -1), latin.MatchString)
}

// quality 从路径里认清晰度，先看文件名，再看外面的文件夹。
func quality(p string) string {
	for ; p != "." && p != ""; p = path.Dir(p) {
		name := path.Base(p)
		for _, at := range reQuality.FindAllStringIndex(name, -1) {
			if (at[0] == 0 || !isDigit(name[at[0]-1])) && (at[1] == len(name) || !isAlnum(name[at[1]])) {
				if q := strings.ToLower(name[at[0]:at[1]]); q != "4k" {
					return q
				}
				return "2160p"
			}
		}
	}
	return ""
}
