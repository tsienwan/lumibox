package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
)

// KindOffline 是离线下载任务。
const KindOffline = "offline"

// OfflineParams 是离线下载任务的参数。Torrent 是种子文件内容（URL 为空时）。
type OfflineParams struct {
	V       int    `json:"v"`
	URL     string `json:"url"`
	Torrent []byte `json:"torrent,omitempty"`
	Name    string `json:"name"`
	Tool    string `json:"tool"`
	Dst     string `json:"dst"`
}

// OfflineTools 按设置构造下载工具。返回工具、本机临时目录、工具看到的临时目录。
type OfflineTools func(slug string) (offline.Tool, string, string, error)

// RegisterOffline 注册离线下载任务。
func (s *Service) RegisterOffline(m *task.Manager, workers int, tools OfflineTools) {
	m.Register(KindOffline, workers, func(ctx context.Context, h *task.Handle) error { return s.runOffline(ctx, h, tools) })
}

type offlineCP struct {
	Handle string `json:"handle"`
	Phase  string `json:"phase"` // download / upload
}

func (s *Service) runOffline(ctx context.Context, h *task.Handle, tools OfflineTools) error {
	var p OfflineParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.creator(h)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Dst, access.Offline); err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Dst, access.Write); err != nil {
		return err
	}
	tool, localTmp, toolTmp, err := tools(p.Tool)
	if err != nil {
		return err
	}
	sub := "task-" + strconv.FormatInt(h.ID, 10)
	localDir := filepath.Join(localTmp, sub)
	toolDir := localDir
	if toolTmp != "" {
		toolDir = path.Join(strings.ReplaceAll(toolTmp, `\`, "/"), sub)
	}
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return err
	}
	var cp offlineCP
	json.Unmarshal([]byte(h.Checkpoint()), &cp)
	save := func() {
		b, _ := json.Marshal(cp)
		h.SaveCheckpoint(string(b))
	}
	if cp.Handle == "" {
		ctx := flow.At(ctx, s.FS.Bottom(path.Join(p.Dst, "*")))
		hd, err := tool.Add(ctx, offline.Source{URL: p.URL, Torrent: p.Torrent, Name: p.Name,
			Wrap: func(r io.Reader) io.Reader { return s.FS.Flow.FromRemote(ctx, r) }}, toolDir)
		if err != nil {
			return err
		}
		cp = offlineCP{Handle: hd, Phase: "download"}
		save()
	}
	cleanup := func() {
		rc, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		tool.Remove(rc, cp.Handle, true)
		os.RemoveAll(localDir)
	}
	var st offline.Status
	for cp.Phase == "download" {
		st, err = tool.Status(ctx, cp.Handle)
		if err != nil {
			if ctx.Err() != nil {
				if errors.Is(ctx.Err(), context.Canceled) {
					cleanup()
				}
				return ctx.Err()
			}
			return err
		}
		h.SetTotal(-1, st.Total)
		h.AddDone(0, st.Done-h.DoneBytes())
		switch st.State {
		case offline.Failed:
			cleanup()
			if st.Error == "" {
				st.Error = "下载失败"
			}
			return errors.New(st.Error)
		case offline.Done, offline.Seeding:
			cp.Phase = "upload"
			save()
		}
		if cp.Phase == "download" {
			select {
			case <-ctx.Done():
				// 取消（不是程序退出）时清掉工具里的任务和临时文件。
				if errors.Is(ctx.Err(), context.Canceled) {
					cleanup()
				}
				return ctx.Err()
			case <-time.After(3 * time.Second):
			}
		}
	}
	if len(st.Files) == 0 {
		if st, err = tool.Status(ctx, cp.Handle); err != nil {
			return err
		}
	}
	// 只信任本机临时目录：工具报告的路径只取相对部分，拼到本机目录下并确认没有越界。
	h.SetTotal(int64(len(st.Files)), -1)
	for _, f := range st.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := path.Clean("/" + strings.ReplaceAll(f.Path, `\`, "/"))
		local := filepath.Join(localDir, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
		if !strings.HasPrefix(local, filepath.Clean(localDir)+string(filepath.Separator)) {
			h.Fail(f.Path, errors.New("路径不合法"))
			continue
		}
		if err := s.uploadLocal(ctx, h, local, path.Join(p.Dst, path.Dir(rel)), path.Base(rel)); err != nil {
			h.Fail(rel, err)
			continue
		}
		h.AddDone(1, 0)
		top, _, _ := strings.Cut(strings.TrimPrefix(rel, "/"), "/")
		h.SetResult(top) // 下载到的文件，或者装着它们的目录
	}
	cleanup()
	return nil
}

func (s *Service) uploadLocal(ctx context.Context, h *task.Handle, local, dstDir, name string) error {
	// 逐级建目录。
	cur := "/"
	for _, seg := range strings.Split(strings.Trim(dstDir, "/"), "/") {
		if seg == "" {
			continue
		}
		if _, err := s.FS.Mkdir(ctx, cur, seg); err != nil && !errors.Is(err, driver.ErrExists) {
			if _, serr := s.FS.Stat(ctx, path.Join(cur, seg)); serr != nil {
				return err
			}
		}
		cur = path.Join(cur, seg)
	}
	f, err := os.Open(local)
	if err != nil {
		return fmt.Errorf("找不到下载好的文件：%w", err)
	}
	defer f.Close()
	fi, _ := f.Stat()
	if _, err := s.FS.Stat(ctx, path.Join(dstDir, name)); err == nil {
		name = s.freeName(ctx, dstDir, name)
	}
	_, err = s.FS.Put(ctx, dstDir, driver.Upload{Name: name, Size: fi.Size(), ModTime: fi.ModTime(), Reader: f})
	return err
}

// DecodeConfig 把保存的 JSON 配置解析成工具的配置结构体（值类型）。
func DecodeConfig(info offline.Info, raw json.RawMessage) (any, error) {
	ptr := reflect.New(reflect.TypeOf(info.Config))
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, ptr.Interface()); err != nil {
			return nil, err
		}
	}
	return ptr.Elem().Interface(), nil
}
