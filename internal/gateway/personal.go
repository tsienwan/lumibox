package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/personal"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 一个路径现在能不能给这个人看（见 look）。
const (
	seeOK     = "ok"
	seeDenied = "denied" // 没有权限、被隐藏，或者是加密层的密文
	seeLocked = "locked" // 在锁着的加密库或没输过密码的目录里，先去那里解锁
)

// look 判定这次请求能不能看到 g 的名字，规则和列目录一致：授权规则、隐藏规则、目录密码、加密库的锁。
// 搜索、收藏等不经过列目录就露出文件名的地方都用它。锁着时 where 是要去解锁的目录。
func (s *Server) look(r *http.Request, u *auth.User, g string) (state, where string) {
	if !s.Access.CanSee(u, g) || s.FS.InBacking(g) {
		return seeDenied, ""
	}
	if s.checkVault(r, g, false) != nil {
		_, at, _ := s.FS.LockOf(g)
		return seeLocked, at
	}
	if u.IsAdmin() {
		return seeOK, ""
	}
	eff := s.Meta.Resolve(path.Dir(g))
	if eff.Hidden(path.Base(g)) {
		return seeDenied, ""
	}
	if eff.PasswordHash != "" && !s.unlocked(r, eff) {
		return seeLocked, eff.PasswordPath
	}
	return seeOK, ""
}

// moving 让按路径记的东西跟着改名、移动走（见 vfs.Manager.OnMove）：目录密码、拒绝规则这些限制在动文件之前先过去，
// 过不去就不让动；其余的在做完之后再改，改不了只记日志。
func (s *Server) moving(mv follow.Move) (func(follow.Result), error) {
	settle, err := s.carrySettings(mv)
	if err != nil {
		return nil, err
	}
	storage, inner, _ := s.FS.Locate(mv.From)
	log := func(what string, err error) {
		if err != nil {
			s.Log.Error(what+"没能跟着改名、移动", "from", mv.From, "to", mv.To, "err", err)
		}
	}
	return func(r follow.Result) {
		if r != follow.Done {
			if settle != nil {
				settle(r)
			}
			return
		}
		if settle != nil && s.uncovered(storage, mv.From) {
			r = follow.Partly
		}
		if at, now, ok := s.FS.Locate(mv.To); ok && at == storage {
			if inner != now {
				log("回收站里的内容", s.Trash.Moved(storage, inner, now))
			}
		} else if settle != nil {
			// 搬到别的存储去了，从里面删掉的还在原来那边的回收站里：看它们照旧按原来的路径要密码，所以两边都留着。
			if held, err := s.Trash.Holds(storage, inner); held || err != nil {
				r = follow.Partly
			}
		}
		if settle != nil {
			settle(r)
		}
		log("搜索索引", s.Search.Moved(mv.From, mv.To, mv.Stay))
		log("收藏", s.Personal.Moved(mv.From, mv.To, mv.Stay))
		if mv.Renamed() {
			log("分享", s.Shares.Moved(mv))
			log("收文件链接", s.Receive.Moved(mv))
		}
	}, nil
}

// uncovered 报告存储从 p 挪走之后，是不是露出了原来被它盖住的目录：那里的密码和拒绝规则要留着。
func (s *Server) uncovered(storage int64, p string) bool {
	if at, _, ok := s.FS.Locate(p); !ok || at == storage {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	it, err := s.FS.Stat(ctx, p)
	return !errors.Is(err, driver.ErrNotFound) && !it.Virtual
}

// carrySettings 把目录设置和授权规则带到新位置，返回的函数在动完文件之后调用；没有要带的时返回空。
func (s *Server) carrySettings(mv follow.Move) (func(follow.Result), error) {
	metas, err := s.Meta.Carry(mv)
	if errors.Is(err, driver.ErrExists) || errors.Is(err, meta.ErrPasswords) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("没能把目录密码带到新位置，所以没有动它：%w", err)
	}
	settle := func(f func(follow.Result) error, r follow.Result) {
		if f == nil {
			return
		}
		if err := f(r); err != nil { // 两边都还留着限制，不会因此露出来
			s.Log.Error("改名、移动之后没能整理目录设置和授权规则", "from", mv.From, "to", mv.To, "err", err)
		}
	}
	rules, err := s.Access.Carry(mv)
	if err != nil {
		settle(metas, follow.Undone)
		return nil, fmt.Errorf("没能把授权规则带到新位置，所以没有动它：%w", err)
	}
	if metas == nil && rules == nil {
		return nil, nil
	}
	return func(r follow.Result) {
		settle(rules, r)
		settle(metas, r)
	}, nil
}

