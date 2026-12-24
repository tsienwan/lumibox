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
	"slices"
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
	Sent   int    `json:"sent"`            // 放置计划里已经处理过几个文件：重启后从下一个接着存
	Left   []int  `json:"left,omitempty"`  // 处理过、没存进去的是第几个：点“重试”时只补这些
	Again  []int  `json:"again,omitempty"` // 这次重试里还没轮到的
	Keep   bool   `json:"keep,omitempty"`  // Left 里有下好了、只是没存进去的：下好的文件要留着
}

// offlineLayout 是放置计划：下完以后、存第一个文件之前定下来，存在任务里。之后都照它做，不再依赖下载工具还记不记得这个任务。
type offlineLayout struct {
	V     int          `json:"v"`
	Dir   string       `json:"dir"` // 下好的文件在本机的哪个目录；空的表示那里已经没有了，要重新下载
	Files []placedFile `json:"files"`
}

// placedFile 是计划里的一个文件：From 是在任务目录里的路径，To 是存到目标目录下的路径，都用“/”分隔。To 为空表示工具给的路径不合法。
type placedFile struct {
	From string `json:"from"`
	To   string `json:"to"`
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

// offlineRun 是正在做的一个离线下载。
type offlineRun struct {
	*Service
	h     *task.Handle
	p     OfflineParams
	tools OfflineTools
	tool  offline.Tool // 用到时才建（见 pick）
	cp    offlineCP
	lay   offlineLayout
}

func (s *Service) runOffline(ctx context.Context, h *task.Handle, tools OfflineTools) error {
	r := &offlineRun{Service: s, h: h, tools: tools}
	if err := h.Params(&r.p); err != nil {
		return err
	}
	u, err := s.creator(h)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, r.p.Dst, access.Offline); err != nil {
		return err
	}
	if err := s.Access.Decide(u, r.p.Dst, access.Write); err != nil {
		return err
	}
	json.Unmarshal([]byte(h.Checkpoint()), &r.cp)
	json.Unmarshal([]byte(h.Layout()), &r.lay)
	// 点“重试”时会清空失败记录，重启接着做时不会：没存进去的只在点了“重试”以后再存。
	if h.Failures() == 0 {
		r.cp.Again, r.cp.Left, r.cp.Keep = append(r.cp.Again, r.cp.Left...), nil, false
	}
	if len(r.lay.Files) > 0 && r.next() < 0 && !r.cp.Keep { // 上次都做完了，只差记下结果时断了电
		return r.finish()
	}
	if r.lay.Dir != "" {
		switch fi, err := os.Lstat(r.lay.Dir); {
		case err == nil && fi.IsDir():
			return r.store(ctx) // 下好的还在，不用再问下载工具
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return err
		}
		if err := r.drop(r.lay.Dir); err != nil {
			return err
		}
	}
	if err := r.download(ctx); err != nil {
		return err
	}
	return r.store(ctx)
}

