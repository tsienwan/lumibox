package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/schedule"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// ---- 定时备份 ----

// kindBackup 是把备份存到某个存储的任务。
const kindBackup = "backup"

// backupParams 是定时备份的参数。口令在凭据库里，名字由 backupSecret 给出。
type backupParams struct {
	V        int    `json:"v"`
	Schedule int64  `json:"schedule"`
	Dst      string `json:"dst"`
	Keep     int    `json:"keep"` // 留最近几份
}

// backupState 记着这个定时任务存过哪些备份：清理旧的时只动自己存的，别的程序放在同一个目录里的不碰。
type backupState struct {
	Files []string `json:"files"` // 从旧到新
}

func backupSecret(id int64) string { return fmt.Sprintf("schedule/%d/passphrase", id) }

// backupTmp 是做备份时放临时文件的目录，启动时清空。
func (s *Server) backupTmp() string { return filepath.Join(s.cfg.DataDir, "tmp-backup") }

func (s *Server) runBackup(ctx context.Context, h *task.Handle) error {
	var p backupParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.scheduleOwner(h.CreatorID)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Dst, access.Write); err != nil {
		return err
	}
	pass, err := s.Secrets.Get(backupSecret(p.Schedule))
	if err != nil {
		return errors.New("备份口令已经不在了")
	}
	if err := os.MkdirAll(s.backupTmp(), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.backupTmp(), "*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := backup.Write(tmp, s.DB, s.Secrets, string(pass), s.cfg.Version, s.backupTmp()); err != nil {
		return err
	}
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h.SetTotal(1, size)
	name := "lumibox-backup-" + time.Now().UTC().Format("20060102-150405") + "Z.zip"
	add := h.Bytes()
	if _, err := s.FS.Put(ctx, p.Dst, driver.Upload{Name: name, Size: size, ModTime: time.Now(), Reader: progress{tmp, add}}); err != nil {
		return fmt.Errorf("备份没有存进去：%w", err)
	}
	h.AddDone(1, 0)
	h.SetResult(name)
	s.changed(path.Join(p.Dst, name))

	var st backupState
	s.Schedule.State(p.Schedule, &st)
	st.Files = append(st.Files, path.Join(p.Dst, name))
	for len(st.Files) > p.Keep {
		old := st.Files[0]
		if err := s.FS.Remove(ctx, old); err != nil && !errors.Is(err, driver.ErrNotFound) {
			h.Fail(old, fmt.Errorf("新的已经存好，但旧的没有删掉：%w", err))
			break
		}
		s.changed(old)
		st.Files = st.Files[1:]
	}
	return s.Schedule.SetState(p.Schedule, st)
}

// progress 边读边报进度。
type progress struct {
	r   io.Reader
	add func(int64)
}

func (p progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.add(int64(n))
	return n, err
}

// ---- 到点提交 ----

// scheduleOwner 返回定时任务的主人；不再是能用的管理员就不跑。
func (s *Server) scheduleOwner(id int64) (*auth.User, error) {
	u, err := s.Auth.UserByID(id)
	if err != nil || u.Disabled || !u.IsAdmin() {
		return nil, errors.New("保存它的管理员已经停用或不再是管理员，重新保存一次就能接着用")
	}
	return u, nil
}

func (s *Server) startSchedule(sc schedule.Schedule) (int64, error) {
	if _, err := s.scheduleOwner(sc.CreatedBy); err != nil {
		return 0, err
	}
	var params any
	switch sc.Kind {
	case search.KindIndex:
		var p search.IndexParams
		json.Unmarshal(sc.Params, &p)
		params = p
	case kindBackup:
		var p backupParams
		json.Unmarshal(sc.Params, &p)
		p.Schedule = sc.ID
		params = p
	case transfer.KindSync:
		var p transfer.SyncParams
		json.Unmarshal(sc.Params, &p)
		p.Schedule = sc.ID
		params = p
	default:
		return 0, errors.New("不认识的任务类型")
	}
	return s.Tasks.Submit(sc.Kind, sc.CreatedBy, scheduleTitle(sc), params)
}

