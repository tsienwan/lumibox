package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
)

// KindOffline 是离线下载任务。
const KindOffline = "offline"

// OfflineParams 是离线下载任务的参数。Torrent 是种子文件内容（URL 为空时）；Tool 为空时按来源自动选工具。
type OfflineParams struct {
	V       int    `json:"v"`
	URL     string `json:"url"`
	Torrent []byte `json:"torrent,omitempty"`
	Name    string `json:"name"`
	Tool    string `json:"tool"`
	Dst     string `json:"dst"`
}

// OfflineTools 按设置构造下载 src 用的工具，slug 为空时自动选。返回工具、本机临时目录、工具看到的临时目录。
type OfflineTools func(slug string, src offline.Source) (offline.Tool, string, string, error)

// RegisterOffline 注册离线下载任务。
func (s *Service) RegisterOffline(m *task.Manager, workers int, tools OfflineTools) {
	m.Register(KindOffline, workers, func(ctx context.Context, h *task.Handle) error { return s.runOffline(ctx, h, tools) })
}

// toolPatience 是下载工具连不上时最多等多久：它可能在重启、更新，或者和 Lumibox 一起刚开机。
const toolPatience = 5 * time.Minute

type offlineCP struct {
	Tool   string `json:"tool"` // 交给了哪个工具：重启后回到它那里找，期间改了设置也不重新选
	Handle string `json:"handle"`
	Sent   int    `json:"sent"` // 下完以后已经处理过几个文件：重启后从下一个接着存
}

