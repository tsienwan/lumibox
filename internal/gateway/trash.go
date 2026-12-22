package gateway

import (
	"context"
	"errors"
	"net/http"
	"path"
	"strconv"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/trash"
)

// kindTrash 是清空回收站的任务类型。
const kindTrash = "trash"

// trashPage 是回收站一次返回的条数。
const trashPage = 100

type trashItem struct {
	ID        int64  `json:"id"`
	Path      string `json:"path"` // 原来的位置（用户看到的路径）
	Name      string `json:"name"`
	IsDir     bool   `json:"is_dir"`
	Size      int64  `json:"size"` // 目录是 -1（不统计）
	MTime     int64  `json:"mtime"`
	DeletedAt int64  `json:"deleted_at"`
	By        string `json:"by,omitempty"` // 谁删的，只给管理员
	Lost      bool   `json:"lost,omitempty"`
}

// deletePath 按用户的意思删除一项：能放回收站的放进回收站，返回回收站里的编号（没进回收站是 0）。
func (s *Server) deletePath(ctx context.Context, u *auth.User, g string, permanent bool) (int64, error) {
	id, err := s.Trash.Delete(ctx, g, u.ID, permanent)
	if err == nil {
		s.changed(g)
		s.Personal.Gone(g)
	}
	return id, err
}

// trashAccess 判定用户能不能看到、能不能动回收站里的一项：按它原来的路径算，和它没删时一样——
// 要在自己的根目录里、看得见、有删除权限；被隐藏的不给看；在设了密码的目录或锁着的加密库里的，先去那里解锁（locked）。
func (s *Server) trashAccess(r *http.Request, u *auth.User, it trash.Item) (ok, locked bool) {
	if s.Access.Decide(u, it.Path, access.Delete) != nil || !s.Access.CanSee(u, it.Path) {
		return false, false
	}
	if u.IsAdmin() {
		return true, s.checkVault(r, it.Path, false) != nil
	}
	if it.Lost || s.Meta.Resolve(path.Dir(it.Path)).Hidden(it.Name) {
		return false, false
	}
	if s.checkVault(r, it.Path, false) != nil || s.checkTree(r, u, it.Path) != nil {
		return true, true
	}
	return true, false
}

func (s *Server) handleTrash(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	out, locked, next := []trashItem{}, false, int64(0)
	names := map[int64]string{}
	// 一次多取一些再按权限过滤，直到凑够一页。
	for next == 0 {
		its, err := s.Trash.List(before, q.Get("q"), 500)
		if err != nil {
			return err
		}
		if len(its) == 0 {
			break
		}
		for _, it := range its {
			before = it.ID
			ok, lock := s.trashAccess(r, u, it)
			if !ok {
				continue
			}
			if lock {
				locked = true
				continue
			}
			if len(out) == trashPage {
				next = out[len(out)-1].ID
				break
			}
			ti := trashItem{ID: it.ID, Path: access.Strip(u, it.Path), Name: it.Name, IsDir: it.IsDir, Size: it.Size, MTime: it.ModTime, DeletedAt: it.DeletedAt, Lost: it.Lost}
			if u.IsAdmin() && it.UserID > 0 {
				if _, seen := names[it.UserID]; !seen {
					if o, err := s.Auth.UserByID(it.UserID); err == nil {
						names[it.UserID] = o.Name
					}
				}
				ti.By = names[it.UserID]
			}
			out = append(out, ti)
		}
	}
	return writeJSON(w, map[string]any{"items": out, "next": next, "locked": locked, "days": s.Settings.Trash().Days})
}

type trashFailure struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Error string `json:"error"`
}

