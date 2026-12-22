package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/notify"
	"github.com/tsienwan/lumibox/internal/schedule"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// ---- 什么时候发 ----

// taskNames 是各种任务在通知里的叫法。
var taskNames = map[string]string{
	transfer.KindCopy: "复制", transfer.KindMove: "移动", transfer.KindRename: "批量重命名", transfer.KindDecompress: "解压",
	transfer.KindOffline: "离线下载", search.KindIndex: "建立索引", kindTrash: "清空回收站", kindBackup: "备份", kindCompress: "压缩", transfer.KindSync: "同步",
	kindUsage: "占用分析", kindDups: "找重复文件", kindHash: "算校验值",
}

// notifyLocked 在一个地址连着没通过验证、被暂停时发通知；同一个地址一小时最多一条。
func (s *Server) notifyLocked(ip string) {
	s.Notify.Send(notify.Login, ip, time.Hour, "/@admin/activity?g=auth", "有人连着猜密码",
		"来自 {ip} 的验证连着 {n} 次没有通过，这个地址已暂停 {min} 分钟。不是你自己的话，看看操作记录。",
		"ip", ip, "n", strconv.Itoa(auth.MaxFails), "min", strconv.Itoa(int(auth.LockFor/time.Minute)))
}

// notifyTask 在任务结束后发通知：失败的都报，做成的只报离线下载。
func (s *Server) notifyTask(d task.Done) {
	user := "—"
	if u, err := s.Auth.UserByID(d.CreatorID); err == nil {
		user = u.Name
	}
	if d.State == task.Failed && d.Kind == transfer.KindSync {
		var p transfer.SyncParams
		json.Unmarshal(d.Params, &p)
		if n := s.syncHeld(p.Schedule); n > 0 {
			s.Notify.Send(notify.Task, "", 0, "/@admin/schedules", "同步停下来等你确认", "{title}\n要从目标里删 {n} 个文件，比平常多，先一个都没删。在“定时任务”里看过是哪些再决定。",
				"title", d.Title, "n", strconv.Itoa(n))
			return
		}
	}
	if d.State == task.Failed {
		s.Notify.Send(notify.Task, "", 0, "/@tasks", "{kind}失败", "{title}\n提交的人：{user}\n原因：{err}",
			"kind", s.Notify.Tr(taskNames[d.Kind]), "title", d.Title, "user", user, "err", d.Error)
		return
	}
	if d.State == task.Succeeded && d.Kind == transfer.KindOffline {
		var p transfer.OfflineParams
		json.Unmarshal(d.Params, &p)
		name := d.Result
		if name == "" {
			name = path.Base(p.Dst)
		}
		s.Notify.Send(notify.Offline, "", 0, "/@tasks", "离线下载完成", "{name}\n保存在 {dst}\n提交的人：{user}", "name", name, "dst", p.Dst, "user", user)
	}
}

// scheduleFailed 在定时任务到点了却没能开始时发通知。
func (s *Server) scheduleFailed(sc schedule.Schedule, err error) {
	s.Notify.Send(notify.Task, "", 0, "/@admin/schedules", "{kind}失败", "{title}\n提交的人：{user}\n原因：{err}",
		"kind", s.Notify.Tr(taskNames[sc.Kind]), "title", scheduleTitle(sc), "user", "—", "err", err.Error())
}

// WatchStorages 盯着各个存储，掉线和恢复时发通知；一直运行到 ctx 结束。
func (s *Server) WatchStorages(ctx context.Context) {
	s.FS.Watch(ctx, func() bool { return s.Notify.Wants(notify.Storage) }, func(down, up []vfs.StorageState) {
		if len(down) > 0 {
			s.notifyStorages("存储连不上", down)
		}
		if len(up) > 0 {
			s.notifyStorages("存储恢复了", up)
		}
	})
}

func (s *Server) notifyStorages(title string, list []vfs.StorageState) {
	lines := []string{}
	for _, st := range list {
		l := st.Path
		if st.Error != "" {
			l += "  " + st.Error
		}
		lines = append(lines, l)
	}
	s.Notify.Send(notify.Storage, "", 0, "/@admin/storages", title, "{list}", "list", strings.Join(lines, "\n"))
}

// ---- 设置 ----

type notifyView struct {
	Lang     string                 `json:"lang"`
	Off      []string               `json:"off"`
	Events   []string               `json:"events"`
	Channels map[string]notify.View `json:"channels"`
}

func (s *Server) handleGetNotify(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	v := s.Settings.Notify()
	off := []string{}
	for _, k := range notify.Kinds {
		if v.Muted(k) {
			off = append(off, k)
		}
	}
	return writeJSON(w, notifyView{Lang: v.Lang, Off: off, Events: notify.Kinds, Channels: s.Notify.Views()})
}

func (s *Server) handleSetNotify(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in struct {
		Lang string   `json:"lang"`
		Off  []string `json:"off"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if !slices.Contains(notify.Langs, in.Lang) {
		return badRequest("没有这种语言")
	}
	off := []string{}
	for _, k := range notify.Kinds {
		if slices.Contains(in.Off, k) {
			off = append(off, k)
		}
	}
	if err := s.Settings.SetNotify(in.Lang, off); err != nil {
		return err
	}
	note(r).Targets = []string{"notify"}
	return s.handleGetNotify(w, r, nil)
}

type notifyInput struct {
	Enabled bool              `json:"enabled"`
	Config  map[string]string `json:"config"`
}

func (s *Server) handleSaveNotifyChannel(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in notifyInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.Notify.Save(r.PathValue("channel"), in.Enabled, in.Config); err != nil {
		return notifyErr(err)
	}
	note(r).Targets, note(r).Detail = []string{"notify"}, channelNote(r.PathValue("channel"))
	return s.handleGetNotify(w, r, nil)
}

func (s *Server) handleDeleteNotifyChannel(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	if err := s.Notify.Remove(r.PathValue("channel")); err != nil {
		return notifyErr(err)
	}
	note(r).Targets, note(r).Detail = []string{"notify"}, channelNote(r.PathValue("channel"))
	return s.handleGetNotify(w, r, nil)
}

// handlePushKey 返回浏览器打开推送时要的公钥。
func (s *Server) handlePushKey(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	key, err := s.Notify.PushKey()
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]string{"key": key})
}

// channelNote 是操作记录里写的渠道：哪台设备不用写出来。
func channelNote(name string) string {
	if notify.IsPush(name) {
		return "push"
	}
	return name
}

// handleTestNotify 用填写的内容（留空的凭据用已保存的）立即发一条，不保存。
func (s *Server) handleTestNotify(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in notifyInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.Notify.Test(r.Context(), r.PathValue("channel"), in.Config); err != nil {
		return notifyErr(err)
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func notifyErr(err error) error {
	if errors.Is(err, notify.ErrNoChannel) {
		return &apiError{http.StatusNotFound, "not_found", err.Error()}
	}
	return badRequest(err.Error())
}
