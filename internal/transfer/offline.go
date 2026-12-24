package transfer

import (
	"cmp"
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
	"sync"
	"syscall"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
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
	Place   *Place `json:"place,omitempty"` // 按什么规则改名放好；没有时原样存到 Dst
}

// OfflineTools 按设置构造下载 src 用的工具，slug 为空时自动选。返回工具、本机临时目录、工具看到的临时目录。
type OfflineTools func(slug string, src offline.Source) (offline.Tool, string, string, error)

// RegisterOffline 注册离线下载任务。
func (s *Service) RegisterOffline(m *task.Manager, workers int, tools OfflineTools) {
	m.Register(KindOffline, workers, func(ctx context.Context, h *task.Handle) error { return s.runOffline(ctx, h, tools) })
	m.OnDrop(KindOffline, func(ctx context.Context, d task.Dropped) error { return dropOffline(ctx, d, tools) })
}

// dropOffline 清掉一个任务留着的：下载工具里的那个，和本机上没存进网盘的文件。任务没了，就再没有别的办法用到它们，
// 工具里的会一直下，文件会一直占着磁盘。工具里的没删掉时返回原因。
// 本机上只删任务里记的、确实是它自己的目录，不按设置去推：留下以后临时目录可能换过地方。
func dropOffline(ctx context.Context, d task.Dropped, tools OfflineTools) error {
	var cp offlineCP
	var lay offlineLayout
	json.Unmarshal([]byte(d.Checkpoint), &cp)
	json.Unmarshal([]byte(d.Layout), &lay)
	if cp.Handle != "" {
		cp.Stray = append(cp.Stray, toolTask{cp.Tool, cp.Handle})
	}
	var err error
	for _, x := range cp.Stray {
		err = cmp.Or(err, x.remove(ctx, tools))
	}
	for _, dir := range []string{lay.Dir, cp.Dir} {
		if filepath.IsAbs(dir) && filepath.Base(dir) == taskDir(d.ID) {
			os.RemoveAll(dir)
		}
	}
	return err
}

// toolTask 是下载工具里的一个任务。
type toolTask struct {
	Tool   string `json:"tool"`
	Handle string `json:"handle"`
}

// remove 让工具把它连同下的文件一起删掉；工具里本来就没有的算删掉了。
func (x toolTask) remove(ctx context.Context, tools OfflineTools) error {
	tool, _, _, err := tools(x.Tool, offline.Source{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := tool.Remove(ctx, x.Handle, true); !errors.Is(err, offline.ErrNotFound) {
		return err
	}
	return nil
}

// toolPatience 是下载工具连不上时最多等多久：它可能在重启、更新，或者和 Lumibox 一起刚开机。
const toolPatience = 5 * time.Minute

type offlineCP struct {
	Tool   string `json:"tool"` // 交给了哪个工具：重启后回到它那里找，期间改了设置也不重新选
	Handle string `json:"handle"`
	Dir    string `json:"dir,omitempty"`   // 正在往本机的哪个目录下
	Sent   int    `json:"sent"`            // 放置计划里已经处理过几个文件：重启后从下一个接着存
	Left   []int  `json:"left,omitempty"`  // 处理过、没存进去的是第几个：点“重试”时只补这些
	Again  []int  `json:"again,omitempty"` // 这次重试里还没轮到的
	Keep   bool   `json:"keep,omitempty"`  // Left 里有下好了、只是没存进去的：下好的文件要留着

	Stray []toolTask `json:"stray,omitempty"` // 不要了、当时没能从下载工具里删掉的：重新下载前、任务删掉时再删一次
}

// offlineLayout 是放置计划：下完以后、存第一个文件之前定下来，存在任务里。之后都照它做，不再依赖下载工具还记不记得这个任务。
type offlineLayout struct {
	V      int          `json:"v"`
	Dir    string       `json:"dir"`              // 下好的文件在本机的哪个目录；空的表示那里已经没有了，要重新下载
	Placed bool         `json:"placed,omitempty"` // 要按规则改名的，To 定好了没有：得先看看目标目录里有什么
	Files  []placedFile `json:"files"`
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
	u     *auth.User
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
	var err error
	if r.u, err = s.creator(h); err != nil {
		return err
	}
	if err := s.Access.Decide(r.u, r.p.Dst, access.Offline); err != nil {
		return err
	}
	if err := s.Access.Decide(r.u, r.p.Dst, access.Write); err != nil {
		return err
	}
	json.Unmarshal([]byte(h.Checkpoint()), &r.cp)
	json.Unmarshal([]byte(h.Layout()), &r.lay)
	defer func() { h.SetKept(r.kept()) }()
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
			return r.put(ctx) // 下好的还在，不用再问下载工具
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
	return r.put(ctx)
}

// kept 数出这个任务还有多少字节留在临时目录里：没存进去的要等人重试，或者说不要了，不会自己清掉。
func (r *offlineRun) kept() (n int64) {
	dir := cmp.Or(r.lay.Dir, r.cp.Dir)
	if dir == "" {
		return 0
	}
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil // 链接指到的不算它的；数不到的就不算
		}
		if fi, err := d.Info(); err == nil {
			n += fi.Size()
		}
		return nil
	})
	if r.lay.Dir == "" { // 还没下完：有的工具先把文件撑到最后的大小，其实没占那么多
		n = min(n, r.h.DoneBytes())
	}
	return n
}

