package gateway

import (
	"net/http"
	"strconv"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/task"
)

func (s *Server) ownTask(u *auth.User, r *http.Request) (*task.Task, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	t, err := s.Tasks.Get(id)
	if err != nil {
		return nil, err
	}
	if t.CreatorID != u.ID && !u.IsAdmin() {
		return nil, task.ErrNotFound
	}
	return t, nil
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
	for _, t := range list {
		taskView(t)
	}
	return writeJSON(w, list)
}

func (s *Server) handleTask(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	return writeJSON(w, taskView(t))
}

func (s *Server) handleTaskCancel(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	t, err := s.ownTask(u, r)
	if err != nil {
		return err
	}
	if err := s.Tasks.Cancel(t.ID); err != nil {
		return badRequest(err.Error())
	}
	noteTask(r, t)
	return writeJSON(w, map[string]bool{"ok": true})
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
	if err := s.Tasks.Delete(t.ID); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleTaskClear(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	creator := u.ID
	if u.IsAdmin() && r.URL.Query().Get("all") == "1" {
		creator = 0
	}
	if err := s.Tasks.ClearFinished(creator); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}
