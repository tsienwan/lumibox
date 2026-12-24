package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/personal"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// 最近：看到一半的、打开过的、新增的。只有本人看得到；每次都现算能不能看，看不到的不列出来。

// record 写一条操作记录；是上传的话，顺便记进本人的“最近新增”。
func (s *Server) record(e activity.Event) {
	s.Activity.Add(e)
	if e.Action == "file.upload" && e.UserID != 0 {
		for _, p := range e.Targets {
			s.added(e.UserID, p, false)
		}
	}
}

func (s *Server) added(uid int64, p string, isDir bool) {
	if err := s.Personal.Record(uid, personal.Added, p, isDir); err != nil {
		s.Log.Error("没能记进最近新增", "err", err)
	}
}

// offlineAdded 在离线下载完成后，把下载到的文件（或装着它们的目录）记进提交的人的“最近新增”。
func (s *Server) offlineAdded(d task.Done) {
	if d.State != task.Succeeded || d.Kind != transfer.KindOffline {
		return
	}
	var p transfer.OfflineParams
	json.Unmarshal(d.Params, &p)
	if d.Result == "" && p.Place == nil {
		return
	}
	// 按规则放好的电影、剧集没有 Result：记它们自己的文件夹，也就是 Dst。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if g := path.Join(p.Dst, d.Result); s.Personal.RecentOn(d.CreatorID) {
		if it, err := s.FS.Stat(ctx, g); err == nil {
			s.added(d.CreatorID, g, it.IsDir)
		}
	}
}

// 一次最多返回多少条。
const (
	maxOpened   = 100
	maxAdded    = 30 // 新增的按目录合成一条，这是条数
	addedNames  = 3  // 合成一条时带上几个名字
	addedWithin = 6 * time.Hour
)

type continueItem struct {
	Path  string  `json:"path"`
	Name  string  `json:"name"`
	Pos   float64 `json:"pos"`   // 视频、音频是秒，分页的文档是页码
	Total float64 `json:"total"` // 0 表示不知道总长
	At    int64   `json:"at"`
}

type recentItem struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	At    int64  `json:"at"`
}

// addedGroup 是差不多同一时间、新增到同一个目录里的几项。
type addedGroup struct {
	Dir   string       `json:"dir"`
	At    int64        `json:"at"`   // 最近的一项是什么时候新增的
	From  int64        `json:"from"` // 最早的一项
	N     int          `json:"n"`
	Items []recentItem `json:"items"` // 最近的几项
}

func (s *Server) handleRecent(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	if !s.Personal.RecentOn(u.ID) {
		return writeJSON(w, map[string]any{"on": false, "continue": []string{}, "opened": []string{}, "added": []string{}})
	}
	see := func(g string) bool {
		state, _ := s.look(r, u, g)
		return state == seeOK
	}
	cont := []continueItem{}
	if err := s.Personal.Continue(u.ID, func(p personal.Progress) bool {
		if see(p.Path) {
			cont = append(cont, continueItem{Path: access.Strip(u, p.Path), Name: path.Base(p.Path), Pos: p.Pos, Total: p.Total, At: p.At})
		}
		return len(cont) < personal.MaxContinue
	}); err != nil {
		return err
	}
	item := func(x personal.Recent) recentItem {
		return recentItem{Path: access.Strip(u, x.Path), Name: path.Base(x.Path), IsDir: x.IsDir, At: x.At / 1000}
	}
	opened, err := s.Personal.Recents(u.ID, personal.Opened)
	if err != nil {
		return err
	}
	seen := []recentItem{}
	for _, x := range opened {
		if len(seen) < maxOpened && see(x.Path) {
			seen = append(seen, item(x))
		}
	}
	added, err := s.Personal.Recents(u.ID, personal.Added)
	if err != nil {
		return err
	}
	groups, latest := []*addedGroup{}, map[string]*addedGroup{}
	for _, x := range added {
		if !see(x.Path) {
			continue
		}
		it := item(x)
		dir := path.Dir(it.Path)
		g := latest[dir]
		if g == nil || g.From-it.At > int64(addedWithin/time.Second) {
			if len(groups) == maxAdded {
				continue
			}
			g = &addedGroup{Dir: dir, At: it.At}
			groups, latest[dir] = append(groups, g), g
		}
		g.From = it.At
		if g.N++; len(g.Items) < addedNames {
			g.Items = append(g.Items, it)
		}
	}
	return writeJSON(w, map[string]any{"on": true, "continue": cont, "opened": seen, "added": groups})
}

// handleOpened 记下在网页上打开了一个文件。
func (s *Server) handleOpened(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.userPath(u, in.Path, access.Read)
	if err != nil {
		return err
	}
	if state, _ := s.look(r, u, g); state != seeOK {
		return access.ErrDenied
	}
	if err := s.Personal.Record(u.ID, personal.Opened, g, false); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// handleRecentRemove 去掉几条：继续看（从头开始）、打开过的，或者某个目录里新增的。
func (s *Server) handleRecentRemove(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Kind  string   `json:"kind"`  // continue、opened、added
		Paths []string `json:"paths"` // 前两种
		// added 是按目录合起来的一条：目录和起止时间
		Dir  string `json:"dir"`
		From int64  `json:"from"`
		At   int64  `json:"at"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) > 100 {
		return badRequest("一次最多 100 项")
	}
	var paths []string
	for _, p := range in.Paths {
		g, err := access.Join(u, p)
		if err != nil {
			return err
		}
		paths = append(paths, g)
	}
	var err error
	switch in.Kind {
	case "continue":
		err = s.Personal.ForgetProgress(u.ID, paths)
	case personal.Opened:
		err = s.Personal.ForgetRecent(u.ID, in.Kind, paths)
	case personal.Added:
		var g string
		if g, err = access.Join(u, in.Dir); err == nil {
			err = s.Personal.ForgetAddedIn(u.ID, g, in.From, in.At)
		}
	default:
		return badRequest("没有这一类记录")
	}
	if err != nil {
		return err
	}
	return s.handleRecent(w, r, u)
}

func (s *Server) handleRecentClear(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	if err := s.Personal.ClearRecent(u.ID); err != nil {
		return err
	}
	return s.handleRecent(w, r, u)
}

func (s *Server) handleRecentSet(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		On bool `json:"on"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.Personal.SetRecent(u.ID, in.On); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"on": in.On})
}
