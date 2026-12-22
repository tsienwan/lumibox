package gateway

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"sort"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 占用分析：后台任务把一个目录从头到尾看一遍，算出每个子目录多大、多少个文件，记下最大的 100 个文件。
// 结果缓存在 reportStore 里，页面上写明是什么时候统计的，要新的就重新统计。

// kindUsage 是占用分析的任务类型。
const kindUsage = "usage"

const (
	usageV    = 1
	usageTop  = 100 // 记多少个最大的文件
	usageRows = 500 // 一层最多给页面多少个子目录
)

// usageParams 是任务的参数。
type usageParams struct {
	V     int      `json:"v"`
	Path  string   `json:"path"` // 全局路径
	Skip  []string `json:"skip"` // 提交时没有解锁的目录
	Fresh bool     `json:"fresh"`
}

// usageReport 是一次统计的结果，路径都是全局路径。
type usageReport struct {
	V       int                 `json:"v"`
	Path    string              `json:"path"`
	At      int64               `json:"at"`
	Indexed bool                `json:"indexed"` // 有内容来自搜索索引
	Skipped int                 `json:"skipped"` // 有多少个目录没有解锁，没算进去
	Failed  int                 `json:"failed"`  // 有多少个目录列不出来
	Dirs    map[string]usageDir `json:"dirs"`
	Top     []usageFile         `json:"top"`

	kids map[string][]string // 目录 → 子目录，从大到小
}

// usageDir 是一个目录连同下面全部内容的大小和文件数；Own 是直接放在它里面的文件。
type usageDir struct {
	Size     int64 `json:"s"`
	Files    int64 `json:"f"`
	Own      int64 `json:"o"`
	OwnFiles int64 `json:"n"`
}

type usageFile struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

// sort 排好每个目录的子目录。
func (p *usageReport) sort() {
	p.kids = map[string][]string{}
	for d := range p.Dirs {
		if d != p.Path {
			p.kids[path.Dir(d)] = append(p.kids[path.Dir(d)], d)
		}
	}
	for _, k := range p.kids {
		sort.Slice(k, func(i, j int) bool {
			a, b := p.Dirs[k[i]], p.Dirs[k[j]]
			if a.Size != b.Size {
				return a.Size > b.Size
			}
			return k[i] < k[j]
		})
	}
}

func usageOK(p *usageReport) bool {
	if p.V != usageV {
		return false
	}
	p.sort()
	return true
}

// fileHeap 是按大小排的小顶堆，用来留住最大的若干个文件。
type fileHeap []usageFile

func (h fileHeap) Len() int           { return len(h) }
func (h fileHeap) Less(i, j int) bool { return h[i].Size < h[j].Size }
func (h fileHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *fileHeap) Push(x any)        { *h = append(*h, x.(usageFile)) }
func (h *fileHeap) Pop() any {
	x := (*h)[len(*h)-1]
	*h = (*h)[:len(*h)-1]
	return x
}

// handleUsageStart 提交占用分析。同一个目录正在统计时返回那个任务。
func (s *Server) handleUsageStart(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path  string `json:"path"`
		Fresh bool   `json:"fresh"` // 不用搜索索引，全部重新列一遍
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.scanRoot(r, u, in.Path)
	if err != nil {
		return err
	}
	id := s.runningOn(u, kindUsage, g)
	if id == 0 {
		if id, err = s.Tasks.Submit(kindUsage, u.ID, access.Strip(u, g), usageParams{usageV, g, s.lockedUnder(r, u, g), in.Fresh}); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]any{"task": id})
}

// runningOn 返回这个人对目录 g 正在跑（或排着队）的 kind 任务，没有时是 0。
func (s *Server) runningOn(u *auth.User, kind, g string) int64 {
	list, err := s.Tasks.List(u.ID)
	if err != nil {
		return 0
	}
	for _, t := range list {
		if t.Kind != kind || t.State != task.Waiting && t.State != task.Running {
			continue
		}
		var p struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(t.Params, &p) == nil && p.Path == g {
			return t.ID
		}
	}
	return 0
}

