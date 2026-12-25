package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// ---- 用户和组 ----

func (s *Server) handleUsers(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	list, err := s.Auth.ListUsers()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) handleUserSave(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var id int64
	if r.PathValue("id") != "" {
		var err error
		if id, err = pathID(r); err != nil {
			return err
		}
	}
	var in auth.UserInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	saved, err := s.Auth.SaveUser(u, id, in)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{saved.Name}
	if id != 0 && in.Password != "" {
		note(r).Detail = "password"
	}
	s.Access.Reload()
	return writeJSON(w, saved)
}

func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if gone, err := s.Auth.UserByID(id); err == nil {
		note(r).Targets = []string{gone.Name}
	}
	if err := s.Auth.DeleteUser(u, id); err != nil {
		return badRequest(err.Error())
	}
	s.Access.Reload()
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleGroups(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	list, err := s.Auth.ListGroups()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) handleGroupSave(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var id int64
	if r.PathValue("id") != "" {
		var err error
		if id, err = pathID(r); err != nil {
			return err
		}
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.Auth.SaveGroup(id, in.Name)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{g.Name}
	return writeJSON(w, g)
}

func (s *Server) handleGroupDelete(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	groups, _ := s.Auth.ListGroups()
	for _, g := range groups {
		if g.ID == id {
			note(r).Targets = []string{g.Name}
		}
	}
	if err := s.Auth.DeleteGroup(id); err != nil {
		return badRequest(err.Error())
	}
	s.Access.Reload()
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 授权规则 ----

func (s *Server) handleRules(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	list := s.Access.Rules()
	if list == nil {
		list = []access.Rule{}
	}
	return writeJSON(w, list)
}

func (s *Server) handleRuleSave(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in access.Rule
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.ID = 0
	if r.PathValue("id") != "" {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		in.ID = id
	}
	rule, err := s.Access.SaveRule(in)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets, note(r).Detail = []string{rule.Path}, rule.Effect
	return writeJSON(w, rule)
}

func (s *Server) handleRuleDelete(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	for _, x := range s.Access.Rules() {
		if x.ID == id {
			note(r).Targets, note(r).Detail = []string{x.Path}, x.Effect
		}
	}
	if err := s.Access.DeleteRule(id); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleActions(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	return writeJSON(w, access.AllActions)
}

// ---- 元信息 ----

func (s *Server) handleMetas(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	return writeJSON(w, s.Meta.List())
}

func (s *Server) handleMetaSave(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in meta.Meta
	if err := readJSON(r, &in); err != nil {
		return err
	}
	note(r).Targets = []string{vfs.Clean(in.Path)}
	if err := s.Meta.Save(in, s.Auth.Hasher(r.Context(), u.ID)); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleMetaDelete(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	note(r).Targets = []string{vfs.Clean(r.URL.Query().Get("path"))}
	if err := s.Meta.Delete(r.URL.Query().Get("path")); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 存储 ----

func (s *Server) handleDrivers(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	return writeJSON(w, vfs.Drivers())
}

func (s *Server) handleStorages(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	list, err := s.FS.ListStorages()
	if err != nil {
		return err
	}
	if list == nil {
		list = []vfs.StorageView{}
	}
	return writeJSON(w, list)
}

// storageInput 是新建、修改存储时提交的内容。
type storageInput struct {
	vfs.StorageInput
	CreateDir bool `json:"create_dir"` // 管理员确认了：要用的本机目录还不存在时替他建好
}

// prepareStorage 在保存之前看存储要用的本机目录在不在（见 driver.Preparer）。id 是要修改的存储，新建时为 0。
// 停用着的不挂载，不用看。
func (s *Server) prepareStorage(in storageInput, id int64) error {
	list, err := s.FS.ListStorages()
	if err != nil {
		return err
	}
	slug := in.Driver
	if id != 0 {
		i := slices.IndexFunc(list, func(v vfs.StorageView) bool { return v.ID == id })
		if i < 0 {
			return nil // 由 UpdateStorage 报
		}
		slug = list[i].Driver
	}
	info, ok := driver.Lookup(slug)
	if !ok || in.Disabled {
		return nil
	}
	p, ok := info.New().(driver.Preparer)
	if !ok {
		return nil
	}
	var used []map[string]any
	for _, v := range list {
		if v.Driver == slug {
			used = append(used, v.Config)
		}
	}
	err = p.Prepare(in.Config, used, in.CreateDir)
	var miss *driver.MissingDirError
	switch {
	case errors.As(err, &miss):
		return &apiError{http.StatusConflict, "dir_missing", err.Error()}
	case err != nil:
		return badRequest(err.Error())
	}
	return nil
}

func (s *Server) handleCreateStorage(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in storageInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.prepareStorage(in, 0); err != nil {
		return err
	}
	v, err := s.FS.CreateStorage(r.Context(), in.StorageInput)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{v.MountPath}
	s.Access.Reload() // 挂载路径和限定的组参与授权判定
	return writeJSON(w, v)
}

func (s *Server) handleUpdateStorage(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in storageInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.prepareStorage(in, id); err != nil {
		return err
	}
	v, err := s.FS.UpdateStorage(r.Context(), id, in.StorageInput)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{v.MountPath}
	s.Access.Reload() // 挂载路径和限定的组参与授权判定
	return writeJSON(w, v)
}

func (s *Server) handleDeleteStorage(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	list, _ := s.FS.ListStorages()
	for _, v := range list {
		if v.ID == id {
			note(r).Targets = []string{v.MountPath}
		}
	}
	if err := s.FS.DeleteStorage(r.Context(), id); err != nil {
		return badRequest(err.Error())
	}
	s.Access.Reload()
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 设置分区 ----

func (s *Server) handleGetSection(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	switch r.PathValue("section") {
	case "site":
		return writeJSON(w, s.Settings.Site())
	case "guest":
		return writeJSON(w, s.Settings.Guest())
	case "links":
		return writeJSON(w, s.Settings.Links())
	case "tasks":
		return writeJSON(w, s.Settings.Tasks())
	case "index":
		return writeJSON(w, s.Settings.Index())
	case "login":
		return writeJSON(w, s.Settings.Login())
	case "trash":
		return writeJSON(w, s.Settings.Trash())
	case "activity":
		return writeJSON(w, s.Settings.Activity())
	case "versions":
		return writeJSON(w, s.Settings.Versions())
	case "limits":
		return writeJSON(w, s.Settings.Limits())
	case "traffic":
		return writeJSON(w, s.Settings.Traffic())
	}
	return &apiError{http.StatusNotFound, "not_found", "没有这个设置分区"}
}

// OnTasksChanged 在任务并发设置变化后调用（由组装处注入）。
var OnTasksChanged func(settings.Tasks)

func (s *Server) handleSetSection(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var err error
	switch r.PathValue("section") {
	case "site":
		var v settings.Site
		if err = readJSON(r, &v); err == nil {
			err = s.Settings.SetSite(v)
		}
	case "guest":
		var v settings.Guest
		if err = readJSON(r, &v); err == nil {
			err = s.Settings.SetGuest(v)
		}
	case "links":
		var v settings.Links
		if err = readJSON(r, &v); err == nil {
			err = s.Settings.SetLinks(v)
		}
	case "tasks":
		var v settings.Tasks
		if err = readJSON(r, &v); err == nil {
			if err = s.Settings.SetTasks(v); err == nil && OnTasksChanged != nil {
				OnTasksChanged(v)
			}
		}
	case "index":
		var v settings.Index
		if err = readJSON(r, &v); err == nil {
			err = s.Settings.SetIndex(v)
		}
	case "trash":
		var v settings.Trash
		if err = readJSON(r, &v); err == nil {
			err = s.Settings.SetTrash(v)
		}
	case "activity":
		var v settings.Activity
		if err = readJSON(r, &v); err == nil {
			err = s.Settings.SetActivity(v)
		}
	case "versions":
		var v settings.Versions
		if err = readJSON(r, &v); err == nil {
			if err = s.Settings.SetVersions(v); err == nil {
				s.Versions.Recheck()
			}
		}
	case "limits":
		var v settings.Limits
		if err = readJSON(r, &v); err == nil {
			if err = s.Settings.SetLimits(v); err == nil {
				s.applyLimits()
			}
		}
	case "traffic":
		var v settings.Traffic
		if err = readJSON(r, &v); err == nil {
			if err = s.Settings.SetTraffic(v); err == nil {
				s.applyTrafficZone()
				go s.checkTraffic()
			}
		}
	case "login":
		var v settings.Login
		if err = readJSON(r, &v); err == nil {
			if err = s.Settings.SetLogin(v); err == nil {
				s.applyLoginPolicy()
			}
		}
	default:
		return &apiError{http.StatusNotFound, "not_found", "没有这个设置分区"}
	}
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return err
		}
		return badRequest(err.Error())
	}
	note(r).Targets = []string{r.PathValue("section")}
	return s.handleGetSection(w, r, nil)
}

// ---- 单点登录提供方 ----

type oidcView struct {
	settings.OIDCProvider
	ClientSecret string `json:"client_secret"`
	SecretSet    bool   `json:"secret_set"`
}

func (s *Server) handleGetOIDC(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	out := []oidcView{}
	for _, p := range s.Settings.OIDC().Providers {
		out = append(out, oidcView{OIDCProvider: p, SecretSet: s.Secrets.Has(auth.OIDCSecretName(p.ID))})
	}
	return writeJSON(w, out)
}

func (s *Server) handleSetOIDC(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in []oidcView
	if err := readJSON(r, &in); err != nil {
		return err
	}
	var list []settings.OIDCProvider
	seen := map[string]bool{}
	for _, p := range in {
		if !auth.ValidOIDCID(p.ID) || seen[p.ID] {
			return badRequest("提供方短名只能用小写字母、数字和连字符，并且不能重复")
		}
		seen[p.ID] = true
		if !validIssuer(p.Issuer) {
			return badRequest("Issuer 地址必须是 https")
		}
		if p.Name == "" || p.ClientID == "" {
			return badRequest("请填写名字和 Client ID")
		}
		if p.ClientSecret != "" {
			if err := s.Secrets.Put(auth.OIDCSecretName(p.ID), []byte(p.ClientSecret)); err != nil {
				return err
			}
		} else if !s.Secrets.Has(auth.OIDCSecretName(p.ID)) {
			return badRequest("请填写 Client Secret")
		}
		list = append(list, p.OIDCProvider)
	}
	// 删掉不再使用的提供方的密钥。
	for _, old := range s.Settings.OIDC().Providers {
		if !seen[old.ID] {
			s.Secrets.Delete(auth.OIDCSecretName(old.ID))
		}
	}
	if err := s.Settings.SetOIDC(settings.OIDC{Providers: list}); err != nil {
		return err
	}
	note(r).Targets = []string{"oidc"}
	return s.handleGetOIDC(w, r, nil)
}

// validIssuer 要求 Issuer 是 https；只有本机（localhost、127.0.0.1、::1）上的测试身份提供方可以用 http。
// 按解析出的主机名比较，避免 http://localhost.example.com 这类地址混过去。
func validIssuer(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	}
	return false
}

// ---- 离线下载工具 ----

func offlineSecretName(slug, field string) string { return "offline/" + slug + "/" + field }

type offlineToolView struct {
	Slug    string         `json:"slug"`
	Name    string         `json:"name"`
	Enabled bool           `json:"enabled"`
	Fields  []driver.Field `json:"fields"`
	Config  map[string]any `json:"config"`
	Secrets []string       `json:"secrets_set"`
}

func (s *Server) handleGetOffline(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	st := s.Settings.Offline()
	tools := []offlineToolView{}
	for _, info := range offline.Registry() {
		v := offlineToolView{Slug: info.Slug, Name: info.Name, Enabled: st.Enabled[info.Slug], Fields: driver.Fields(info.Config), Config: map[string]any{}, Secrets: []string{}}
		json.Unmarshal(st.Configs[info.Slug], &v.Config)
		for _, f := range v.Fields {
			if f.Secret {
				delete(v.Config, f.Name)
				if s.Secrets.Has(offlineSecretName(info.Slug, f.Name)) {
					v.Secrets = append(v.Secrets, f.Name)
				}
			}
		}
		tools = append(tools, v)
	}
	return writeJSON(w, map[string]any{"default": st.Default, "temp_dir": st.TempDir, "tool_temp_dir": st.ToolTempDir, "tools": tools})
}

func (s *Server) handleSetOffline(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	// 没带的项不改，带了空串才是清空：设置页只带改过的目录，不能把用接口配好的清掉。
	var in struct {
		Default     *string `json:"default"`
		TempDir     *string `json:"temp_dir"`
		ToolTempDir *string `json:"tool_temp_dir"`
		Tools       []struct {
			Slug    string         `json:"slug"`
			Enabled bool           `json:"enabled"`
			Config  map[string]any `json:"config"`
		} `json:"tools"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	st := s.Settings.Offline()
	for _, f := range []struct {
		dst *string
		in  *string
	}{{&st.Default, in.Default}, {&st.TempDir, in.TempDir}, {&st.ToolTempDir, in.ToolTempDir}} {
		if f.in != nil {
			*f.dst = strings.TrimSpace(*f.in)
		}
	}
	for _, t := range in.Tools {
		var info *offline.Info
		for _, i := range offline.Registry() {
			if i.Slug == t.Slug {
				i := i
				info = &i
			}
		}
		if info == nil {
			return badRequest("不认识的下载工具：" + t.Slug)
		}
		st.Enabled[t.Slug] = t.Enabled
		cfg := map[string]any{}
		for _, f := range driver.Fields(info.Config) {
			v, ok := t.Config[f.Name]
			if f.Secret {
				if str, _ := v.(string); str != "" {
					if err := s.Secrets.Put(offlineSecretName(t.Slug, f.Name), []byte(str)); err != nil {
						return err
					}
				}
				continue
			}
			if ok {
				cfg[f.Name] = v
			}
		}
		raw, _ := json.Marshal(cfg)
		st.Configs[t.Slug] = raw
	}
	if st.Default != "" && !st.Enabled[st.Default] {
		return badRequest("默认工具必须是已启用的工具")
	}
	if err := s.Settings.SetOffline(st); err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{"offline"}
	return s.handleGetOffline(w, r, nil)
}

// OfflineTool 按设置构造下载 src 用的工具（任务执行时调用），slug 为空时自动选。返回工具、本机临时目录、工具看到的临时目录。
func (s *Server) OfflineTool(slug string, src offline.Source) (offline.Tool, string, string, error) {
	st := s.Settings.Offline()
	info, err := offline.Pick(slug, st.Default, st.Enabled, src)
	if err != nil {
		return nil, "", "", err
	}
	var raw map[string]any
	json.Unmarshal(st.Configs[info.Slug], &raw)
	if raw == nil {
		raw = map[string]any{}
	}
	for _, f := range driver.Fields(info.Config) {
		if f.Secret {
			if v, err := s.Secrets.Get(offlineSecretName(info.Slug, f.Name)); err == nil {
				raw[f.Name] = string(v)
			} else if errors.Is(err, secrets.ErrNotFound) {
				raw[f.Name] = ""
			}
		}
	}
	b, _ := json.Marshal(raw)
	cfg, err := transfer.DecodeConfig(info, b)
	if err != nil {
		return nil, "", "", err
	}
	tool, err := info.New(cfg, nil)
	if err != nil {
		return nil, "", "", err
	}
	tmp := st.TempDir
	if tmp == "" {
		tmp = offline.DefaultDir(s.cfg.DataDir)
	}
	seen := st.ToolTempDir
	if info.Local {
		seen = ""
	}
	return tool, tmp, seen, nil
}

// canOffline 在提交之前看有没有工具能下载 src：没有的话马上说清要启用什么，不用等任务失败了才知道。
func (s *Server) canOffline(slug string, src offline.Source) error {
	st := s.Settings.Offline()
	if _, err := offline.Pick(slug, st.Default, st.Enabled, src); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

// checkPlace 核对命名规则。名字首尾的空格直接去掉。
func checkPlace(p *transfer.Place) error {
	if p == nil {
		return nil
	}
	p.Name, p.Author, p.Label = strings.TrimSpace(p.Name), strings.TrimSpace(p.Author), strings.TrimSpace(p.Label)
	if err := p.Check(); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

// submitOffline 提交一批链接，每个一个任务。先全部看一遍，有一个不行就都不提交，免得改好重发时重复下载。
// place 是命名规则（见 transfer.Place），只能用在单独一个链接上，没有时原样存。
func (s *Server) submitOffline(u *auth.User, urls []string, dst, tool string, place *transfer.Place, key string) (map[string]any, error) {
	if key != "" && (len(urls) != 1 || strings.TrimSpace(urls[0]) == "") {
		return nil, badRequest("带请求编号时只能提交一个链接")
	}
	list := []string{}
	for _, raw := range urls {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		low := strings.ToLower(raw)
		if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "magnet:?") {
			return nil, badRequest("只支持 http(s) 链接和磁力链：" + raw)
		}
		if key == "" {
			if err := s.canOffline(tool, offline.Source{URL: raw}); err != nil {
				return nil, err
			}
		}
		list = append(list, raw)
	}
	if err := checkPlace(place); err != nil {
		return nil, err
	}
	if place != nil && len(list) != 1 {
		return nil, badRequest("带命名规则（place）时一次只能加一个链接")
	}
	ids := []int64{}
	for _, raw := range list {
		title := raw
		if len([]rune(title)) > 80 {
			title = string([]rune(title)[:80]) + "…"
		}
		if place != nil {
			title = place.Name
		}
		p := transfer.OfflineParams{V: 1, URL: raw, Tool: tool, Dst: dst, Place: place}
		if key != "" {
			rec, err := s.submitOfflineOnce(u, key, title, p)
			if err != nil {
				return nil, err
			}
			return map[string]any{"tasks": []int64{rec.Task}, "created_at": rec.CreatedAt}, nil
		}
		id, err := s.Tasks.Submit(transfer.KindOffline, u.ID, "离线下载 "+title, p)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return map[string]any{"tasks": ids}, nil
}

func (s *Server) handleOfflineTools(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	st := s.Settings.Offline()
	out := []map[string]any{}
	for _, info := range offline.Registry() {
		if st.Enabled[info.Slug] {
			out = append(out, map[string]any{"slug": info.Slug, "name": info.Name, "default": info.Slug == st.Default})
		}
	}
	return writeJSON(w, out)
}

func (s *Server) handleOffline(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		URLs  []string        `json:"urls"`
		Dst   string          `json:"dst"`
		Tool  string          `json:"tool"`
		Place *transfer.Place `json:"place"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	dst, err := s.userPath(u, in.Dst, access.Offline)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, dst, access.Write); err != nil {
		return err
	}
	if len(in.URLs) == 0 || len(in.URLs) > 100 {
		return badRequest("一次最多添加 100 个链接")
	}
	key, err := offlineKey(r, false)
	if err != nil {
		return err
	}
	note(r).Targets, note(r).N, note(r).Detail = []string{dst}, len(in.URLs), sourcesOf(in.URLs)
	out, err := s.submitOffline(u, in.URLs, dst, in.Tool, in.Place, key)
	if err != nil {
		return err
	}
	return writeJSON(w, out)
}

func (s *Server) handleOfflineTorrent(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	dst, err := s.userPath(u, q.Get("dst"), access.Offline)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, dst, access.Write); err != nil {
		return err
	}
	key, err := offlineKey(r, false)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20+1))
	if err != nil {
		return err
	}
	if len(body) > 8<<20 || len(body) == 0 || body[0] != 'd' {
		return badRequest("这不是一个种子文件")
	}
	var place *transfer.Place
	if raw := q.Get("place"); raw != "" {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&place) != nil || dec.More() {
			return badRequest("命名规则（place）的格式不对")
		}
	}
	if err := checkPlace(place); err != nil {
		return err
	}
	name := q.Get("name")
	title := name
	if place != nil {
		title = place.Name
	}
	note(r).Targets, note(r).Detail = []string{dst}, name
	p := transfer.OfflineParams{V: 1, Torrent: body, Name: name, Tool: q.Get("tool"), Dst: dst, Place: place}
	if key != "" {
		rec, err := s.submitOfflineOnce(u, key, title, p)
		if err != nil {
			return err
		}
		return writeJSON(w, rec)
	}
	if err := s.canOffline(p.Tool, offline.Source{Torrent: body}); err != nil {
		return err
	}
	id, err := s.Tasks.Submit(transfer.KindOffline, u.ID, "离线下载 "+title, p)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"task": id})
}