func scheduleTitle(sc schedule.Schedule) string {
	var p struct {
		Paths    []string
		Src, Dst string
	}
	json.Unmarshal(sc.Params, &p)
	switch sc.Kind {
	case kindBackup:
		return "备份到 " + p.Dst
	case transfer.KindSync:
		return "同步 " + p.Src + " → " + p.Dst
	}
	return "建立搜索索引"
}

func (s *Server) syncer() transfer.Syncer {
	return transfer.Syncer{DB: s.DB,
		Remove: func(ctx context.Context, u *auth.User, p string) error {
			_, err := s.deletePath(ctx, u, p, false)
			return err
		},
		Removed: func(u *auth.User, paths []string) {
			e := activity.Event{Via: activity.ViaSystem, Action: "file.trash", Targets: paths, Detail: transfer.KindSync}
			by(&e, u)
			s.Activity.Add(e)
		}}
}

// ---- 接口 ----

func (s *Server) handleSchedules(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	list, err := s.Schedule.List()
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"items": list})
}

func scheduleID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, scheduleErr(schedule.ErrNotFound)
	}
	return id, nil
}

func scheduleErr(err error) error {
	switch {
	case errors.Is(err, schedule.ErrNotFound):
		return &apiError{http.StatusNotFound, "not_found", err.Error()}
	case errors.Is(err, schedule.ErrBusy):
		return &apiError{http.StatusConflict, "busy", err.Error()}
	}
	return badRequest(err.Error())
}

func (s *Server) handleSaveSchedule(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Kind       string          `json:"kind"`
		When       schedule.When   `json:"when"`
		Params     json.RawMessage `json:"params"`
		Enabled    bool            `json:"enabled"`
		Passphrase string          `json:"passphrase"` // 备份口令，为空表示不改
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	sc := schedule.Schedule{Kind: in.Kind, When: in.When, Enabled: in.Enabled, CreatedBy: u.ID}
	var old schedule.Schedule
	if r.PathValue("id") != "" {
		id, err := scheduleID(r)
		if err != nil {
			return err
		}
		if old, err = s.Schedule.Get(id); err != nil {
			return scheduleErr(err)
		}
		if old.Kind != in.Kind {
			return badRequest("不能换成别的任务，请新建一个")
		}
		sc.ID = id
	}
	params, err := s.scheduleParams(r, u, in.Kind, in.Params)
	if err != nil {
		return err
	}
	if in.Kind == kindBackup {
		if in.Passphrase == "" && (old.ID == 0 || !s.Secrets.Has(backupSecret(old.ID))) {
			return badRequest("请填写备份口令")
		}
		if in.Passphrase != "" && len([]rune(in.Passphrase)) < 8 {
			return badRequest("备份口令至少要 8 个字符")
		}
	}
	sc.Params, _ = json.Marshal(params)
	if sc.ID, err = s.Schedule.Save(sc); err != nil {
		return scheduleErr(err)
	}
	if in.Passphrase != "" && in.Kind == kindBackup {
		if err := s.Secrets.Put(backupSecret(sc.ID), []byte(in.Passphrase)); err != nil {
			return err
		}
	}
	s.resetSchedule(old, sc)
	e := note(r)
	e.Targets, e.Detail = []string{scheduleTitle(sc)}, map[bool]string{true: "enabled", false: "disabled"}[sc.Enabled]
	return s.handleSchedules(w, r, nil)
}

// resetSchedule 在换了目录之后忘掉针对原来目录的记录：以前存的备份留在原处不再清理，同步重新比较。
func (s *Server) resetSchedule(old, now schedule.Schedule) {
	type dirs struct{ Src, Dst string }
	var a, b dirs
	json.Unmarshal(old.Params, &a)
	json.Unmarshal(now.Params, &b)
	if old.ID == 0 || a == b {
		return
	}
	switch now.Kind {
	case kindBackup:
		s.Schedule.SetState(now.ID, backupState{})
	case transfer.KindSync:
		s.DB.Exec(`DELETE FROM sync_files WHERE schedule_id = ?`, now.ID)
	}
}

