package transfer

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 漫画、小说怎么放：文件夹（“书名 (作者)”）写在目标目录里，里面只有一层，每一卷、每一话一个文件，或者一个装着图片的文件夹。
// 只有一层是因为 Aleph 看漫画、小说只看最外面：留在子文件夹里的卷看不到，子文件夹还会变成空的一话。

var (
	comicExts = map[string]bool{".cbz": true, ".zip": true, ".cbr": true, ".rar": true, ".cb7": true, ".7z": true, ".pdf": true, ".epub": true, ".mobi": true, ".azw3": true}
	novelExts = map[string]bool{".epub": true, ".mobi": true, ".azw3": true, ".pdf": true, ".txt": true, ".md": true}
	pageExts  = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".avif": true, ".bmp": true}

	reEdition  = regexp.MustCompile(`首刷限定版|特[装裝]版|限定版`)
	reBookNote = regexp.MustCompile(`(?i)说明|說明|必读|必讀|更多|网址|網址|声明|聲明|readme`)
	// 第12话 上、长夜行（下）：另一半还在别处，不能顶着整话、整本的名字。
	reHalf = regexp.MustCompile(`(?:^|[\s\[(_\-话話回章卷巻册冊集0-9])(?:[上中下]|[上中下前后後][册冊卷部篇集编編])$`)

	// 不说明是哪一部作品的字：格式、语言、做的人、完结没有。
	reBookJunk = regexp.MustCompile(`(?i)\b(?:epub|mobi|azw3|pdf|txt|cbz|cbr|cb7|zip|rar|7z|jpe?g|png|webp|digital|webrip|hq|hd|kindle|comics?|manga|raws?|scans?|c\.c)\b|` +
		`作者(?:\s*:\s*|\s+)[^\s\[\]()《》` + titleMark + `]+|[^\s\[\]()《》` + titleMark + `]*(?:[汉漢]化[组組]?|出版社|字幕[组組])|` +
		`(?:精校|校对|校對|扫描|掃描|电子|電子|漫画|漫畫|高清|中文|日文|英文)版?|全本|全集|完本|已?完[结結]|连载中?|連載中?|[单單](?:行本|话|話)|(?:轻|輕)?(?:小说|小說)|正[文篇]|本篇|` +
		`繁[体體](?:中文)?|[简簡][体體](?:中文)?|扫图|掃圖|东立|東立|尖端|青文|玉皇朝|长鸿|(?:台[湾灣]|天[闻聞])?角川`)
	// 说明是另一部作品的字：书名对得上，也不能和正传排在一起。
	reBookOther = regexp.MustCompile(`(?i)外[传傳]|[前后後别別][传傳]|[续續][篇集传傳作]|番外|第\s*` + cnNum + `\s*[季部篇期]|season\s*\d|(?:完全|爱藏|愛藏|文库|文庫|新装|新裝|彩色|重制|重製)版|全彩`)
	reBracketed = regexp.MustCompile(`\[[^\[\]]*\]|\([^()]*\)|《[^《》]*》`)
)

// loosePages 是散着的图最多几张时不当成一话：多半是招募图、说明图。和 Aleph 的 fewPages 一样。
const loosePages = 3

// bookUnit 是能改名的一样东西：一个书的文件，或者一个直接装着图片的文件夹。
type bookUnit struct {
	file   int    // 文件夹时是 -1
	folder string // 装着图片的文件夹原来的路径，最外层是空的
	dir    string // 它外面的文件夹
	stem   string // 名字，不带扩展名
	ext    string
	mark   bookMark
	vol    span   // 加上从外面的文件夹看出来的
	outer  int    // 从外面第几层看出来的卷，自己写着、或者哪里都没写时是 -1
	owner  string // 写的是哪部作品，空的就是这一部
	plain  string // 整个名字去掉书名、作者、格式以后还剩什么，空的就是只写了书名
	alien  bool   // 写着卷的那一层文件夹是别的作品的
	extra  bool   // 番外、特典
	name   string // 改成什么（不带扩展名），空的表示保持原名
}

