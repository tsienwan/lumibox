package gateway

import (
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 找重复文件：先按大小分组，再比内容。
//
// 网盘自己给的校验值优先，但只有同一种算法的才能比；存在本机磁盘上的文件先比开头和结尾，还一样的才读全文，
// 算的时候顺带把同组网盘文件用的那种算法一起算出来，这样不用下载网盘里的就能比。
// 剩下没法比的不猜：报出有多少，由人决定要不要把它们从网盘读一遍。

// kindDups 是查重的任务类型。
const kindDups = "duplicates"

const (
	dupsV      = 1
	dupsGroups = 2000     // 结果里最多留多少组
	dupsFiles  = 20000    // 结果里最多留多少个文件
	dupsEdge   = 64 << 10 // 比开头和结尾时各读多少
)

// dupsParams 是任务的参数。
type dupsParams struct {
	V    int      `json:"v"`
	Path string   `json:"path"`
	Skip []string `json:"skip"`
	Read bool     `json:"read"` // 没有能比较的校验值时，不在本机上的也读出来比
}

// dupsReport 是一次查重的结果，路径都是全局路径。
type dupsReport struct {
	V       int        `json:"v"`
	Path    string     `json:"path"`
	At      int64      `json:"at"`
	Indexed bool       `json:"indexed"`
	Skipped int        `json:"skipped"`
	Failed  int        `json:"failed"`
	Read    bool       `json:"read"`
	Groups  []dupGroup `json:"groups"` // 能腾出来的空间从大到小
	More    int        `json:"more"`   // 还有多少组没有列出来

	// 大小和别的文件一样、但没有能比较的校验值的：多少个，全读一遍最多要读多少。
	Unsure     int   `json:"unsure"`
	UnsureSize int64 `json:"unsure_size"`

	// Known 是读过全文的文件算出来的校验值，大小和修改时间没变时下次不用再读。
	Known map[string]knownHash `json:"known"`
}

type dupGroup struct {
	Size  int64     `json:"size"`
	Files []dupFile `json:"files"`
}

type dupFile struct {
	Path  string `json:"path"`
	MTime int64  `json:"mtime"`
}

type knownHash struct {
	Size   int64             `json:"s"`
	MTime  int64             `json:"t"`
	Hashes map[string]string `json:"h"`
}

func dupsOK(p *dupsReport) bool { return p.V == dupsV }

// calcs 是能自己算的校验值。
var calcs = map[string]func() hash.Hash{"md5": md5.New, "sha1": sha1.New, "sha256": sha256.New}

// dupItem 是一个候选文件。
type dupItem struct {
	path   string
	size   int64
	mtime  int64
	live   bool // 是刚从存储里列出来的（不是索引里的）
	id     string
	hashes map[string]string
	can    bool // 可以读内容来比
}

// dupClass 是已经确定内容一样的几个文件。
type dupClass struct {
	items  []*dupItem
	hashes map[string]string
	edge   string // 开头和结尾的摘要，空表示没有读
	algos  uint   // hashes 里有哪几种算法
	calc   bool   // 其中有自己能算的
	can    bool   // 有能读的
}

// dupSet 是大小一样的一批文件。
type dupSet struct {
	size  int64
	items []*dupItem
	edges map[*dupItem]string
}

// classes 按校验值把文件分成几类：同一种算法的值相同就是同样的内容，能互相接上的合到一起。
func (s *dupSet) classes(names *[]string) []*dupClass {
	parent := make([]int, len(s.items))
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	first := map[string]int{}
	for i, it := range s.items {
		parent[i] = i
		for k, v := range it.hashes {
			if j, ok := first[k+":"+v]; ok {
				parent[find(i)] = find(j)
			} else {
				first[k+":"+v] = i
			}
		}
	}
	byRoot := map[int]*dupClass{}
	var out []*dupClass
	for i, it := range s.items {
		c := byRoot[find(i)]
		if c == nil {
			c = &dupClass{hashes: map[string]string{}}
			byRoot[find(i)] = c
			out = append(out, c)
		}
		c.items = append(c.items, it)
		c.can = c.can || it.can
		c.edge = cmp.Or(c.edge, s.edges[it])
		for k, v := range it.hashes {
			c.hashes[k] = v
			n := slices.Index(*names, k)
			if n < 0 {
				n = len(*names)
				*names = append(*names, k)
			}
			c.algos |= 1 << n
			c.calc = c.calc || calcs[k] != nil
		}
	}
	return out
}

// reader 返回一类里可以读的那个文件；没有时是 nil。
func (c *dupClass) reader() *dupItem {
	for _, it := range c.items {
		if it.can {
			return it
		}
	}
	return nil
}

// dupKind 是一类文件里和“能不能比”有关的部分；种类很少，用它计数就不用两两去比。
type dupKind struct {
	algos     uint
	calc, can bool
}

// unsettled 返回和同组的某一类还分不清是不是一样、而且那一类满足 with 的那些类。
// 有同一种算法的值不同、或者开头结尾不同的，就是分清了。
func unsettled(cs []*dupClass, with func(dupKind) bool) []*dupClass {
	all, byEdge := map[dupKind]int{}, map[string]map[dupKind]int{}
	for _, c := range cs {
		k := dupKind{c.algos, c.calc, c.can}
		all[k]++
		if byEdge[c.edge] == nil {
			byEdge[c.edge] = map[dupKind]int{}
		}
		byEdge[c.edge][k]++
	}
	var out []*dupClass
	for _, c := range cs {
		self := dupKind{c.algos, c.calc, c.can}
		pools := []map[dupKind]int{all}
		if c.edge != "" {
			pools = []map[dupKind]int{byEdge[c.edge], byEdge[""]}
		}
		open := false
		for i, pool := range pools {
			for k, n := range pool {
				if i == 0 && k == self {
					n--
				}
				open = open || n > 0 && k.algos&c.algos == 0 && with(k)
			}
		}
		if open {
			out = append(out, c)
		}
	}
	return out
}

func anyKind(dupKind) bool { return true }

// handleDupsStart 提交查重。同一个目录正在查时返回那个任务。
func (s *Server) handleDupsStart(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
		Read bool   `json:"read"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.scanRoot(r, u, in.Path)
	if err != nil {
		return err
	}
	id := s.runningOn(u, kindDups, g)
	if id == 0 {
		if id, err = s.Tasks.Submit(kindDups, u.ID, access.Strip(u, g), dupsParams{dupsV, g, s.lockedUnder(r, u, g), in.Read}); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]any{"task": id})
}

func (s *Server) runDups(ctx context.Context, h *task.Handle) error {
	var p dupsParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.taskUser(h)
	if err != nil {
		return err
	}
	if !s.Access.CanSee(u, p.Path) {
		return access.ErrDenied
	}
	key := reportKey(kindDups, u.ID, p.Path)
	known := map[string]knownHash{}
	if old := loadReport(s, key, dupsOK); old != nil {
		known = old.Known
	}
	rep := &dupsReport{V: dupsV, Path: p.Path, Skipped: len(p.Skip), Read: p.Read, Groups: []dupGroup{}, Known: map[string]knownHash{}}

	// 一、把目录看一遍，按大小分组。不能下载的文件不比：比出来一样，就等于透露了它的内容。
	bySize := map[int64][]*dupItem{}
	sc := &treeScan{u: u, skip: p.Skip, each: func(it treeItem) error {
		h.AddDone(1, 0)
		if g := it.path(); !it.IsDir && it.Size > 0 && s.Access.Decide(u, g, access.Read) == nil {
			bySize[it.Size] = append(bySize[it.Size], &dupItem{path: g, size: it.Size, mtime: it.MTime, live: it.Live, id: it.ID, hashes: it.Hashes})
		}
		return nil
	}}
	if err := s.scanTree(ctx, sc, p.Path); err != nil {
		return err
	}
	sets, err := s.dupCandidates(ctx, sc, bySize)
	if err != nil {
		return err
	}
	for _, set := range sets {
		for _, it := range set.items {
			it.can = p.Read || s.FS.OnDisk(it.path)
			hs := map[string]string{}
			for k, v := range it.hashes {
				if v != "" {
					hs[k] = strings.ToLower(v)
				}
			}
			if k, ok := known[it.path]; ok && k.Size == it.size && k.MTime == it.mtime {
				for a, v := range k.Hashes {
					hs[a] = cmp.Or(hs[a], v)
				}
				rep.Known[it.path] = k
			}
			it.hashes = hs
		}
	}

	// 二、先比开头和结尾，把大小碰巧一样的排除掉。
	var names []string
	for _, set := range sets {
		for _, c := range unsettled(set.classes(&names), func(k dupKind) bool { return k.can }) {
			it := c.reader()
			if it == nil {
				continue
			}
			if err := s.readEdges(ctx, set, it); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				it.can = false
				sc.failed++
			}
		}
	}

	// 三、还分不清的读全文，把同组里用到的算法一起算出来。
	type job struct {
		it    *dupItem
		algos []string
	}
	var jobs []job
	var bytes int64
	for _, set := range sets {
		cs := set.classes(&names)
		algos := []string{"sha256"}
		for _, c := range cs {
			for k := range c.hashes {
				if calcs[k] != nil && !slices.Contains(algos, k) {
					algos = append(algos, k)
				}
			}
		}
		for _, c := range unsettled(cs, func(k dupKind) bool { return k.can || k.calc }) {
			if it := c.reader(); it != nil {
				jobs = append(jobs, job{it, algos})
				bytes += it.size
			}
		}
	}
	h.SetTotal(-1, bytes)
	for _, j := range jobs {
		hs, err := s.hashFile(ctx, j.it.path, j.algos, func(n int64) { h.AddDone(0, n) })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			sc.failed++
			continue
		}
		for k, v := range hs {
			j.it.hashes[k] = v
		}
		rep.Known[j.it.path] = knownHash{j.it.size, j.it.mtime, j.it.hashes}
	}

	// 四、内容一样的归到一组。
	for _, set := range sets {
		cs := set.classes(&names)
		for _, c := range unsettled(cs, anyKind) {
			rep.Unsure += len(c.items)
			rep.UnsureSize += set.size
		}
		for _, c := range cs {
			if g := s.dupGroupOf(c.items); len(g.Files) > 1 {
				rep.Groups = append(rep.Groups, g)
			}
		}
	}
	slices.SortFunc(rep.Groups, func(a, b dupGroup) int {
		return cmp.Or(cmp.Compare(b.Size*int64(len(b.Files)-1), a.Size*int64(len(a.Files)-1)), cmp.Compare(a.Files[0].Path, b.Files[0].Path))
	})
	n := 0
	for i, g := range rep.Groups {
		if n += len(g.Files); i >= dupsGroups || i > 0 && n > dupsFiles {
			rep.More = len(rep.Groups) - i
			rep.Groups = rep.Groups[:i]
			break
		}
	}
	rep.At, rep.Indexed, rep.Failed = time.Now().Unix(), sc.indexed, sc.failed
	return s.saveReport(key, rep)
}

// dupCandidates 留下大小有重复的。索引里的可能过时、也没有校验值，所以要到它们所在的目录里重新列一次再分组。
func (s *Server) dupCandidates(ctx context.Context, sc *treeScan, bySize map[int64][]*dupItem) ([]*dupSet, error) {
	stale := map[string][]*dupItem{} // 目录 → 要重新核对的
	for size, items := range bySize {
		if len(items) < 2 {
			delete(bySize, size)
			continue
		}
		for _, it := range items {
			if !it.live {
				stale[path.Dir(it.path)] = append(stale[path.Dir(it.path)], it)
			}
		}
	}
	for dir, items := range stale {
		list, err := s.FS.List(ctx, dir, false)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			sc.failed++
		}
		found := map[string]vfs.Item{}
		for _, e := range list {
			found[e.Name] = e
		}
		for _, it := range items {
			e, ok := found[path.Base(it.path)]
			if !ok || e.IsDir {
				it.size = 0
				continue
			}
			it.size, it.mtime, it.id, it.hashes = e.Size, unixOf(e.ModTime), e.ID, e.Hashes
		}
	}
	bySet := map[int64]*dupSet{}
	for _, items := range bySize {
		for _, it := range items {
			if it.size <= 0 {
				continue
			}
			if bySet[it.size] == nil {
				bySet[it.size] = &dupSet{size: it.size, edges: map[*dupItem]string{}}
			}
			bySet[it.size].items = append(bySet[it.size].items, it)
		}
	}
	var out []*dupSet
	for _, set := range bySet {
		if len(set.items) > 1 {
			slices.SortFunc(set.items, func(a, b *dupItem) int { return cmp.Compare(a.path, b.path) })
			out = append(out, set)
		}
	}
	slices.SortFunc(out, func(a, b *dupSet) int { return cmp.Compare(b.size, a.size) })
	return out, nil
}

// readEdges 读一个文件的开头和结尾。小文件这样就读完了，直接得到校验值。
func (s *Server) readEdges(ctx context.Context, set *dupSet, it *dupItem) error {
	if set.size <= 2*dupsEdge {
		hs, err := s.hashFile(ctx, it.path, []string{"md5", "sha1", "sha256"}, func(int64) {})
		for k, v := range hs {
			it.hashes[k] = v
		}
		return err
	}
	rr, _, done, err := s.FS.RangeReaderFor(ctx, it.path)
	if err != nil {
		return err
	}
	defer done()
	sum := sha256.New()
	for _, off := range []int64{0, set.size - dupsEdge} {
		rc, err := rr.ReadRange(ctx, off, dupsEdge)
		if err != nil {
			return err
		}
		n, err := io.Copy(sum, io.LimitReader(rc, dupsEdge))
		rc.Close()
		if err != nil {
			return err
		}
		if n != dupsEdge {
			return io.ErrUnexpectedEOF
		}
	}
	set.edges[it] = hex.EncodeToString(sum.Sum(nil))
	return nil
}

// hashFile 把一个文件从头读到尾，一次算出几种校验值。读到的长度和存储报告的不一样时出错。
func (s *Server) hashFile(ctx context.Context, p string, algos []string, read func(int64)) (map[string]string, error) {
	rc, size, _, err := s.FS.OpenReader(ctx, p)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	sums := map[string]hash.Hash{}
	var out []io.Writer
	for _, a := range algos {
		sums[a] = calcs[a]()
		out = append(out, sums[a])
	}
	w := io.MultiWriter(out...)
	// 缓冲区按文件大小来：查重要读几万个小文件，每个都分配 1 MB 的话时间都花在分配和回收上。大小不知道（-1）时用满的。
	bufSize := int64(1 << 20)
	if size >= 0 {
		bufSize = min(bufSize, max(512, size+1))
	}
	buf := make([]byte, bufSize)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		k, err := rc.Read(buf)
		w.Write(buf[:k])
		n += int64(k)
		read(int64(k))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if size >= 0 && n != size {
		return nil, io.ErrUnexpectedEOF
	}
	hs := map[string]string{}
	for a, h := range sums {
		hs[a] = hex.EncodeToString(h.Sum(nil))
	}
	return hs, nil
}

// dupGroupOf 把内容一样的几个路径做成一组。从两个路径看到的同一个文件（别名、根目录重叠的存储、链接）只留一个：
// 它不占两份空间，删掉“多余的”就全没了。
func (s *Server) dupGroupOf(items []*dupItem) dupGroup {
	g := dupGroup{Size: items[0].size}
	if len(items) < 2 {
		return g
	}
	same := s.FS.SameFiles()
	// 别名里的排到后面，留下的是真正的路径。
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b *dupItem) int { return cmp.Compare(btoi(s.FS.Borrowed(a.path)), btoi(s.FS.Borrowed(b.path))) })
	for _, it := range items {
		if !same.Seen(it.path, it.id) {
			g.Files = append(g.Files, dupFile{it.path, it.mtime})
		}
	}
	slices.SortFunc(g.Files, func(a, b dupFile) int { return cmp.Compare(a.Path, b.Path) })
	return g
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

type dupFileRow struct {
	Path   string         `json:"path"`
	MTime  int64          `json:"mtime"`
	Delete vfs.DeleteMode `json:"delete,omitempty"`
}

type dupGroupRow struct {
	Size  int64        `json:"size"`
	Files []dupFileRow `json:"files"`
}

// handleDups 返回查好的结果。
func (s *Server) handleDups(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.scanRoot(r, u, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	out := map[string]any{"report": nil, "task": s.runningOn(u, kindDups, g)}
	if rep := loadReport(s, reportKey(kindDups, u.ID, g), dupsOK); rep != nil {
		groups := []dupGroupRow{}
		for _, x := range s.dupsShown(r, u, rep) {
			row := dupGroupRow{Size: x.Size}
			for _, f := range x.Files {
				row.Files = append(row.Files, dupFileRow{access.Strip(u, f.Path), f.MTime, s.canDelete(u, f.Path)})
			}
			groups = append(groups, row)
		}
		out["report"] = map[string]any{"path": access.Strip(u, g), "at": rep.At, "indexed": rep.Indexed, "skipped": rep.Skipped, "failed": rep.Failed, "read": rep.Read,
			"unsure": rep.Unsure, "unsure_size": rep.UnsureSize, "more": rep.More, "groups": groups}
	}
	return writeJSON(w, out)
}

// dupsShown 是结果里现在还能给这个请求看的部分：看不见的去掉，剩不到两个的组也去掉。
func (s *Server) dupsShown(r *http.Request, u *auth.User, rep *dupsReport) []dupGroup {
	shows := s.shows(r, u)
	var out []dupGroup
	for _, g := range rep.Groups {
		k := dupGroup{Size: g.Size}
		for _, f := range g.Files {
			if shows(f.Path) && s.Access.Decide(u, f.Path, access.Read) == nil {
				k.Files = append(k.Files, f)
			}
		}
		if len(k.Files) > 1 {
			out = append(out, k)
		}
	}
	return out
}

// handleDupsRemove 删除结果里多余的文件。和普通删除不同的是动手之前要核对：组里至少还有一份留着，
// 它和要删的都还是查重时的样子。统计可能是几天前做的，只看结果就删会把最后一份删掉。
func (s *Server) handleDupsRemove(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path      string   `json:"path"`
		Paths     []string `json:"paths"`
		Permanent bool     `json:"permanent"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > 1000 {
		return badRequest("一次最多删除 1000 项")
	}
	root, err := s.scanRoot(r, u, in.Path)
	if err != nil {
		return err
	}
	rep := loadReport(s, reportKey(kindDups, u.ID, root), dupsOK)
	if rep == nil {
		return badRequest("结果已经过期，请重新查找")
	}
	drop := map[string]bool{}
	for _, p := range in.Paths {
		g, err := s.userPath(u, p, access.Delete)
		if err != nil {
			return err
		}
		if err := s.checkWhole(r, u, g); err != nil {
			return err
		}
		drop[g] = true
	}
	ctx := r.Context()
	// 目录现在的内容，每个目录只重新列一次。
	lists := map[string]map[string]vfs.Item{}
	intact := func(f dupFile, size int64) bool {
		dir := path.Dir(f.Path)
		if lists[dir] == nil {
			lists[dir] = map[string]vfs.Item{}
			items, _ := s.FS.List(ctx, dir, true)
			for _, it := range items {
				lists[dir][it.Name] = it
			}
		}
		it, ok := lists[dir][path.Base(f.Path)]
		return ok && !it.IsDir && it.Size == size && unixOf(it.ModTime) == f.MTime
	}
	failed, trashed := []removeFailure{}, []int64{}
	fail := func(p, msg string) { failed = append(failed, removeFailure{Path: access.Strip(u, p), Error: msg}) }
	e := note(r)
	for _, g := range s.dupsShown(r, u, rep) {
		keep := ""
		for _, f := range g.Files {
			if !drop[f.Path] && keep == "" && intact(f, g.Size) {
				keep = f.Path
			}
		}
		for _, f := range g.Files {
			if !drop[f.Path] {
				continue
			}
			delete(drop, f.Path)
			if keep == "" {
				fail(f.Path, "没有找到要留下的那一份，或者它改过了，这个没有删除")
				continue
			}
			if !intact(f, g.Size) {
				fail(f.Path, "这个文件查找之后改过或者不在了，没有删除")
				continue
			}
			id, err := s.deletePath(ctx, u, f.Path, in.Permanent)
			if err != nil {
				failed = append(failed, failureOf(u, f.Path, err))
				continue
			}
			if !s.FS.SameMount(keep, f.Path) && !s.FS.StillThere(ctx, keep) {
				// 两个存储指着同一个地方（例如本机目录又通过 SMB 挂了一次），这时删的就是要留下的那一份。
				msg := "它和要留下的那一份其实是同一个文件，请到回收站找回"
				if it, err := s.Trash.Get(id); id != 0 && err == nil {
					if _, err := s.Trash.Restore(ctx, it, func(string) error { return nil }); err == nil {
						s.changedTree(f.Path)
						msg = "它和要留下的那一份其实是同一个文件，已经放回原处"
					}
				}
				fail(f.Path, msg)
				keep = ""
				continue
			}
			e.Targets = append(e.Targets, f.Path)
			if id != 0 {
				trashed = append(trashed, id)
			}
		}
	}
	for p := range drop {
		fail(p, "结果里没有这个文件，请重新查找")
	}
	noteDeleted(e, len(trashed))
	s.reportsDeleted(e.Targets)
	return writeJSON(w, map[string]any{"failed": failed, "trashed": trashed})
}

// dupsDeleted 把刚删掉的内容从正在看的查重结果里去掉。
func (s *Server) dupsDeleted(paths []string) {
	for key, old := range openReports[dupsReport](s, kindDups) {
		gone := func(f dupFile) bool {
			return slices.ContainsFunc(paths, func(p string) bool { return inside(f.Path, p) })
		}
		n, changed := *old, false
		n.Groups = []dupGroup{}
		for _, g := range old.Groups {
			if slices.ContainsFunc(g.Files, gone) {
				changed = true
				g.Files = slices.DeleteFunc(slices.Clone(g.Files), gone)
			}
			if len(g.Files) > 1 {
				n.Groups = append(n.Groups, g)
			}
		}
		if changed {
			if err := s.saveReport(key, &n); err != nil {
				s.Log.Warn("更新查重的结果失败", "err", err)
			}
		}
	}
}

// reportsDeleted 在页面上删除内容之后，更新正在看的占用分析和查重结果。
func (s *Server) reportsDeleted(paths []string) {
	if len(paths) == 0 {
		return
	}
	s.usageDeleted(paths)
	s.dupsDeleted(paths)
	s.photosDeleted(paths)
}
