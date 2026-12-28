package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

func (s *Server) ownTask(u *auth.User, r *http.Request) (*task.Task, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	return s.taskOf(u, id)
}

// taskOf 取出 u 能看、能操作的一个任务；别人的、令牌范围外的都当作不存在。
func (s *Server) taskOf(u *auth.User, id int64) (*task.Task, error) {
	t, err := s.Tasks.Get(id)
	if err != nil {
		return nil, err
	}
	if t.CreatorID != u.ID && !u.IsAdmin() || !taskAllowed(u, t) {
		return nil, task.ErrNotFound
	}
	return t, nil
}

// taskAllowed 报告任务涉及的路径是不是都在 API 令牌限定的目录里：标题和失败项里写着文件名。
// 不是令牌、或者令牌能访问用户的全部目录时总是 true。要在 taskView 清掉参数之前调用。
func taskAllowed(u *auth.User, t *task.Task) bool {
	if u.Allows(u.Root) {
		return true
	}
	ps := taskPaths(t)
	return len(ps) > 0 && !slices.ContainsFunc(ps, func(p string) bool { return !u.Allows(p) })
}

// taskPaths 返回任务涉及的全局路径。说不清涉及哪些的（清空回收站、备份整个站点、重建全部索引）返回空，
// 以后新加的任务种类没写在这里时也是空：限定了目录的令牌就看不到它。
func taskPaths(t *task.Task) []string {
	switch t.Kind {
	case transfer.KindCopy, transfer.KindMove:
		p := paramsOf[transfer.CopyParams](t)
		return append(p.Src, p.Dst)
	case transfer.KindRename:
		return []string{paramsOf[transfer.RenameParams](t).Dir}
	case transfer.KindDecompress:
		p := paramsOf[transfer.DecompressParams](t)
		return []string{p.Archive, p.Dst}
	case transfer.KindOffline:
		return []string{paramsOf[transfer.OfflineParams](t).Dst}
	case transfer.KindSync:
		p := paramsOf[transfer.SyncParams](t)
		return []string{p.Src, p.Dst}
	case kindCompress:
		p := paramsOf[compressParams](t)
		return append(p.Src, p.Dst)
	case kindUsage:
		return []string{paramsOf[usageParams](t).Path}
	case kindDups:
		return []string{paramsOf[dupsParams](t).Path}
	case kindHash:
		return []string{paramsOf[hashParams](t).Path}
	case search.KindIndex:
		return paramsOf[search.IndexParams](t).Paths
	}
	return nil
}

func paramsOf[T any](t *task.Task) (p T) {
	json.Unmarshal(t.Params, &p) // 解不开时路径是空的，只有不限目录的令牌才看得到
	return p
}

// noteTask 只记任务的编号和种类：标题里可能有离线下载的完整地址。
func noteTask(r *http.Request, t *task.Task) {
	note(r).Targets, note(r).Detail = []string{"#" + strconv.FormatInt(t.ID, 10)}, t.Kind
}

func taskView(t *task.Task) *task.Task {
	t.Params = nil // 参数里是全局路径，不给前端
	return t
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	creator := u.ID
	if u.IsAdmin() && r.URL.Query().Get("all") == "1" {
		creator = 0
	}
	list, err := s.Tasks.List(creator)
	if err != nil {
		return err
	}
	return writeJSON(w, visibleTasks(u, list))
}

// visibleTasks 去掉令牌范围外的任务，其余的换成给前端看的样子。
func visibleTasks(u *auth.User, list []*task.Task) []*task.Task {
	list = slices.DeleteFunc(list, func(t *task.Task) bool { return !taskAllowed(u, t) })
	for _, t := range list {
		taskView(t)
	}
	return list
}

func (s *Server) handleTask(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	return writeJSON(w, taskView(t))
}

// leftover 把“任务没了，但下载工具里的没删掉”和真的出错分开：前一种已经做完了，只是要告诉用户。
func leftover(err error) (warning string, _ error) {
	var l *task.Leftover
	if errors.As(err, &l) {
		return fmt.Sprintf("下载工具里还有 %d 个没删掉，要自己去那里删，不然会一直占着地方：%v", l.N, l.Err), nil
	}
	return "", err
}

// doneBut 是做完了的回答，有要提醒的就带上。
func doneBut(warning string) map[string]any {
	out := map[string]any{"ok": true}
	if warning != "" {
		out["warning"] = warning
	}
	return out
}

func (s *Server) handleTaskCancel(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	warn, err := leftover(s.Tasks.Cancel(t.ID))
	if err != nil {
		return badRequest(err.Error())
	}
	noteTask(r, t)
	return writeJSON(w, doneBut(warn))
}

func (s *Server) handleTaskPause(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.controlDownload(w, r, u, s.Tasks.Pause)
}

func (s *Server) handleTaskResume(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.controlDownload(w, r, u, s.Tasks.Resume)
}

// 任务暂停期间，用户权限和令牌允许的目录都可能有变化。
func (s *Server) controlDownload(w http.ResponseWriter, r *http.Request, u *auth.User, act func(int64) error) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	dst := paramsOf[transfer.OfflineParams](t).Dst
	if t.Kind != transfer.KindOffline || dst == "" {
		return task.ErrNotFound
	}
	noteTask(r, t)
	if err := s.Access.Decide(u, dst, access.Offline); err != nil {
		return err
	}
	if err := s.Access.Decide(u, dst, access.Write); err != nil {
		return err
	}
	if err := act(t.ID); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, doneBut(""))
}

func (s *Server) handleTaskRetry(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	if err := s.Tasks.Retry(t.ID); err != nil {
		return badRequest(err.Error())
	}
	noteTask(r, t)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleTaskDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	warn, err := leftover(s.Tasks.Delete(t.ID))
	if err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, doneBut(warn))
}

func (s *Server) handleTaskClear(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	creator := u.ID
	if u.IsAdmin() && r.URL.Query().Get("all") == "1" {
		creator = 0
	}
	if u.Allows(u.Root) {
		warn, err := leftover(s.Tasks.ClearFinished(creator))
		if err != nil {
			return err
		}
		return writeJSON(w, doneBut(warn))
	}
	// 令牌限定了目录：只清掉它看得到的那些。
	list, err := s.Tasks.List(creator)
	if err != nil {
		return err
	}
	var ids []int64
	for _, t := range list {
		if (t.State == task.Succeeded || t.State == task.Failed || t.State == task.Canceled) && taskAllowed(u, t) {
			ids = append(ids, t.ID)
		}
	}
	warn, _ := leftover(s.Tasks.Delete(ids...)) // 这期间又被重试了的删不掉，留着就好
	return writeJSON(w, doneBut(warn))
}