// taskUser 返回创建任务的人；已经不在或被停用时出错。
func (s *Server) taskUser(h *task.Handle) (*auth.User, error) {
	u, err := s.Auth.UserByID(h.CreatorID)
	if err != nil || u.Disabled {
		return nil, errors.New("创建任务的用户已经不存在或被停用")
	}
	return u, nil
}

func (s *Server) runUsage(ctx context.Context, h *task.Handle) error {
	var p usageParams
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
	rep := &usageReport{V: usageV, Path: p.Path, Skipped: len(p.Skip), Dirs: map[string]usageDir{p.Path: {}}, Top: []usageFile{}}
	var top fileHeap
	sc := &treeScan{u: u, skip: p.Skip, fresh: p.Fresh, each: func(it treeItem) error {
		if it.IsDir {
			// 索引里可能先遇到文件、后遇到它的目录，不能把已经加上的清掉。
			rep.Dirs[it.path()] = rep.Dirs[it.path()]
		} else {
			d := rep.Dirs[it.Dir]
			d.Own += it.Size
			d.OwnFiles++
			rep.Dirs[it.Dir] = d
			if len(top) < usageTop {
				heap.Push(&top, usageFile{it.path(), it.Size, it.MTime})
			} else if it.Size > top[0].Size {
				top[0] = usageFile{it.path(), it.Size, it.MTime}
				heap.Fix(&top, 0)
			}
		}
		h.AddDone(1, 0)
		return nil
	}}
	if err := s.scanTree(ctx, sc, p.Path); err != nil {
		return err
	}
	rep.roll()
	for _, f := range top {
		if f.Size > 0 {
			rep.Top = append(rep.Top, f)
		}
	}
	sort.Slice(rep.Top, func(i, j int) bool {
		a, b := rep.Top[i], rep.Top[j]
		return a.Size > b.Size || a.Size == b.Size && a.Path < b.Path
	})
	rep.At, rep.Indexed, rep.Failed = time.Now().Unix(), sc.indexed, sc.failed
	rep.sort()
	return s.saveReport(reportKey(kindUsage, u.ID, p.Path), rep)
}

// roll 把每个目录自己的大小和文件数加到它的所有上级目录上。
func (p *usageReport) roll() {
	// 索引里没有记录的上级目录补上，保证每个目录都接得到根。
	for d := range p.Dirs {
		for up := d; up != p.Path; {
			up = path.Dir(up)
			if _, ok := p.Dirs[up]; ok {
				break
			}
			p.Dirs[up] = usageDir{}
		}
	}
	dirs := make([]string, 0, len(p.Dirs))
	for d := range p.Dirs {
		dirs = append(dirs, d)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs))) // 倒过来：下级总在上级前面
	for _, d := range dirs {
		v := p.Dirs[d]
		v.Size += v.Own
		v.Files += v.OwnFiles
		p.Dirs[d] = v
		if d != p.Path {
			up := p.Dirs[path.Dir(d)]
			up.Size += v.Size
			up.Files += v.Files
			p.Dirs[path.Dir(d)] = up
		}
	}
}

type usageRow struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Files int64  `json:"files"`
}

type usageTopRow struct {
	Path   string         `json:"path"`
	Size   int64          `json:"size"`
	MTime  int64          `json:"mtime"`
	Delete vfs.DeleteMode `json:"delete,omitempty"` // 能删时说明会怎样删，不能删时是空的
}