// ---- 搜索索引、链接、备份 ----

func (s *Server) handleIndexInfo(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	return writeJSON(w, map[string]any{"count": s.Search.Count()})
}

func (s *Server) handleIndexBuild(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in search.IndexParams
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.V = 1
	note(r).Targets = slices.Clone(in.Paths)
	id, err := s.Tasks.Submit(search.KindIndex, u.ID, "建立搜索索引", in)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"task": id})
}

func (s *Server) handleIndexClear(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	if err := s.Search.Clear(); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleRevokeLinks(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	if err := s.Signer.RevokeAll(); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in struct {
		Passphrase string `json:"passphrase"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := backup.Write(&buf, s.DB, s.Secrets, in.Passphrase, s.cfg.Version, s.cfg.DataDir); err != nil {
		return badRequest(err.Error())
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="lumibox-backup.zip"`)
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.Header().Set("Cache-Control", "no-store")
	_, err := w.Write(buf.Bytes())
	return err
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	tmp, err := os.CreateTemp(s.cfg.DataDir, "restore-upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	n, err := io.Copy(tmp, io.LimitReader(r.Body, 8<<30))
	if err != nil {
		return err
	}
	// 口令放在请求头里（按 URL 编码，能放中文），不放在地址里：地址会进反向代理的访问日志。
	pass, err := url.PathUnescape(r.Header.Get("X-Backup-Passphrase"))
	if err != nil {
		return badRequest("备份口令的编码不对")
	}
	if _, err := backup.Stage(tmp, n, pass, s.cfg.DataDir); err != nil {
		return badRequest(err.Error())
	}
	s.Log.Warn("已暂存还原，重启后生效")
	return writeJSON(w, map[string]bool{"restart_required": true})
}

// handleStorageUsage 返回设了“显示用量”的存储的用量（按存储编号）。查询服务商有成本，结果缓存 10 分钟；?refresh=1 强制重新查。
func (s *Server) handleStorageUsage(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	list, err := s.FS.ListStorages()
	if err != nil {
		return err
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	out := map[string]vfs.UsageReport{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, st := range list {
		if !st.Quota.Show || st.Disabled {
			continue
		}
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			rep := s.FS.StorageUsage(r.Context(), id, refresh)
			mu.Lock()
			out[strconv.FormatInt(id, 10)] = rep
			mu.Unlock()
		}(st.ID)
	}
	wg.Wait()
	return writeJSON(w, out)
}