// trashEach 对一批编号逐个执行 f。看不到的当作不存在；下面有单独限制的子目录时，和整个删除、移动目录一样不许动。
func (s *Server) trashEach(r *http.Request, u *auth.User, ids []int64, f func(trash.Item) error) ([]trashFailure, error) {
	if len(ids) == 0 || len(ids) > 1000 {
		return nil, badRequest("一次选 1～1000 项")
	}
	failed := []trashFailure{}
	for _, id := range ids {
		it, err := s.Trash.Get(id)
		if err == nil {
			ok, locked := s.trashAccess(r, u, it)
			switch {
			case !ok:
				it.Name, err = "", trash.ErrNotFound
			case locked:
				err = errPasswordRequired
			case !s.Access.Uniform(u, it.Path):
				err = errSubtreeRules
			default:
				err = f(it)
			}
		}
		if err != nil {
			failed = append(failed, trashFailure{id, it.Name, err.Error()})
		}
	}
	return failed, nil
}

type trashIDs struct {
	IDs []int64 `json:"ids"`
}

func (s *Server) handleTrashRestore(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in trashIDs
	if err := readJSON(r, &in); err != nil {
		return err
	}
	restored := []string{}
	failed, err := s.trashEach(r, u, in.IDs, func(it trash.Item) error {
		// 放回去等于在原来的位置新建，要有写入权限。
		dst, err := s.Trash.Restore(r.Context(), it, func(p string) error { return s.Access.Decide(u, p, access.Write) })
		if err != nil {
			return err
		}
		restored = append(restored, access.Strip(u, dst))
		note(r).Targets = append(note(r).Targets, dst)
		s.changedTree(dst)
		s.Personal.Back(dst)
		return nil
	})
	if err != nil {
		return err
	}
	note(r).Skip = len(restored) == 0
	return writeJSON(w, map[string]any{"restored": restored, "failed": failed})
}

func (s *Server) handleTrashPurge(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in trashIDs
	if err := readJSON(r, &in); err != nil {
		return err
	}
	e := note(r)
	failed, err := s.trashEach(r, u, in.IDs, func(it trash.Item) error {
		err := s.Trash.Purge(r.Context(), it)
		if err == nil {
			e.Targets = append(e.Targets, it.Path)
		}
		return err
	})
	if err != nil {
		return err
	}
	e.Skip = len(e.Targets) == 0
	return writeJSON(w, map[string]any{"failed": failed})
}

// handleTrashEmpty 清空：把这个人现在看得到的全部彻底删除，放在后台任务里做。
func (s *Server) handleTrashEmpty(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ids := []int64{}
	for before := int64(0); ; {
		its, err := s.Trash.List(before, "", 1000)
		if err != nil {
			return err
		}
		if len(its) == 0 {
			break
		}
		for _, it := range its {
			before = it.ID
			if ok, locked := s.trashAccess(r, u, it); ok && !locked && s.Access.Uniform(u, it.Path) {
				ids = append(ids, it.ID)
			}
		}
	}
	if len(ids) == 0 {
		return badRequest("回收站是空的")
	}
	note(r).N = len(ids)
	id, err := s.Tasks.Submit(kindTrash, u.ID, "清空回收站", trashIDs{ids})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"task": id})
}

// runEmptyTrash 执行清空任务：每一项都按创建者现在的权限重新判定。
func (s *Server) runEmptyTrash(ctx context.Context, h *task.Handle) error {
	var p trashIDs
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.Auth.UserByID(h.CreatorID)
	if err != nil || u.Disabled {
		return errors.New("创建任务的用户已经不存在或被停用")
	}
	h.SetTotal(int64(len(p.IDs)), -1)
	done, _ := strconv.Atoi(h.Checkpoint())
	for i := done; i < len(p.IDs); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		it, err := s.Trash.Get(p.IDs[i])
		if err == nil {
			if err = s.Access.Decide(u, it.Path, access.Delete); err == nil && !s.Access.Uniform(u, it.Path) {
				err = errSubtreeRules
			}
			if err == nil {
				err = s.Trash.Purge(ctx, it)
			}
		}
		if err != nil && !errors.Is(err, trash.ErrNotFound) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			h.Fail(it.Path, err)
		}
		h.AddDone(1, 0)
		if i%20 == 19 {
			h.SaveCheckpoint(strconv.Itoa(i + 1))
		}
	}
	return nil
}
