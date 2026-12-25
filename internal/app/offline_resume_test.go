package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// keepTool 是一个自己记着任务的外部工具（像 qBittorrent）：Lumibox 重启后任务还在。
type keepTool struct {
	mu      sync.Mutex
	files   []string
	miss    string          // 说下好了、其实没有的文件
	states  []offline.State // 每问一次用掉一个，剩最后一个时一直用它
	have    bool            // 工具里有这个任务
	fail    error           // 下一次问时给的错误，给一次就没了
	refuse  error           // 添加时给的错误
	pending string          // 已经送到、但没等到回话时的任务标识
	stuck   error           // 移除时给的错误，一直给
	sweep   chan string     // 第一次补删时通知测试，再等取消
	hold    chan struct{}   // 添加时收下任务以后，等它关上才回话
	added   int
	removed int
	wiped   int // 移除时要求连文件一起删的次数
	asked   int
}

func (k *keepTool) Slug() string                { return "qbittorrent" }
func (k *keepTool) Ready(context.Context) error { return nil }
func (k *keepTool) Add(ctx context.Context, _ offline.Source, dir string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.added++
	if k.refuse != nil {
		return k.pending, k.refuse
	}
	k.have = true
	if k.hold != nil {
		k.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-k.hold:
		}
		k.mu.Lock()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	for _, f := range k.files {
		if f == k.miss {
			continue
		}
		p := filepath.Join(dir, f)
		// Windows 的普通路径会自动去掉目录名末尾的半角空格。要按工具报告的原名建出测试文件。
		if runtime.GOOS == "windows" && strings.Contains(f, " /") {
			p = `\\?\` + p
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte("内容："+f), 0o644)); err != nil {
			return "", err
		}
	}
	return "1", nil
}
func (k *keepTool) Status(context.Context, string) (offline.Status, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked++
	if err := k.fail; err != nil {
		k.fail = nil
		return offline.Status{}, err
	}
	if !k.have {
		return offline.Status{}, offline.ErrNotFound
	}
	st := offline.Status{State: k.states[0], Error: "没有人做种"}
	if len(k.states) > 1 {
		k.states = k.states[1:]
	}
	if st.State == offline.Done {
		for _, f := range k.files {
			st.Files = append(st.Files, offline.File{Path: f, Size: 1})
		}
	}
	return st, nil
}
func (k *keepTool) Remove(ctx context.Context, handle string, files bool) error {
	k.mu.Lock()
	if ch := k.sweep; ch != nil {
		k.sweep = nil
		k.mu.Unlock()
		ch <- handle
		<-ctx.Done()
		return ctx.Err()
	}
	defer k.mu.Unlock()
	if k.stuck != nil {
		return k.stuck
	}
	if files {
		k.wiped++
	}
	k.have = false
	k.removed++
	return nil
}

func (k *keepTool) counts() (added, removed, asked int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.added, k.removed, k.asked
}

// offlineDir 建好离线下载目录，返回它和总是给出 tool 的工具选择函数。
func offlineDir(t *testing.T, e *env, tool offline.Tool) (string, transfer.OfflineTools) {
	tmp := offline.DefaultDir(filepath.Join(e.dir, "data"))
	noErr(t, os.MkdirAll(tmp, 0o755))
	return tmp, func(string, offline.Source) (offline.Tool, string, string, error) { return tool, tmp, "", nil }
}

// saved 列出存进 /甲 的文件。
func saved(t *testing.T, e *env) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(e.dir, "a"))
	noErr(t, err)
	out := []string{}
	for _, x := range ents {
		out = append(out, x.Name())
	}
	return out
}

func noErr(t *testing.T, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等了很久还没有%s", what)
}

// 程序退出（升级、重启）时，外部工具里没下完的任务和文件要留着，下次启动接着下。
func TestOfflineSurvivesRestart(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"影片.mkv"}, states: []offline.State{offline.Downloading}}
	tmp, tools := offlineDir(t, e, tool)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx, quit := context.WithCancel(e.ctx)
	first := task.New(ctx, e.db, log)
	e.xfer.RegisterOffline(first, 1, tools)
	id, err := first.Submit(transfer.KindOffline, e.admin.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
	noErr(t, err)
	eventually(t, "开始下载", func() bool { _, _, asked := tool.counts(); return asked > 0 })
	quit()
	time.Sleep(300 * time.Millisecond)
	if _, removed, _ := tool.counts(); removed != 0 {
		t.Fatal("程序退出时不能把外部工具里的任务删掉")
	}
	if _, err := os.Stat(filepath.Join(tmp, "task-1", "影片.mkv")); err != nil {
		t.Fatalf("程序退出时不能删下了一半的文件：%v", err)
	}

	// 整台机器一起重启时，工具要先检查一遍才知道已经下完了。
	tool.mu.Lock()
	tool.states = []offline.State{offline.Waiting, offline.Done}
	tool.mu.Unlock()
	// 关机期间迁移了临时目录。老任务仍在之前的目录下载，新目录里可能已经有同名的文件。
	other := t.TempDir()
	noErr(t, os.Mkdir(filepath.Join(other, "task-1"), 0o755))
	sentinel := filepath.Join(other, "task-1", "影片.mkv")
	noErr(t, os.WriteFile(sentinel, []byte("不能动"), 0o600))
	tools = func(string, offline.Source) (offline.Tool, string, string, error) { return tool, other, "", nil }
	e.tasks = task.New(e.ctx, e.db, log)
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	if tk := e.wait(id); tk.State != task.Succeeded || !slices.Equal(saved(t, e), []string{"影片.mkv"}) {
		t.Fatalf("重启后应该接着下完：%s %s，存下来的是 %v", tk.State, tk.Error, saved(t, e))
	}
	if added, removed, _ := tool.counts(); added != 1 || removed != 1 {
		t.Fatalf("应该只添加一次、最后删掉：添加 %d 次，删掉 %d 次", added, removed)
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "不能动" || e.read("/甲/影片.mkv") != "内容：影片.mkv" {
		t.Fatalf("重启应从原临时目录继续，不能改动新目录里的同名文件：%v %q", err, b)
	}
}

// 下载工具重启、更新，或者和 Lumibox 一起刚开机时会有一会儿连不上：过一会儿再问，不能马上算失败。
// 刚启动时也可能还没读完自己的任务列表，说一次“找不到”不能就当成任务没了、把下好的文件清掉。密码不对等也没用，马上说。
func TestOfflineToolAway(t *testing.T) {
	for _, c := range []struct {
		err   error
		state string
	}{{errors.New("connection refused"), task.Succeeded}, {offline.ErrNotFound, task.Succeeded}, {offline.ErrAuth, task.Failed}} {
		e := newEnv(t)
		tool := &keepTool{files: []string{"影片.mkv"}, states: []offline.State{offline.Done}, fail: c.err}
		_, tools := offlineDir(t, e, tool)
		e.xfer.RegisterOffline(e.tasks, 1, tools)
		id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
		noErr(t, err)
		if tk := e.wait(id); tk.State != c.state {
			t.Fatalf("工具报“%v”以后应该是 %s：%s %s", c.err, c.state, tk.State, tk.Error)
		}
		if added, _, _ := tool.counts(); added != 1 {
			t.Fatalf("工具报“%v”以后不该重新下：加了 %d 次", c.err, added)
		}
	}
}

// 存进网盘存到一半时重启：工具还没准备好时要等它，不能当成“没有文件”就算完成，把下好的删了；已经存好的不再存一遍。
func TestOfflineResumesUpload(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt", "二.txt"}, have: true, states: []offline.State{offline.Waiting, offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, checkpoint, created_at) VALUES (?, ?, ?, '', '{"v":1,"url":"magnet:?xt=urn:btih:x","dst":"/甲"}', '{"tool":"qbittorrent","handle":"1","sent":1}', 1)`,
		transfer.KindOffline, task.Waiting, e.admin.ID)
	noErr(t, err, os.Mkdir(filepath.Join(tmp, "task-1"), 0o755))
	for _, f := range tool.files {
		noErr(t, os.WriteFile(filepath.Join(tmp, "task-1", f), []byte("内容："+f), 0o644))
	}
	e.put("/甲", "一.txt", "内容：一.txt") // 重启之前存好的
	id, _ := res.LastInsertId()
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	tk := e.wait(id)
	got := saved(t, e)
	slices.Sort(got)
	if tk.State != task.Succeeded || !slices.Equal(got, []string{"一.txt", "二.txt"}) {
		t.Fatalf("应该接着存剩下的那个：%s %s，存下来的是 %v", tk.State, tk.Error, got)
	}
	if added, _, _ := tool.counts(); added != 0 {
		t.Fatal("不该重新下载")
	}
}

// 工具里已经没有这个任务了（内置下载的任务只在内存里，重启就没了）：清掉下了一半的，从头再下。
func TestOfflineRestartsLost(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"影片.mkv"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, checkpoint, created_at) VALUES (?, ?, ?, '', '{"v":1,"url":"https://example.com/x","dst":"/甲"}', '{"tool":"http","handle":"没了"}', 1)`,
		transfer.KindOffline, task.Waiting, e.admin.ID)
	noErr(t, err, os.Mkdir(filepath.Join(tmp, "task-1"), 0o755), os.WriteFile(filepath.Join(tmp, "task-1", "下了一半"), nil, 0o644))
	id, _ := res.LastInsertId()
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	if tk := e.wait(id); tk.State != task.Succeeded || !slices.Equal(saved(t, e), []string{"影片.mkv"}) {
		t.Fatalf("应该从头再下：%s %s，存下来的是 %v", tk.State, tk.Error, saved(t, e))
	}
	if _, err := os.Stat(filepath.Join(tmp, "task-1")); err == nil {
		t.Fatal("临时文件没清掉")
	}
}

// 重启以后第一次问，工具说找不到、再问又有了：接着用下好的，不能清掉从头再下。
func TestOfflineResumeNotFoundOnce(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"影片.mkv"}, states: []offline.State{offline.Done}, have: true, fail: offline.ErrNotFound}
	tmp, tools := offlineDir(t, e, tool)
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, checkpoint, created_at) VALUES (?, ?, ?, '', '{"v":1,"url":"https://example.com/x","dst":"/甲"}', '{"tool":"qbittorrent","handle":"1"}', 1)`,
		transfer.KindOffline, task.Waiting, e.admin.ID)
	noErr(t, err, os.Mkdir(filepath.Join(tmp, "task-1"), 0o755), os.WriteFile(filepath.Join(tmp, "task-1", "影片.mkv"), []byte("下好的"), 0o644))
	id, _ := res.LastInsertId()
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	tk := e.wait(id)
	if added, _, _ := tool.counts(); tk.State != task.Succeeded || added != 0 || !slices.Equal(saved(t, e), []string{"影片.mkv"}) {
		t.Fatalf("应该接着用下好的：%s %s，重新加了 %d 次，存下来的是 %v", tk.State, tk.Error, added, saved(t, e))
	}
}

