package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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
	states  []offline.State // 每问一次用掉一个，剩最后一个时一直用它
	have    bool            // 工具里有这个任务
	added   int
	removed int
	asked   int
}

func (k *keepTool) Slug() string                { return "qbittorrent" }
func (k *keepTool) Ready(context.Context) error { return nil }
func (k *keepTool) Add(_ context.Context, _ offline.Source, dir string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.added++
	k.have = true
	for _, f := range k.files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("内容："+f), 0o644); err != nil {
			return "", err
		}
	}
	return "1", nil
}
func (k *keepTool) Status(context.Context, string) (offline.Status, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked++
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
func (k *keepTool) Remove(context.Context, string, bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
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
	e.tasks = task.New(e.ctx, e.db, log)
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	if tk := e.wait(id); tk.State != task.Succeeded || !slices.Equal(saved(t, e), []string{"影片.mkv"}) {
		t.Fatalf("重启后应该接着下完：%s %s，存下来的是 %v", tk.State, tk.Error, saved(t, e))
	}
	if added, removed, _ := tool.counts(); added != 1 || removed != 1 {
		t.Fatalf("应该只添加一次、最后删掉：添加 %d 次，删掉 %d 次", added, removed)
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
