package gateway

import (
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// ---- 搜索 ----

type searchHit struct {
	search.Hit
	Sign  string `json:"sign,omitempty"`  // 能读的文件带上，拼成 /d/<路径>?<sign> 直接打开
	Mount bool   `json:"mount,omitempty"` // 存储的挂载点，不能改名、移动、删除
}

// hitDir 是结果所在的一个目录里能做什么，页面据此显示右键菜单（和列目录返回的一样）。
type hitDir struct {
	Write  bool            `json:"write"`
	Perms  []access.Action `json:"perms"`
	Delete vfs.DeleteMode  `json:"delete"`
}

const maxHits = 300

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	v := r.URL.Query()
	scope, err := s.userPath(u, v.Get("scope"), access.List)
	if err != nil {
		return err
	}
	q := search.Query{Text: v.Get("q"), Scope: scope, Sort: v.Get("sort"), Limit: maxHits}
	if t := v.Get("type"); t != "" {
		q.Kinds = strings.Split(t, ",")
	}
	for name, dst := range map[string]*int64{"min": &q.MinSize, "max": &q.MaxSize, "after": &q.After, "before": &q.Before} {
		if t := v.Get(name); t != "" {
			if *dst, err = strconv.ParseInt(t, 10, 64); err != nil {
				return badRequest(search.ErrBadQuery.Error())
			}
		}
	}
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		q.Limit = min(n, maxHits)
	}
	found, more, err := s.Search.Find(r.Context(), q, func(p string) bool {
		state, _ := s.look(r, u, p)
		return state == seeOK
	})
	if errors.Is(err, search.ErrNoQuery) || errors.Is(err, search.ErrBadQuery) {
		return badRequest(err.Error())
	} else if err != nil {
		return err
	}
	hits, dirs, ttl := make([]searchHit, 0, len(found)), map[string]hitDir{}, s.linkTTL()
	for _, h := range found {
		g, dir := h.Path, path.Dir(h.Path)
		x := searchHit{Hit: h, Mount: h.IsDir && !s.FS.SameMount(dir, h.Path)}
		x.Path = access.Strip(u, g)
		if !h.IsDir && s.Access.Decide(u, g, access.Read) == nil {
			x.Sign = s.Signer.Query(g, subjectOf(u), ttl)
		}
		if shown := path.Dir(x.Path); dirs[shown].Perms == nil {
			dirs[shown] = hitDir{Write: s.writable(u, dir), Perms: s.permsAt(u, dir), Delete: s.FS.ChildDeleteMode(dir)}
		}
		hits = append(hits, x)
	}
	return writeJSONz(w, r, map[string]any{"hits": hits, "more": more, "dirs": dirs, "trash_days": s.Settings.Trash().Days, "indexed": s.Search.Count()})
}