// askTool 问下载工具任务怎么样了。它说找不到时隔几秒再问，连着三次都没有才算：工具刚启动时可能还没读完自己的任务列表，
// 而一旦认定没有了，就要清掉下好的文件。
func askTool(ctx context.Context, tool offline.Tool, handle string) (offline.Status, error) {
	for i := 0; ; i++ {
		st, err := tool.Status(ctx, handle)
		if !errors.Is(err, offline.ErrNotFound) || i == 2 {
			return st, err
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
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
	var cp offlineCP
	json.Unmarshal([]byte(h.Checkpoint()), &cp)
	if cp.Tool != "" {
		p.Tool = cp.Tool
	}
	src := offline.Source{URL: p.URL, Torrent: p.Torrent, Name: p.Name}
	tool, localTmp, toolTmp, err := tools(p.Tool, src)
	if err != nil {
		return err
	}
	sub := "task-" + strconv.FormatInt(h.ID, 10)
	localDir := filepath.Join(localTmp, sub)
	toolDir := localDir
	if toolTmp != "" {
		toolDir = path.Join(strings.ReplaceAll(toolTmp, `\`, "/"), sub)
	}
	save := func() {
		b, _ := json.Marshal(cp)
		h.SaveCheckpoint(string(b))
	}
	// cleanup 删掉工具里的任务和临时文件，检查点也清空：以后点“重试”就从头再下，不会去找已经删掉的任务。
	cleanup := func() {
		rc, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		tool.Remove(rc, cp.Handle, true)
		os.RemoveAll(localDir)
		cp = offlineCP{}
		save()
	}
	// 重启以后工具里已经没有它了（内置下载的任务只在内存里）：清掉下了一半的，从头再下。
	if cp.Handle != "" {
		if _, err := askTool(ctx, tool, cp.Handle); errors.Is(err, offline.ErrNotFound) {
			cleanup()
		}
	}
	dir, err := offline.OpenDir(localDir)
	if err != nil {
		return err
	}
	dir.Close() // 下载要很久，不一直占着；传的时候重新打开、重新核对
	if cp.Handle == "" {
		h.Restart()
		ctx := flow.At(ctx, s.FS.Bottom(path.Join(p.Dst, "*")))
		src.Wrap = func(r io.Reader) io.Reader { return s.FS.Flow.FromRemote(ctx, r) }
		// 这一步不跟着取消停下：请求可能已经送到了，不等到任务号就走，它会在工具里一直下、没有人管。
		// 拿到以后，下面第一次问进度时就会发现已经取消，再一起清掉。
		addCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		hd, err := tool.Add(addCtx, src, toolDir)
		cancel()
		if err != nil {
			os.RemoveAll(localDir)
			return err
		}
		cp = offlineCP{Tool: tool.Slug(), Handle: hd}
		save()
	}
	// stopped 在任务被打断时用：有人取消就清掉工具里的任务和临时文件；程序在退出时都留着，下次启动接着做。
	stopped := func() error {
		if !h.Quitting() {
			cleanup()
		}
		return ctx.Err()
	}
	// 重启以后也从这里开始：工具可能刚启动、还在检查文件，等它说下完了才有文件列表。
	var st offline.Status
	answered := time.Now()
	for {
		st, err = askTool(ctx, tool, cp.Handle)
		if ctx.Err() != nil {
			return stopped()
		}
		switch {
		case errors.Is(err, offline.ErrNotFound): // 有人在工具里把它删了
			cleanup()
			return err
		case errors.Is(err, offline.ErrAuth) || err != nil && time.Since(answered) > toolPatience:
			return err // 任务还在工具里，点“重试”接着下
		case err == nil:
			answered = time.Now()
			h.SetTotal(-1, st.Total)
			h.AddDone(0, st.Done-h.DoneBytes())
		}
		if st.State == offline.Failed {
			cleanup()
			if st.Error == "" {
				st.Error = "下载失败"
			}
			return errors.New(st.Error)
		}
		if st.State == offline.Done || st.State == offline.Seeding {
			break
		}
		select {
		case <-ctx.Done():
			return stopped()
		case <-time.After(3 * time.Second):
		}
	}
	// 只信任本机临时目录：工具报告的路径只取相对部分，在任务目录里打开。
	if dir, err = offline.OpenDir(localDir); err != nil {
		cleanup()
		return err
	}
	defer dir.Close()
	h.SetTotal(int64(len(st.Files)), -1)
	for i, f := range st.Files {
		if i < cp.Sent {
			continue
		}
		if ctx.Err() != nil {
			dir.Close()
			return stopped()
		}
		rel := path.Clean("/" + strings.ReplaceAll(f.Path, `\`, "/"))
		if rel == "/" {
			h.Fail(f.Path, errors.New("路径不合法"))
		} else if err := s.uploadLocal(ctx, dir, rel[1:], path.Join(p.Dst, path.Dir(rel)), path.Base(rel)); err == nil {
			h.AddDone(1, 0)
			top, _, _ := strings.Cut(rel[1:], "/")
			h.SetResult(top) // 下载到的文件，或者装着它们的目录
		} else if ctx.Err() != nil { // 是被打断的，不是这个文件存不进去
			dir.Close()
			return stopped()
		} else {
			h.Fail(rel, err)
		}
		cp.Sent = i + 1
		save()
	}
	dir.Close() // Windows 上目录开着时删不掉
	cleanup()
	return nil
}

var (
	errBadLink  = errors.New("这是个链接，没有指向这次下载的文件，没有存进网盘")
	errNotAFile = errors.New("不是普通文件，没有存进网盘")
)

// openDownloaded 打开任务目录里下载好的文件。指向同一个任务里别的文件的链接照常，指到外面的打不开；
// 只接受普通文件，大小以打开的这个文件为准。
func openDownloaded(dir *os.Root, name string) (*os.File, fs.FileInfo, error) {
	flag := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flag |= syscall.O_NONBLOCK // 不然打开命名管道会一直等到有人往里写
	}
	f, err := dir.OpenFile(name, flag, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil, fmt.Errorf("找不到下载好的文件：%w", err)
	case errors.Is(err, fs.ErrPermission):
		return nil, nil, fmt.Errorf("没有权限读下载好的文件：%w", err)
	case err != nil:
		// os.Root 没有给“越界”单独的错误值：路上有链接又打不开，就是它指到外面去了，或者绕回了自己。
		for p := name; p != "."; p = path.Dir(p) {
			if fi, err := dir.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				return nil, nil, errBadLink
			}
		}
		return nil, nil, fmt.Errorf("打不开下载好的文件：%w", err)
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errNotAFile
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// uploadLocal 把任务目录里的一个文件传进网盘。
func (s *Service) uploadLocal(ctx context.Context, dir *os.Root, file, dstDir, name string) error {
	f, fi, err := openDownloaded(dir, file)
	if err != nil {
		return err
	}
	defer f.Close()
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