// scheduleParams 检查并规整参数。目录按保存的人检查权限和加密库的锁；到点时再按他当时的权限判定一次。
func (s *Server) scheduleParams(r *http.Request, u *auth.User, kind string, raw json.RawMessage) (any, error) {
	var in struct {
		Paths     []string `json:"paths"`
		Ignore    []string `json:"ignore"`
		Src       string   `json:"src"`
		Dst       string   `json:"dst"`
		Keep      int      `json:"keep"`
		Mirror    bool     `json:"mirror"`
		MaxDelete int      `json:"max_delete"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, badRequest("请求内容不对")
	}
	dir := func(p string, act access.Action) (string, error) {
		if !strings.HasPrefix(p, "/") {
			return "", badRequest("请选择目录")
		}
		g, err := s.userPath(u, p, act)
		if err != nil {
			return "", err
		}
		if err := s.checkPassword(r, u, g); err != nil {
			return "", err
		}
		it, err := s.FS.Stat(r.Context(), g)
		if err != nil {
			return "", err
		}
		if !it.IsDir {
			return "", badRequest("请选择目录")
		}
		return g, nil
	}
	var err error
	switch kind {
	case search.KindIndex:
		clean := func(l []string) []string {
			out := []string{}
			for _, p := range l {
				if p = strings.TrimSpace(p); strings.HasPrefix(p, "/") && !slices.Contains(out, vfs.Clean(p)) {
					out = append(out, vfs.Clean(p))
				}
			}
			return out
		}
		p := search.IndexParams{V: 1, Paths: clean(in.Paths), Ignore: clean(in.Ignore)}
		if len(p.Paths) == 0 {
			p.Paths = []string{"/"}
		}
		return p, nil
	case kindBackup:
		p := backupParams{V: 1, Keep: in.Keep}
		if in.Keep < 1 || in.Keep > 365 {
			return nil, badRequest("要留的份数在 1 到 365 之间")
		}
		if p.Dst, err = dir(in.Dst, access.Write); err != nil {
			return nil, err
		}
		return p, nil
	case transfer.KindSync:
		p := transfer.SyncParams{V: 1, Mirror: in.Mirror}
		if p.Src, err = dir(in.Src, access.Copy); err != nil {
			return nil, err
		}
		if p.Dst, err = dir(in.Dst, access.Write); err != nil {
			return nil, err
		}
		a, b := strings.TrimSuffix(p.Src, "/")+"/", strings.TrimSuffix(p.Dst, "/")+"/"
		if strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
			return nil, badRequest("源和目标不能是同一个目录，也不能一个在另一个里面")
		}
		if in.Mirror {
			if in.MaxDelete < 1 || in.MaxDelete > 100000 {
				return nil, badRequest("一次最多删几个要在 1 到 100000 之间")
			}
			if s.FS.ChildDeleteMode(p.Dst) == vfs.DeleteForever {
				return nil, badRequest("目标存储没有开回收站，删掉就找不回来，不能选“也删掉源里没有的”")
			}
			p.MaxDelete = in.MaxDelete
		}
		return p, nil
	}
	return nil, badRequest("不认识的任务类型")
}

func (s *Server) handleDeleteSchedule(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := scheduleID(r)
	if err != nil {
		return err
	}
	sc, err := s.Schedule.Get(id)
	if err == nil {
		err = s.Schedule.Delete(id)
	}
	if err != nil {
		return scheduleErr(err)
	}
	s.Secrets.Delete(backupSecret(id))
	note(r).Targets = []string{scheduleTitle(sc)}
	return s.handleSchedules(w, r, nil)
}

func (s *Server) handleRunSchedule(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := scheduleID(r)
	if err != nil {
		return err
	}
	sc, err := s.Schedule.Get(id)
	if err == nil {
		_, err = s.Schedule.RunNow(id)
	}
	if err != nil {
		return scheduleErr(err)
	}
	note(r).Targets = []string{scheduleTitle(sc)}
	return s.handleSchedules(w, r, nil)
}
