package gateway

import (
	"net/http"
	"path"
	"strconv"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/versions"
)

// versionFile 找到要看历史版本的文件，并判定权限。旧内容可能正是因为不该让人看见才被改掉的，
// 所以只能读的人看不到历史版本，要能改这个文件（写入）才行；acts 是另外要有的权限。
func (s *Server) versionFile(r *http.Request, u *auth.User, p string, acts ...access.Action) (string, error) {
	g, err := s.userPath(u, p, access.Write)
	if err != nil {
		return "", err
	}
	for _, a := range append(acts, access.Read) {
		if err := s.Access.Decide(u, g, a); err != nil {
			return "", err
		}
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return "", err
	}
	it, err := s.FS.Stat(r.Context(), g)
	if err != nil {
		return "", err
	}
	if it.IsDir {
		return "", badRequest("目录没有历史版本")
	}
	return g, nil
}

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.versionFile(r, u, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	vs, err := s.Versions.List(g)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"items": vs, "remove": s.Access.Decide(u, g, access.Delete) == nil})
}

type versionInput struct {
	Path string `json:"path"`
	ID   int64  `json:"id"`
}

func (s *Server) handleVersionRestore(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in versionInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	// 换回等于覆盖现在的内容，和上传覆盖一样要有删除权限。
	g, err := s.versionFile(r, u, in.Path, access.Delete)
	if err != nil {
		return err
	}
	v, err := s.Versions.Get(g, in.ID)
	if err != nil {
		return err
	}
	if err := s.Versions.Restore(r.Context(), g, v); err != nil {
		return err
	}
	s.changed(g)
	note(r).Targets, note(r).Detail = []string{g}, time.Unix(v.ModTime, 0).UTC().Format(time.RFC3339)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleVersionRemove(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in versionInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.versionFile(r, u, in.Path, access.Delete)
	if err != nil {
		return err
	}
	v, err := s.Versions.Get(g, in.ID)
	if err != nil {
		return err
	}
	if err := s.Versions.Drop(r.Context(), v); err != nil {
		return err
	}
	note(r).Targets = []string{g}
	return writeJSON(w, map[string]bool{"ok": true})
}

// handleVersionFile 下载或预览一个历史版本的内容，都经服务器中转。
func (s *Server) handleVersionFile(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.versionFile(r, u, "/"+r.PathValue("path"))
	if err != nil {
		return err
	}
	id, _ := strconv.ParseInt(r.URL.Query().Get("v"), 10, 64)
	v, err := s.Versions.Get(g, id)
	if err != nil {
		return err
	}
	r = s.carry(r, u, g)
	rr, done, err := s.Versions.Open(r.Context(), v)
	if err != nil {
		return err
	}
	defer done()
	s.serveRange(w, r, path.Base(g), time.Unix(v.ModTime, 0), v.Size, rr, r.URL.Query().Get("download") == "1")
	return nil
}

// handleVersionUsage 报告历史版本占了多少空间，和现在的设置。
func (s *Server) handleVersionUsage(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	use, err := s.Versions.Usage()
	if err != nil {
		return err
	}
	return writeJSON(w, struct {
		settings.Versions
		Storages []versions.Usage `json:"storages"`
	}{s.Settings.Versions(), use})
}