// put 把下好的文件存进网盘。
func (r *offlineRun) put(ctx context.Context) error {
	if r.p.Place != nil && !r.lay.Placed {
		if err := r.place(ctx); err != nil {
			return err
		}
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
	var err error
	if r.tool == nil {
		_, _, err = r.pick()
	}
	if r.tool != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = r.tool.Remove(ctx, r.cp.Handle, files)
	}
	if err != nil && !errors.Is(err, offline.ErrNotFound) {
		if !files {
			return
		}
		r.cp.Stray = append(r.cp.Stray, toolTask{r.cp.Tool, r.cp.Handle})
	}
	r.cp.Tool, r.cp.Handle, r.cp.Dir = "", "", ""
}

// sweep 再删一次上次没能从下载工具里删掉的。还在里面的话，同一个种子加不进去，它还会往同一个目录里写。
func (r *offlineRun) sweep() {
	r.cp.Stray = slices.DeleteFunc(r.cp.Stray, func(x toolTask) bool { return x.remove(context.Background(), r.tools) == nil })
}

// drop 删掉工具里的任务和下好的文件，以后点“重试”要重新下载。已经存进网盘的哪些、还差哪些仍然记着，重新下完只补差的。
func (r *offlineRun) drop(dir string) error {
	r.forget(true)
	os.RemoveAll(dir)
	r.lay.Dir = ""
	if len(r.lay.Files) == 0 {
		r.cp = offlineCP{Stray: r.cp.Stray}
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
		r.sweep()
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
		r.cp.Tool, r.cp.Handle, r.cp.Dir = r.tool.Slug(), hd, localDir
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

// downloaded 在下完以后记下有哪些文件。不用改名的，存到哪里也就定了。
func (r *offlineRun) downloaded(localDir string, files []offline.File) error {
	list := make([]placedFile, len(files))
	for i, f := range files {
		// 只信任本机的任务目录：工具报告的路径只取相对部分，在任务目录里打开。
		if rel := path.Clean("/" + strings.ReplaceAll(f.Path, `\`, "/")); rel != "/" {
			// 建目录时名字首尾的空格会去掉，这里也去掉，不然建的和存的对不上。
			list[i] = placedFile{From: rel[1:], To: cleanRel(rel)}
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
	r.lay.Placed = false
}

// place 按提交时给的规则定下每个文件存成什么。定好就写进数据库，重启、重试都不会变。
func (r *offlineRun) place(ctx context.Context) error {
	dir, err := r.open()
	if err != nil {
		return err
	}
	defer dir.Close()
	files := make([]gotFile, len(r.lay.Files))
	for i, f := range r.lay.Files {
		files[i].path = f.From
		if fi, err := dir.Stat(cmp.Or(f.From, ".")); err == nil && fi.Mode().IsRegular() {
			files[i].size = fi.Size() // 工具报告的大小不一定对
		}
	}
	to, err := arrange(files, r.p.Place, func(sub string) ([]string, error) { return r.taken(ctx, sub) })
	if ctx.Err() != nil {
		dir.Close()
		return r.stopped(ctx, r.lay.Dir)
	}
	if err != nil {
		r.forget(false)
		r.save()
		return fmt.Errorf("看不了目标目录里有什么，先没有存：%w。下好的还留着，点“重试”接着存，不用重新下载", err)
	}
	for i := r.cp.Sent; i < len(to); i++ { // 前面的是重新下载之前就存好的，不动
		r.lay.Files[i].To = to[i]
	}
	r.lay.Placed = true
	return r.saveLayout()
}

// taken 列出目标目录下的 sub 里已经有的名字；还没有这个目录时是空的。这个任务自己存进去的不算。
func (r *offlineRun) taken(ctx context.Context, sub string) ([]string, error) {
	p := path.Join(r.p.Dst, sub)
	if r.FS.Bottom(p) == 0 { // 不是还没有这个目录，是整个存储都不在
		return nil, errors.New("目标所在的存储停用了，或者已经删掉")
	}
	items, missing, err := r.FS.ListPartial(ctx, p, true)
	if err = cmp.Or(err, missing); err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return nil, nil
		}
		if _, serr := r.FS.Stat(ctx, p); errors.Is(serr, driver.ErrNotFound) { // 有的存储列一个没有的目录时报别的错
			return nil, nil
		}
		return nil, err
	}
	mine := map[string]bool{}
	for _, f := range r.lay.Files[:min(r.cp.Sent, len(r.lay.Files))] {
		for p := f.To; p != "." && p != ""; p = path.Dir(p) { // 连同装着它的文件夹：漫画的一话存到一半，剩下的还放进去
			mine[p] = true
		}
	}
	var out []string
	for _, it := range items {
		if !mine[path.Join(sub, it.Name)] {
			out = append(out, it.Name)
		}
	}
	return out, nil
}

// open 打开任务目录。打不开时下好的留着；任务目录被换成了别的东西，里面就没有我们的了，清掉，重试时重新下载。
func (r *offlineRun) open() (*os.Root, error) {
	dir, err := offline.OpenDir(r.lay.Dir)
	if err == nil {
		return dir, nil
	}
	if fi, serr := os.Lstat(r.lay.Dir); serr == nil && !fi.IsDir() {
		return nil, cmp.Or(r.drop(r.lay.Dir), err)
	}
	r.forget(false)
	r.save()
	return nil, err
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
	dir, err := r.open()
	if err != nil {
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
			if r.p.Place == nil || r.p.Place.Kind == placeItem { // 作品放在自己的文件夹（Dst）里，通知和“最近新增”写那个文件夹
				top, _, _ := strings.Cut(f.To, "/")
				h.SetResult(top) // 存进去的文件，或者装着它们的目录
			}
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
	target := path.Join(r.p.Dst, f.To)
	if err := r.checkTarget(r.u, target, false); err != nil { // 里面的目录可能另有规则
		return err
	}
	return r.uploadLocal(ctx, dir, f.From, path.Dir(target), path.Base(target))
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
	if err := s.mkdirAll(ctx, dstDir); err != nil {
		return err
	}
	for try, n := 0, 0; ; try++ {
		as, i, release := s.claim(ctx, dstDir, name, n)
		_, err := s.FS.Put(ctx, dstDir, driver.Upload{Name: as, Size: fi.Size(), ModTime: fi.ModTime(), Reader: f})
		release()
		if !errors.Is(err, driver.ErrExists) || try == 2 {
			return err
		}
		// 刚才还没有，存的时候却说已经有了（别处刚放进来的，或者存储不分大小写）：换个名字再存。
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		n = i + 1
	}
}

// mkdirAll 逐级建目录。
func (s *Service) mkdirAll(ctx context.Context, dir string) error {
	s.making.Lock()
	defer s.making.Unlock()
	cur := "/"
	for _, seg := range strings.Split(strings.Trim(dir, "/"), "/") {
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
	return nil
}

// claims 记着离线下载正在往哪些路径存。存一个大文件要很久，这期间列目录看不到它：两个任务要存成同一个名字时，
// 不记着就都以为没人用，后存完的会盖掉先存完的。
type claims struct {
	mu sync.Mutex
	m  map[string]bool
}

func (c *claims) take(p string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m[p] {
		return false
	}
	if c.m == nil {
		c.m = map[string]bool{}
	}
	c.m[p] = true
	return true
}

func (c *claims) free(p string) {
	c.mu.Lock()
	delete(c.m, p)
	c.mu.Unlock()
}

// claim 从第 n 个编号起（0 是原名）在目录里找一个没人用的名字，占住它，存完要 release。返回用的是第几个编号。
func (s *Service) claim(ctx context.Context, dir, name string, n int) (as string, i int, release func()) {
	for i = n; i < n+1000; i++ {
		if as = name; i > 0 {
			as = Numbered(name, i)
		}
		p := path.Join(dir, as)
		key := strings.ToLower(p) // 有的存储不分大小写
		if !s.claims.take(key) {
			continue
		}
		if _, err := s.FS.Stat(ctx, p); err != nil { // 没有，或者看不了：看不了的存的时候会报错
			return as, i, func() { s.claims.free(key) }
		}
		s.claims.free(key)
	}
	return as, i, func() {}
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