// ---- 收藏 ----

type favorite struct {
	ID    int64  `json:"id"`
	Path  string `json:"path"` // locked 时是要去解锁的那个目录，不露出里面的名字
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	State string `json:"state"` // ok、missing、denied、locked
}

func (s *Server) favorites(r *http.Request, u *auth.User) ([]favorite, error) {
	fs, err := s.Personal.Favorites(u.ID)
	if err != nil {
		return nil, err
	}
	out := make([]favorite, 0, len(fs))
	for _, f := range fs {
		v := favorite{ID: f.ID, IsDir: f.IsDir}
		state, where := s.look(r, u, f.Path)
		switch v.State = state; state {
		case seeDenied:
			// 别人之后改的名字不能露出来，只显示上一次给本人看到的。
			v.Path = f.Shown
		case seeLocked:
			v.Path, v.IsDir = access.Strip(u, where), true
			if !s.Access.CanSee(u, where) { // 锁设在本人的根目录上面
				v.Path = "/"
			}
		default:
			if v.Path = access.Strip(u, f.Path); v.Path != f.Shown {
				s.Personal.SetShown(f.ID, v.Path)
			}
			if f.Missing {
				v.State = "missing"
			}
		}
		if v.Name = path.Base(v.Path); v.Path == "/" {
			v.Name = ""
		}
		out = append(out, v)
	}
	s.Personal.Check(fs, s.stillThere)
	return out, nil
}

// stillThere 查一个路径还在不在；网盘掉线、报错时 ok 为 false。
func (s *Server) stillThere(p string) (exists, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := s.FS.Stat(ctx, p)
	return err == nil, err == nil || errors.Is(err, vfs.ErrNotFound)
}

func (s *Server) writeFavorites(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	out, err := s.favorites(r, u)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"items": out})
}

func (s *Server) handleFavorites(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.writeFavorites(w, r, u)
}

func (s *Server) handleFavoriteAdd(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Paths []string `json:"paths"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > personal.MaxFavorites {
		return badRequest("一次收藏 1～200 项")
	}
	var add []personal.Favorite
	for _, p := range in.Paths {
		g, err := s.userPath(u, p, access.List)
		if err != nil {
			return err
		}
		shown := access.Strip(u, g)
		if shown == "/" {
			return badRequest("根目录不用收藏")
		}
		if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
			return err
		}
		if state, _ := s.look(r, u, g); state != seeOK {
			return access.ErrDenied
		}
		it, err := s.FS.Stat(r.Context(), g)
		if err != nil {
			return err
		}
		add = append(add, personal.Favorite{Path: g, Shown: shown, IsDir: it.IsDir})
	}
	if err := s.Personal.AddFavorites(u.ID, add); errors.Is(err, personal.ErrTooMany) {
		return badRequest(err.Error())
	} else if err != nil {
		return err
	}
	return s.writeFavorites(w, r, u)
}

type favoriteIDs struct {
	IDs []int64 `json:"ids"`
}

func (s *Server) handleFavoriteRemove(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.editFavorites(w, r, u, s.Personal.RemoveFavorites)
}

func (s *Server) handleFavoriteOrder(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.editFavorites(w, r, u, s.Personal.OrderFavorites)
}

func (s *Server) editFavorites(w http.ResponseWriter, r *http.Request, u *auth.User, f func(int64, []int64) error) error {
	var in favoriteIDs
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.IDs) == 0 || len(in.IDs) > personal.MaxFavorites {
		return badRequest("一次 1～200 项")
	}
	if err := f(u.ID, in.IDs); err != nil {
		return err
	}
	return s.writeFavorites(w, r, u)
}