// pick 找到这个任务用的下载工具，返回它、本机的任务目录和工具看到的任务目录。
func (r *offlineRun) pick() (localDir, toolDir string, err error) {
	want := r.p.Tool
	if r.cp.Tool != "" {
		want = r.cp.Tool
	}
	tool, localTmp, toolTmp, err := r.tools(want, r.source())
	if err != nil {
		return "", "", err
	}
	if localTmp, err = filepath.Abs(localTmp); err != nil {
		return "", "", err
	}
	r.tool = tool
	sub := taskDir(r.h.ID)
	localDir = filepath.Join(localTmp, sub)
	toolDir = localDir
	if toolTmp != "" {
		toolDir = path.Join(strings.ReplaceAll(toolTmp, `\`, "/"), sub)
	}
	return localDir, toolDir, nil
}

func (r *offlineRun) source() offline.Source {
	return offline.Source{URL: r.p.URL, Torrent: r.p.Torrent, Name: r.p.Name}
}

// taskDir 是任务自己的下载目录叫什么。
func taskDir(id int64) string { return "task-" + strconv.FormatInt(id, 10) }

func (r *offlineRun) save() {
	b, _ := json.Marshal(r.cp)
	r.h.SaveCheckpoint(string(b))
}

func (r *offlineRun) saveLayout() error {
	cp, _ := json.Marshal(r.cp)
	var lay []byte
	if len(r.lay.Files) > 0 {
		lay, _ = json.Marshal(r.lay)
	}
	return r.h.SaveLayout(string(lay), string(cp))
}

// forget 让下载工具忘掉这个任务。files 为真时请它连下的文件一起删；为假时文件留着，工具连不上就下次再试，免得它一直做种。
func (r *offlineRun) forget(files bool) {
	if r.cp.Handle == "" {
		return
	}
	if r.tool == nil {
		if _, _, err := r.pick(); err != nil && !files {
			return
		}
	}
	if r.tool != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := r.tool.Remove(ctx, r.cp.Handle, files); err != nil && !files && !errors.Is(err, offline.ErrNotFound) {
			return
		}
	}
	r.cp.Tool, r.cp.Handle = "", ""
}

// drop 删掉工具里的任务和下好的文件，以后点“重试”要重新下载。已经存进网盘的哪些、还差哪些仍然记着，重新下完只补差的。
func (r *offlineRun) drop(dir string) error {
	r.forget(true)
	os.RemoveAll(dir)
	r.lay.Dir = ""
	if len(r.lay.Files) == 0 {
		r.cp = offlineCP{}
	}
	return r.saveLayout()
}

// stopped 在任务被打断时用：有人取消就全部清掉，再重试就从头来；程序在退出时都留着，下次启动接着做。
func (r *offlineRun) stopped(ctx context.Context, dir string) error {
	if !r.h.Quitting() {
		r.lay = offlineLayout{}
		r.drop(dir)
	}
	return ctx.Err()
}

// download 把东西下到任务目录里，下完记下有哪些文件、各存到哪里。
func (r *offlineRun) download(ctx context.Context) error {
	h := r.h
	localDir, toolDir, err := r.pick()
	if err != nil {
		return err
	}
	// 重启以后工具里已经没有它了（内置下载的任务只在内存里）：清掉下了一半的，从头再下。
	if r.cp.Handle != "" {
		if _, err := askTool(ctx, r.tool, r.cp.Handle); errors.Is(err, offline.ErrNotFound) {
			r.drop(localDir)
		}
	}
	dir, err := offline.OpenDir(localDir)
	if err != nil {
		return err
	}
	dir.Close() // 下载要很久，不一直占着；存的时候重新打开、重新核对
	if r.cp.Handle == "" {
		h.Restart()
		src := r.source()
		ctx := flow.At(ctx, r.FS.Bottom(path.Join(r.p.Dst, "*")))
		src.Wrap = func(rd io.Reader) io.Reader { return r.FS.Flow.FromRemote(ctx, rd) }
		// 这一步不跟着取消停下：请求可能已经送到了，不等到任务号就走，它会在工具里一直下、没有人管。
		// 拿到以后，下面第一次问进度时就会发现已经取消，再一起清掉。
		addCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		hd, err := r.tool.Add(addCtx, src, toolDir)
		cancel()
		if err != nil {
			os.RemoveAll(localDir)
			return err
		}
		r.cp.Tool, r.cp.Handle = r.tool.Slug(), hd
		r.save()
	}
	// 重启以后也从这里开始：工具可能刚启动、还在检查文件，等它说下完了才有文件列表。
	answered := time.Now()
	for {
		st, err := askTool(ctx, r.tool, r.cp.Handle)
		if ctx.Err() != nil {
			return r.stopped(ctx, localDir)
		}
		switch {
		case errors.Is(err, offline.ErrNotFound): // 有人在工具里把它删了
			r.drop(localDir)
			return err
		case errors.Is(err, offline.ErrAuth) || err != nil && time.Since(answered) > toolPatience:
			return err // 任务还在工具里，点“重试”接着下
		case err == nil:
			answered = time.Now()
			h.SetTotal(-1, st.Total)
			h.AddDone(0, st.Done-h.DoneBytes())
		}
		if st.State == offline.Failed {
			r.drop(localDir)
			if st.Error == "" {
				st.Error = "下载失败"
			}
			return errors.New(st.Error)
		}
		if st.State == offline.Done || st.State == offline.Seeding {
			return r.downloaded(localDir, st.Files)
		}
		select {
		case <-ctx.Done():
			return r.stopped(ctx, localDir)
		case <-time.After(3 * time.Second):
		}
	}
}

// downloaded 在下完以后定下放置计划。
func (r *offlineRun) downloaded(localDir string, files []offline.File) error {
	list := make([]placedFile, len(files))
	for i, f := range files {
		// 只信任本机的任务目录：工具报告的路径只取相对部分，在任务目录里打开。
		if rel := path.Clean("/" + strings.ReplaceAll(f.Path, `\`, "/")); rel != "/" {
			list[i] = placedFile{From: rel[1:], To: rel[1:]}
		} else {
			list[i] = placedFile{From: f.Path}
		}
	}
	if len(r.lay.Files) > 0 {
		r.refill(list)
	} else {
		r.lay.Files = list
	}
	r.lay.V, r.lay.Dir = 1, localDir
	return r.saveLayout()
}

// refill 在下好的文件丢了、重新下完以后用：已经存进网盘的不再存一遍。list 是这次下到的。
func (r *offlineRun) refill(list []placedFile) {
	missing := map[int]bool{}
	for _, i := range slices.Concat(r.cp.Left, r.cp.Again) {
		missing[i] = true
	}
	stored := map[string]string{} // 存好了的，各存成了什么
	same := len(list) == len(r.lay.Files)
	old := map[string]bool{}
	for i, f := range r.lay.Files {
		old[f.From] = true
		if i < r.cp.Sent && !missing[i] {
			stored[f.From] = f.To
		}
	}
	var done, rest []placedFile
	for _, f := range list {
		same = same && old[f.From]
		if to, ok := stored[f.From]; ok {
			done = append(done, placedFile{From: f.From, To: to})
		} else {
			rest = append(rest, f)
		}
	}
	r.h.AddDone(int64(len(done)), 0)
	if same {
		return // 还是那些文件，原来的计划照用
	}
	r.lay.Files = append(done, rest...)
	r.cp.Sent, r.cp.Left, r.cp.Again = len(done), nil, nil
}

// next 返回接下来要存第几个文件，都轮过了返回 -1。
func (r *offlineRun) next() int {
	switch {
	case len(r.cp.Again) > 0:
		return r.cp.Again[0]
	case r.cp.Sent < len(r.lay.Files):
		return r.cp.Sent
	}
	return -1
}

// store 照放置计划把下好的文件存进网盘，每存一个记一次。
func (r *offlineRun) store(ctx context.Context) error {
	h := r.h
	dir, err := offline.OpenDir(r.lay.Dir)
	if err != nil {
		if fi, serr := os.Lstat(r.lay.Dir); serr == nil && !fi.IsDir() { // 任务目录被换成了别的，里面没有我们的东西了
			return errors.Join(err, r.drop(r.lay.Dir))
		}
		r.forget(false)
		r.save()
		return err
	}
	defer dir.Close()
	h.SetTotal(int64(len(r.lay.Files)), -1)
	for i := r.next(); i >= 0; i = r.next() {
		if ctx.Err() != nil {
			dir.Close()
			return r.stopped(ctx, r.lay.Dir)
		}
		f := r.lay.Files[i]
		if err := r.storeOne(ctx, dir, f); err == nil {
			h.AddDone(1, 0)
			top, _, _ := strings.Cut(f.To, "/")
			h.SetResult(top) // 存进去的文件，或者装着它们的目录
		} else if ctx.Err() != nil { // 是被打断的，不是这个文件存不进去
			dir.Close()
			return r.stopped(ctx, r.lay.Dir)
		} else {
			h.Fail("/"+strings.TrimLeft(f.From, "/"), err)
			r.cp.Left = append(r.cp.Left, i)
			r.cp.Keep = r.cp.Keep || worthKeeping(dir, f, err)
		}
		if len(r.cp.Again) > 0 {
			r.cp.Again = r.cp.Again[1:]
		} else {
			r.cp.Sent++
		}
		r.save()
	}
	dir.Close() // Windows 上目录开着时删不掉
	return r.finish()
}

// finish 收尾：都存好了就清掉下好的文件；还有下好了没存进去的就留着，只让工具忘掉这个任务。
func (r *offlineRun) finish() error {
	if r.cp.Keep {
		r.forget(false)
		r.save()
		return fmt.Errorf("有 %d 个文件没存进去。下好的还留着，点“重试”接着存，不用重新下载", len(r.cp.Left))
	}
	if r.lay.Dir == "" {
		return nil
	}
	return r.drop(r.lay.Dir)
}

var (
	errBadPath  = errors.New("路径不合法")
	errBadLink  = errors.New("这是个链接，没有指向这次下载的文件，没有存进网盘")
	errNotAFile = errors.New("不是普通文件，没有存进网盘")
)

func (r *offlineRun) storeOne(ctx context.Context, dir *os.Root, f placedFile) error {
	if f.To == "" {
		return errBadPath
	}
	return r.uploadLocal(ctx, dir, f.From, path.Join(r.p.Dst, path.Dir(f.To)), path.Base(f.To))
}

// worthKeeping 报告没存进去的 f 值不值得留着等重试：东西本身就不能存的、根本没下到的，再存一次也一样。
func worthKeeping(dir *os.Root, f placedFile, err error) bool {
	if errors.Is(err, errBadPath) || errors.Is(err, errBadLink) || errors.Is(err, errNotAFile) {
		return false
	}
	_, serr := dir.Stat(f.From)
	return !errors.Is(serr, fs.ErrNotExist)
}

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