// handleUsage 返回统计好的结果里 dir 这一层：子目录从大到小，和直接放在这里的文件一共多大。
func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	g, err := s.scanRoot(r, u, q.Get("path"))
	if err != nil {
		return err
	}
	out := map[string]any{"report": nil, "task": s.runningOn(u, kindUsage, g)}
	rep := loadReport(s, reportKey(kindUsage, u.ID, g), usageOK)
	if rep == nil {
		return writeJSON(w, out)
	}
	shows, dir := s.shows(r, u), g
	if q.Get("dir") != "" {
		if dir, err = s.userPath(u, q.Get("dir"), access.List); err != nil {
			return err
		}
		if err := s.checkPassword(r, u, dir); err != nil {
			return err
		}
		if dir != g && (!inside(dir, g) || !shows(dir)) {
			return vfs.ErrNotFound
		}
	}
	d, ok := rep.Dirs[dir]
	if !ok {
		return vfs.ErrNotFound
	}
	rows, more := []usageRow{}, 0
	for _, k := range rep.kids[dir] {
		if !shows(k) {
			continue
		}
		if len(rows) == usageRows {
			more++
			continue
		}
		rows = append(rows, usageRow{path.Base(k), rep.Dirs[k].Size, rep.Dirs[k].Files})
	}
	top := []usageTopRow{}
	for _, f := range rep.Top {
		if inside(f.Path, dir) && shows(f.Path) {
			top = append(top, usageTopRow{access.Strip(u, f.Path), f.Size, f.MTime, s.canDelete(u, f.Path)})
		}
	}
	out["report"] = map[string]any{"path": access.Strip(u, g), "dir": access.Strip(u, dir), "at": rep.At, "indexed": rep.Indexed, "skipped": rep.Skipped, "failed": rep.Failed,
		"size": d.Size, "files": d.Files, "own": d.Own, "own_files": d.OwnFiles, "dirs": rows, "more": more, "top": top}
	return writeJSON(w, out)
}

// canDelete 返回在页面上删除文件 p 会怎样；没有权限或者存储不能写时是空的。
func (s *Server) canDelete(u *auth.User, p string) vfs.DeleteMode {
	if s.Access.Decide(u, p, access.Delete) != nil || !s.FS.Writable(path.Dir(p)) {
		return ""
	}
	return s.FS.DeleteMode(p)
}

// usageDeleted 把刚删掉的内容从正在看的结果里减去，页面上不用为了删几个文件重新统计一遍。
func (s *Server) usageDeleted(paths []string) {
	for key, old := range openReports[usageReport](s, kindUsage) {
		var n *usageReport
		for _, p := range paths {
			if p == old.Path || !inside(p, old.Path) {
				continue
			}
			cur := old
			if n != nil {
				cur = n
			}
			gone, isDir := cur.Dirs[p]
			if !isDir {
				for _, f := range cur.Top {
					if f.Path == p {
						gone = usageDir{Size: f.Size, Files: 1}
					}
				}
			}
			if gone.Files == 0 && !isDir {
				continue // 不在记下来的文件里，不知道有多大
			}
			if n == nil {
				c := *old
				c.Dirs = make(map[string]usageDir, len(old.Dirs))
				for k, v := range old.Dirs {
					c.Dirs[k] = v
				}
				n = &c
			}
			for up := path.Dir(p); ; up = path.Dir(up) {
				v := n.Dirs[up]
				v.Size, v.Files = max(0, v.Size-gone.Size), max(0, v.Files-gone.Files)
				if !isDir && up == path.Dir(p) {
					v.Own, v.OwnFiles = max(0, v.Own-gone.Size), max(0, v.OwnFiles-1)
				}
				n.Dirs[up] = v
				if up == n.Path || up == "/" {
					break
				}
			}
			if isDir {
				for d := range n.Dirs {
					if inside(d, p) {
						delete(n.Dirs, d)
					}
				}
			}
			top := []usageFile{}
			for _, f := range n.Top {
				if !inside(f.Path, p) {
					top = append(top, f)
				}
			}
			n.Top = top
		}
		if n != nil {
			n.sort()
			if err := s.saveReport(key, n); err != nil {
				s.Log.Warn("更新占用分析的结果失败", "err", err)
			}
		}
	}
}