// arrangeBook 是 arrange 里漫画、小说的那一支。rel 是去掉外壳以后的路径，shell 是去掉的那层文件夹（没有时是空的）。
func arrangeBook(rel []string, shell string, p *Place, taken func(dir string) ([]string, error)) ([]string, error) {
	comic := p.Kind == placeComic
	full := p.Name
	if p.Author != "" {
		full += " (" + p.Author + ")"
	}
	units, notes := bookUnits(rel, shell, p)
	if len(units) == 0 {
		return unique(rel), nil
	}
	if !p.Keep {
		nameBooks(units, p, full)
	}

	existing, err := taken("")
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, n := range existing {
		used[strings.ToLower(n)] = true
	}
	// free 在最外层占一个没人用的名字。
	free := func(base, ext string) string {
		if len(ext) > 20 { // 名字里碰巧有个点
			base, ext = base+ext, ""
		}
		name := strings.TrimSpace(cutBytes(base, 255-len(ext)) + ext)
		if name == "" || name == "." || name == ".." {
			base, name = "_", "_"+ext
		}
		for n := 2; used[strings.ToLower(name)]; n++ {
			tail := fmt.Sprintf(" (%d)", n) + ext
			name = strings.TrimSpace(cutBytes(base, 255-len(tail)) + tail)
		}
		used[strings.ToLower(name)] = true
		return name
	}

	to := slices.Clone(rel)
	placed := make([]bool, len(rel))
	folders := map[string]string{} // 装着图片的文件夹 → 改成什么
	named := false
	for _, u := range units {
		base := u.name
		if base == "" {
			base = u.keep(p, full, shell)
		} else {
			named = true
		}
		if u.file >= 0 {
			to[u.file], placed[u.file] = free(base, u.ext), true
		} else {
			folders[u.folder] = free(base, "")
		}
	}
	atTop, topHeap := folders[""]
	for i, t := range rel {
		if t == "" || placed[i] {
			continue
		}
		dir, base := dirOf(t), path.Base(t)
		if topHeap && dir == "" && comic && pageExts[strings.ToLower(path.Ext(base))] {
			to[i] = atTop + "/" + base
			continue
		}
		// 在一话的文件夹里的跟着它走
		up := dir
		for up != "" && folders[up] == "" {
			up = dirOf(up)
		}
		switch {
		case up != "":
			to[i] = folders[up] + t[len(up):]
		case notes[i] && named:
			to[i] = "Other/" + base
		case comic || dir == "" || notes[i]:
			flat := strings.ReplaceAll(t, "/", " ")
			ext := path.Ext(base)
			to[i] = free(strings.TrimSuffix(flat, ext), ext)
		}
	}
	return unique(to), nil
}

// bookUnits 找出能改名的东西，按文件的先后排。notes 是小说旁边的使用说明一类：放进 Other，不然会被当成一章。
func bookUnits(rel []string, shell string, p *Place) (units []*bookUnit, notes map[int]bool) {
	comic := p.Kind == placeComic
	exts := novelExts
	if comic {
		exts = comicExts
	}
	notes = map[int]bool{}
	pages, books := map[string]int{}, map[string]bool{}
	for i, t := range rel {
		if t == "" {
			continue
		}
		switch ext := strings.ToLower(path.Ext(t)); {
		case exts[ext]:
			books[dirOf(t)] = true
			u := &bookUnit{file: i, dir: dirOf(t), stem: stem(t), ext: path.Ext(t)}
			if (ext == ".txt" || ext == ".md") && !comic && reBookNote.MatchString(bookText(u.stem, p.Name)) {
				notes[i] = true
				continue
			}
			units = append(units, u)
		case comic && pageExts[ext]:
			dir := dirOf(t)
			if pages[dir]++; pages[dir] > 1 {
				continue
			}
			u := &bookUnit{file: -1, folder: dir, dir: dirOf(dir), stem: path.Base(dir)}
			if dir == "" {
				u.dir, u.stem = "", shell
			}
			units = append(units, u)
		}
	}
	if len(units) == 0 && len(notes) == 1 { // 只有这一个，那就是书
		for i := range notes {
			units = append(units, &bookUnit{file: i, dir: dirOf(rel[i]), stem: stem(rel[i]), ext: path.Ext(rel[i])})
		}
		clear(notes)
	}
	all := len(units)
	units = slices.DeleteFunc(units, func(u *bookUnit) bool {
		return u.file < 0 && all > 1 && pages[u.folder] <= loosePages && (u.folder == "" || books[u.folder])
	})
	return units, notes
}