// 有人点了取消：工具里的任务和临时文件都清掉。失败或取消以后点“重试”，从头再下。
func TestOfflineCancelAndRetry(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"影片.mkv"}, states: []offline.State{offline.Downloading}}
	tmp, tools := offlineDir(t, e, tool)
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
	noErr(t, err)
	eventually(t, "开始下载", func() bool { _, _, asked := tool.counts(); return asked > 0 })
	noErr(t, e.tasks.Cancel(id))
	if tk := e.wait(id); tk.State != task.Canceled {
		t.Fatalf("应该是已取消：%s", tk.State)
	}
	if _, removed, _ := tool.counts(); removed != 1 {
		t.Fatal("取消时要删掉工具里的任务")
	}
	if _, err := os.Stat(filepath.Join(tmp, "task-1")); err == nil {
		t.Fatal("取消时要清掉临时文件")
	}

	set := func(s offline.State) {
		tool.mu.Lock()
		tool.states = []offline.State{s}
		tool.mu.Unlock()
	}
	set(offline.Failed)
	noErr(t, e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Failed || tk.Error != "没有人做种" {
		t.Fatalf("取消以后重试，应该从头再下，这次报下载工具给的错：%s %q", tk.State, tk.Error)
	}
	set(offline.Done)
	tool.files, tool.miss = []string{"字幕.srt", "影片.mkv"}, "影片.mkv"
	noErr(t, e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Failed || tk.DoneItems != 1 || len(tk.Failures) != 1 {
		t.Fatalf("失败以后重试，应该从头再下，这次少一个文件：%s %q %+v", tk.State, tk.Error, tk)
	}
	// 少的那个没下到，留着别的也没用：清掉临时文件，再重试就重新下，已经存好的字幕不再存一份。
	if _, err := os.Stat(filepath.Join(tmp, "task-1")); err == nil {
		t.Fatal("没有值得留的，临时文件应该清掉")
	}
	tool.miss = ""
	noErr(t, e.tasks.Retry(id))
	tk := e.wait(id)
	got := saved(t, e)
	slices.Sort(got)
	if tk.State != task.Succeeded || tk.DoneItems != 2 || tk.TotalItems != 2 || !slices.Equal(got, []string{"字幕.srt", "影片.mkv"}) {
		t.Fatalf("少了文件以后重试，应该重新下、只补少的那个：%s %q %d/%d，存下来的是 %v", tk.State, tk.Error, tk.DoneItems, tk.TotalItems, got)
	}
}

// 正在交给下载工具时取消：工具可能已经收下了，要等到任务号再把它删掉，不能丢在那边自己下、没有人管。
func TestOfflineCancelWhileAdding(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{hold: make(chan struct{}), states: []offline.State{offline.Downloading}}
	tmp, tools := offlineDir(t, e, tool)
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
	noErr(t, err)
	eventually(t, "交给下载工具", func() bool { added, _, _ := tool.counts(); return added > 0 })
	noErr(t, e.tasks.Cancel(id))
	time.Sleep(50 * time.Millisecond)
	close(tool.hold)
	if tk := e.wait(id); tk.State != task.Canceled {
		t.Fatalf("应该是已取消：%s %q", tk.State, tk.Error)
	}
	if _, removed, _ := tool.counts(); removed != 1 {
		t.Error("下载工具已经收下的任务没有删掉")
	}
	if _, err := os.Stat(filepath.Join(tmp, "task-1")); err == nil {
		t.Error("临时目录没有清掉")
	}
}

// 第一次添加时回话丢了，重试清理旧任务期间又被取消。提示和补删记录都不能丢。
func TestOfflineCancelDuringSweep(t *testing.T) {
	e := newEnv(t)
	sweeping := make(chan string, 1)
	tool := &keepTool{pending: "tag:未确认", refuse: io.ErrUnexpectedEOF, sweep: sweeping}
	_, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	id := e.offline(transfer.OfflineParams{})
	if tk := e.wait(id); tk.State != task.Failed {
		t.Fatalf("没有收到回话应该失败：%s %q", tk.State, tk.Error)
	}
	noErr(t, e.tasks.Retry(id))
	select {
	case h := <-sweeping:
		if h != tool.pending {
			t.Fatalf("补删标识不对：%q", h)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("重试没有先补删")
	}
	noErr(t, e.tasks.Cancel(id))
	if tk := e.wait(id); tk.State != task.Canceled || !strings.Contains(tk.Error, "下载工具") {
		t.Fatalf("取消补删要提醒用户工具还没清掉：%s %q", tk.State, tk.Error)
	}
	noErr(t, e.tasks.Delete(id))
	if added, removed, _ := tool.counts(); added != 1 || removed != 1 {
		t.Fatalf("不能重新添加，删任务时还得补删，添加 %d 次，删除 %d 次", added, removed)
	}
}

// 下载工具不收的，也不留下空的临时目录。
func TestOfflineRefusedLeavesNothing(t *testing.T) {
	e := newEnv(t)
	tmp, tools := offlineDir(t, e, &keepTool{refuse: offline.ErrAuth})
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
	noErr(t, err)
	if tk := e.wait(id); tk.State != task.Failed || tk.Error != offline.ErrAuth.Error() {
		t.Fatalf("应该失败，写明是账号密码不对：%s %q", tk.State, tk.Error)
	}
	if _, err := os.Stat(filepath.Join(tmp, "task-1")); err == nil {
		t.Error("留下了空的临时目录")
	}
}