// dirOf 是外面的文件夹，在最外层时是空的。
func dirOf(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

// nameBooks 给认得出的定名字，写进 name。
func nameBooks(units []*bookUnit, p *Place, full string) {
	var vol, ch span
	if p.Season != nil {
		vol = whole(*p.Season, *p.Season)
		if p.SeasonTo != nil {
			vol.to = *p.SeasonTo * 10
		}
	}
	if p.Episode != nil {
		ch = whole(*p.Episode, *p.Episode)
		if p.EpisodeTo != nil {
			ch.to = *p.EpisodeTo * 10
		}
	}
	readBooks(units, p, vol, ch)

	one := len(units) == 1
	if u := units[0]; one {
		// 只有一个：以提交时定好的为准。定的是一段、它自己写着其中一个的，听它自己的。
		pick := func(own *span, want span) {
			if want.ok && !(own.ok && own.from >= want.from && own.to <= want.to) {
				*own = want
			}
		}
		if vol.ok || ch.ok {
			u.extra, u.owner = false, ""
			pick(&u.vol, vol)
			pick(&u.mark.ch, ch)
		}
	} else if vol.ok && vol.from == vol.to {
		for _, u := range units { // 单独一卷，里面按话分
			if u.mark.ch.ok && !u.vol.ok {
				u.vol = vol
			}
		}
	}

	// 只有写着这个书名的（或者什么书名都没写的）才改；全都写着同一个别的名字，那是它的外文名，也改。
	owners := map[string]bool{}
	for _, u := range units {
		if u.known(one) {
			owners[u.owner] = true
		}
	}
	for _, u := range units {
		if !u.known(one) || len(owners) > 1 && u.owner != "" {
			continue
		}
		if !(one && (vol.ok || ch.ok)) && reHalf.MatchString(strings.TrimRight(bookText(u.stem, p.Name), " )]")) {
			continue
		}
		if p.Kind == placeNovel && one && u.mark.ch.to > u.mark.ch.from && !u.vol.ok {
			u.name = full // 一个文件写着“1-1200章”：就是整本
			continue
		}
		u.name = bookName(p.Name, u.vol, u.mark.ch)
		if ed := reEdition.FindString(bookText(u.stem, p.Name)); ed != "" {
			u.name += " " + ed
		}
	}
	if (vol.ok || ch.ok) && !(p.Kind == placeNovel && ch.to > ch.from && !vol.ok) {
		full = bookName(p.Name, vol, ch) // 提交时写了是哪几卷：不是整本
	}
	nameWhole(units, p, full)

	// 两个认成同一卷（同一话）的，分不清谁是谁，都保持原名。格式不一样的不算：一本书本来就有几种格式。
	same := map[string]int{}
	key := func(u *bookUnit) string { return fmt.Sprintf("%t/%s", u.file < 0, strings.ToLower(u.name+u.ext)) }
	for _, u := range units {
		same[key(u)]++
	}
	for _, u := range units {
		if u.name != "" && (same[key(u)] > 1 || len(u.name)+len(u.ext) > 255) {
			u.name = ""
		}
	}
}

// known 报告认没认出是第几卷第几话。文件自己没写、外面那层文件夹写着卷的，要它只写了书名（或者一共就它一个）才算：
// 第01卷/星港漫游.cbz 是第 1 卷，第01卷/彩页/ 不是。
func (u *bookUnit) known(one bool) bool {
	return !u.extra && (u.mark.found() || u.vol.ok && (one || u.plain == ""))
}

// readBooks 读出每一样是第几卷第几话、写的是哪部作品。
func readBooks(units []*bookUnit, p *Place, vol, ch span) {
	type dirInfo struct {
		vol   span
		owner string
		extra bool
	}
	seen := map[string]dirInfo{}
	info := func(name string) dirInfo {
		d, ok := seen[name]
		if !ok {
			m := parseVolume(name, p.Name, 0)
			s := bookText(name, p.Name)
			d.extra = extraBook(s)
			if m.vol.ok && m.vol.from == m.vol.to {
				d.vol = m.vol
			}
			if m.found() {
				s = m.before
			}
			if d.owner = bookOwner(s, p.Author); strings.Trim(d.owner, "0123456789") == "" {
				d.owner = ""
			}
			seen[name] = d
		}
		return d
	}
	read := func(u *bookUnit, bare byte) {
		u.mark = parseVolume(u.stem, p.Name, bare)
		u.owner = bookOwner(u.mark.before, p.Author)
	}
	for _, u := range units {
		read(u, 0)
		u.outer, u.vol = -1, u.mark.vol
		s := bookText(u.stem, p.Name)
		u.extra = extraBook(s) && !u.mark.found()
		u.plain = bookOwner(s, p.Author)
		if u.dir == "" {
			continue
		}
		dirs := strings.Split(u.dir, "/")
		for k, d := range slices.Backward(dirs) {
			x := info(d)
			u.extra = u.extra || x.extra
			if !u.vol.ok && x.vol.ok {
				u.vol, u.outer = x.vol, k
			}
			u.owner += x.owner
			u.alien = u.alien || u.outer >= 0 && x.owner != ""
		}
	}
	// 光秃秃的数字：资源名里写了是第几卷到第几卷（或第几话到第几话），才知道它是什么。有一个超出去的，就是另一种编号，都不认。
	want, bare := vol, byte('v')
	if ch.ok {
		want, bare = ch, 'c'
	}
	if vol.ok && ch.ok || want.to <= want.from {
		return
	}
	var list []*bookUnit
	for _, u := range units {
		if u.mark.found() || u.extra || bare == 'v' && u.vol.ok {
			continue
		}
		m := parseVolume(u.stem, p.Name, bare)
		n := m.vol
		if bare == 'c' {
			n = m.ch
		}
		if !n.ok {
			continue
		}
		if n.to > want.to || n.from < want.from && n.from != 0 {
			return
		}
		list = append(list, u)
	}
	for _, u := range list {
		dirs := u.owner // 上面只加了文件夹说的
		read(u, bare)
		u.owner += dirs
		if bare == 'v' {
			u.vol = u.mark.vol
		}
	}
}

// nameWhole 给自己没写第几卷第几话、装着整本的定名字：full，一般是“书名 (作者)”。
func nameWhole(units []*bookUnit, p *Place, full string) {
	if slices.ContainsFunc(units, func(u *bookUnit) bool { return u.name != "" }) {
		return
	}
	groups := map[string][]*bookUnit{} // 按名字里除了书名以外还写了什么分
	for _, u := range units {
		if u.mark.found() || u.vol.ok {
			return
		}
		groups[u.plain] = append(groups[u.plain], u)
	}
	main, ok := groups[""]
	if !ok && (len(units) == 1 || len(groups) == 1 && p.Kind == placeNovel) { // 都写着同一个别的名字：是它的外文名
		u := units[0]
		main, ok = units, !u.extra && !halfOnly(u.plain)
	}
	if ok {
		for _, u := range main {
			u.name = full
		}
	}
}

func halfOnly(key string) bool { return reHalf.FindString(key) == key && key != "" }

// keep 是不改名时在最外层叫什么：把原来外面几层文件夹的名字接在前面，免得丢了意思。
func (u *bookUnit) keep(p *Place, full, shell string) string {
	if u.file < 0 && u.folder == "" { // 直接摊在最外面的图片：放进一层文件夹，不然下次再下一话会混在一起
		if shell != "" {
			return shell
		}
		return full
	}
	var parts []string
	if u.dir != "" {
		parts = strings.Split(u.dir, "/")
	}
	if u.outer >= 0 && !u.alien && !p.Keep {
		parts = append([]string{bookName(p.Name, u.vol, span{})}, parts[u.outer+1:]...)
	}
	if long := strings.Join(append(parts, u.stem), " "); len(long)+len(u.ext) <= 255 {
		return long
	}
	return u.stem
}

// bookOwner 看 s（bookText 的结果，或者它在卷话前面的一段）写的是哪部作品，返回去掉标点的名字；空的表示就是这一部，或者没写。
func bookOwner(s, author string) string {
	s = reBookJunk.ReplaceAllString(s, " ")
	if a := halfWidth(author); a != "" {
		s = strings.ReplaceAll(s, a, " ")
	}
	titled := strings.Contains(s, titleMark)
	inside, outside := "", ""
	rest := reBracketed.ReplaceAllStringFunc(s, func(seg string) string {
		key := foldKey(seg)
		switch {
		case strings.Contains(seg, titleMark), reBookOther.MatchString(seg), halfOnly(key):
			outside += key // 括号里写着书名、外传、上下册：算进去
		case seg[0] != '(' && key != "全" && key != "完" && key != "完全":
			inside += key
		}
		return " "
	})
	key := outside + foldKey(rest)
	if key == "" && !titled {
		key = inside // 只有方括号，里面又没有认得的书名
	}
	return key
}

// foldKey 只留下字母、数字和汉字，用来比较。
func foldKey(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// cutBytes 把名字截到最多 n 字节，不切坏字。
func cutBytes(s string, n int) string {
	for len(s) > n {
		_, k := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-k]
	}
	return s
}
