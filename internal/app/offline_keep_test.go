package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// tree 列出存进 /甲 的全部文件（相对路径，排好序）。
func tree(t *testing.T, e *env) []string {
	t.Helper()
	root := filepath.Join(e.dir, "a")
	out := []string{}
	noErr(t, filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	}))
	slices.Sort(out)
	return out
}

func (e *env) offline(p transfer.OfflineParams) int64 {
	e.t.Helper()
	p.V, p.URL = 1, "magnet:?xt=urn:btih:x"
	if p.Dst == "" {
		p.Dst = "/甲"
	}
	id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "离线下载", p)
	noErr(e.t, err)
	return id
}

// reboot 换一个新的任务管理器，像程序重启过一样。原来的先停掉。
func (e *env) reboot(quit context.CancelFunc, tools transfer.OfflineTools) context.CancelFunc {
	if quit != nil {
		quit()
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.tasks = task.New(ctx, e.db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	return cancel
}

func gone(p string) bool { _, err := os.Lstat(p); return os.IsNotExist(err) }

func (e *env) layout(id int64) (s string) {
	e.db.QueryRow(`SELECT layout FROM tasks WHERE id = ?`, id).Scan(&s)
	return s
}

// 有文件没存进网盘时，下好的要留着；修好以后点“重试”只补没存成的，不重新下载、不多存一份。
// 中间重启过、下载工具也不记得这个任务了，照样能补。
func TestOfflineKeepsUnsaved(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt", "集/二.txt", "三.txt", "集/四.txt"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	quit := e.reboot(nil, tools)
	block := filepath.Join(e.dir, "a", "集")
	noErr(t, os.WriteFile(block, []byte("占着这个名字的文件"), 0o644))
	id := e.offline(transfer.OfflineParams{})
	tk := e.wait(id)
	if tk.State != task.Failed || !strings.Contains(tk.Error, "有 2 个文件没存进去") || tk.DoneItems != 2 || tk.TotalItems != 4 || len(tk.Failures) != 2 {
		t.Fatalf("应该说清有几个没存进去：%s %q %d/%d %v", tk.State, tk.Error, tk.DoneItems, tk.TotalItems, tk.Failures)
	}
	dir := filepath.Join(tmp, "task-1")
	if gone(filepath.Join(dir, "集", "二.txt")) || gone(filepath.Join(dir, "集", "四.txt")) {
		t.Fatal("没存进去的，下好的要留着")
	}
	if _, removed, _ := tool.counts(); removed != 1 || tool.wiped != 0 {
		t.Fatalf("应该让下载工具忘掉这个任务（不再做种），但不删文件：移除 %d 次，其中连文件一起删的 %d 次", removed, tool.wiped)
	}

	// 还没修好就重试：仍然留着。
	noErr(t, e.tasks.Retry(id))
	if tk = e.wait(id); tk.State != task.Failed || len(tk.Failures) != 2 || gone(filepath.Join(dir, "集", "二.txt")) {
		t.Fatalf("还没修好时重试，应该照样留着：%s %q %v", tk.State, tk.Error, tk.Failures)
	}
	// 重启，修好，再重试。
	defer e.reboot(quit, tools)()
	noErr(t, os.Remove(block), e.tasks.Retry(id))
	tk = e.wait(id)
	want := []string{"一.txt", "三.txt", "集/二.txt", "集/四.txt"}
	slices.Sort(want)
	if tk.State != task.Succeeded || tk.DoneItems != 4 || tk.TotalItems != 4 || !slices.Equal(tree(t, e), want) {
		t.Fatalf("修好以后重试，应该只补没存成的：%s %q %d/%d，存下来的是 %v", tk.State, tk.Error, tk.DoneItems, tk.TotalItems, tree(t, e))
	}
	if added, _, _ := tool.counts(); added != 1 {
		t.Fatalf("不该重新下载：加了 %d 次", added)
	}
	if !gone(dir) || e.layout(id) != "" {
		t.Fatalf("都存好以后，临时文件和放置计划要清掉：%q", e.layout(id))
	}
}

// 存到一半重启：照数据库里的放置计划接着存，不用再问下载工具（它可能已经不记得了）。
func TestOfflineResumesFromLayout(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt", "二.txt"}, states: []offline.State{offline.Done}} // 工具里没有这个任务
	tmp, tools := offlineDir(t, e, tool)
	dir := filepath.Join(tmp, "task-1")
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, checkpoint, layout, done_items, created_at)
		VALUES (?, ?, ?, '', '{"v":1,"url":"magnet:?xt=urn:btih:x","dst":"/甲","place":{"kind":"movie","name":"别的"}}', '{"tool":"qbittorrent","handle":"1","sent":1}', json_object('v', 1, 'dir', ?, 'placed', json('true'),
		'files', json('[{"from":"一.txt","to":"甲.txt"},{"from":"二.txt","to":"乙.txt"},{"from":"三.txt","to":"丙.txt"}]')), 1, 1)`,
		transfer.KindOffline, task.Waiting, e.admin.ID, dir)
	noErr(t, err, os.MkdirAll(dir, 0o755))
	for _, f := range []string{"一.txt", "二.txt", "三.txt"} {
		noErr(t, os.WriteFile(filepath.Join(dir, f), []byte("内容："+f), 0o644))
	}
	e.put("/甲", "甲.txt", "内容：一.txt") // 重启之前存好的
	id, _ := res.LastInsertId()
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	tk := e.wait(id)
	want := []string{"丙.txt", "乙.txt", "甲.txt"}
	slices.Sort(want)
	if tk.State != task.Succeeded || tk.DoneItems != 3 || !slices.Equal(tree(t, e), want) {
		t.Fatalf("应该照计划接着存：%s %q %d，存下来的是 %v", tk.State, tk.Error, tk.DoneItems, tree(t, e))
	}
	if added, _, asked := tool.counts(); added != 0 || asked != 0 || !gone(dir) {
		t.Fatalf("不该再问下载工具：加了 %d 次，问了 %d 次", added, asked)
	}
}

// 有一个没存进去、还没存完就重启了：接着存后面的，那一个等人点“重试”，不能自己再存一遍却还算失败。
func TestOfflineResumeKeepsFailures(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	dir := filepath.Join(tmp, "task-1")
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, checkpoint, layout, created_at)
		VALUES (?, ?, ?, '', '{"v":1,"url":"magnet:?xt=urn:btih:x","dst":"/甲"}', '{"tool":"","handle":"","sent":1,"left":[0],"keep":true}', json_object('v', 1, 'dir', ?,
		'files', json('[{"from":"一.txt","to":"一.txt"},{"from":"二.txt","to":"二.txt"}]')), 1)`, transfer.KindOffline, task.Waiting, e.admin.ID, dir)
	noErr(t, err, os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "一.txt"), nil, 0o644), os.WriteFile(filepath.Join(dir, "二.txt"), nil, 0o644))
	id, _ := res.LastInsertId()
	_, err = e.db.Exec(`INSERT INTO task_failures(task_id, path, error) VALUES (?, '/一.txt', '空间不够')`, id)
	noErr(t, err)
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	if tk := e.wait(id); tk.State != task.Failed || len(tk.Failures) != 1 || !slices.Equal(tree(t, e), []string{"二.txt"}) || gone(filepath.Join(dir, "一.txt")) {
		t.Fatalf("重启后应该接着存后面的，没存进去的那个仍然留着：%s %q %v，存下来的是 %v", tk.State, tk.Error, tk.Failures, tree(t, e))
	}
	noErr(t, e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Succeeded || len(tree(t, e)) != 2 || !gone(dir) {
		t.Fatalf("重试应该补上那一个：%s %q，存下来的是 %v", tk.State, tk.Error, tree(t, e))
	}
}

// 留着的临时文件被人清掉了：重新下载，下完只补没存成的。
func TestOfflineKeptFilesLost(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt", "集/二.txt"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	block := filepath.Join(e.dir, "a", "集")
	noErr(t, os.WriteFile(block, nil, 0o644))
	id := e.offline(transfer.OfflineParams{})
	e.wait(id)
	noErr(t, os.RemoveAll(filepath.Join(tmp, "task-1")), os.Remove(block))
	// 这次下到的顺序不一样，还多了一个。
	tool.files = []string{"三.txt", "集/二.txt", "一.txt"}
	noErr(t, e.tasks.Retry(id))
	tk := e.wait(id)
	want := []string{"一.txt", "三.txt", "集/二.txt"}
	slices.Sort(want)
	if tk.State != task.Succeeded || tk.DoneItems != 3 || tk.TotalItems != 3 || !slices.Equal(tree(t, e), want) {
		t.Fatalf("重新下完应该只补没存成的：%s %q %d/%d，存下来的是 %v", tk.State, tk.Error, tk.DoneItems, tk.TotalItems, tree(t, e))
	}
	if added, _, _ := tool.counts(); added != 2 {
		t.Fatalf("应该重新下载一次：加了 %d 次", added)
	}
}

// 一部分没下到、一部分没存进去：先补没存进去的，再重试才重新下载，都不多存。
func TestOfflineUnsavedAndMissing(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt", "集/二.txt", "三.txt"}, miss: "三.txt", states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	block := filepath.Join(e.dir, "a", "集")
	noErr(t, os.WriteFile(block, nil, 0o644))
	id := e.offline(transfer.OfflineParams{})
	if tk := e.wait(id); tk.State != task.Failed || len(tk.Failures) != 2 || gone(filepath.Join(tmp, "task-1")) {
		t.Fatalf("应该留着没存进去的那个：%s %q %v", tk.State, tk.Error, tk.Failures)
	}
	noErr(t, os.Remove(block), e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Failed || len(tk.Failures) != 1 || !gone(filepath.Join(tmp, "task-1")) {
		t.Fatalf("只剩没下到的，不用再留：%s %q %v", tk.State, tk.Error, tk.Failures)
	}
	tool.miss = ""
	noErr(t, e.tasks.Retry(id))
	tk := e.wait(id)
	want := []string{"一.txt", "三.txt", "集/二.txt"}
	slices.Sort(want)
	if added, _, _ := tool.counts(); tk.State != task.Succeeded || added != 2 || !slices.Equal(tree(t, e), want) {
		t.Fatalf("应该重新下载、只补那一个：%s %q，加了 %d 次，存下来的是 %v", tk.State, tk.Error, added, tree(t, e))
	}
}

// 取消清理临时文件，保留已存记录。用户连目标文件也删了，下次重试应该从头补回来。
func TestOfflineCancelRebuildsDeleted(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt", "集/二.txt"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	block := filepath.Join(e.dir, "a", "集")
	noErr(t, os.WriteFile(block, nil, 0o644))
	id := e.offline(transfer.OfflineParams{})
	e.wait(id)
	noErr(t, os.RemoveAll(filepath.Join(tmp, "task-1"))) // 重新下载，这次一直下不完
	tool.mu.Lock()
	tool.states = []offline.State{offline.Downloading}
	before := tool.asked
	tool.mu.Unlock()
	noErr(t, e.tasks.Retry(id))
	eventually(t, "开始下载", func() bool { _, _, asked := tool.counts(); return asked > before })
	noErr(t, e.tasks.Cancel(id))
	if tk := e.wait(id); tk.State != task.Canceled || !gone(filepath.Join(tmp, "task-1")) || !strings.Contains(e.layout(id), `"recheck":true`) {
		t.Fatalf("取消应该清理临时文件，保留已存记录：%s %q", tk.State, e.layout(id))
	}
	noErr(t, os.Remove(block), os.Remove(filepath.Join(e.dir, "a", "一.txt")))
	tool.mu.Lock()
	tool.states = []offline.State{offline.Done}
	tool.mu.Unlock()
	noErr(t, e.tasks.Retry(id))
	want := []string{"一.txt", "集/二.txt"}
	if tk := e.wait(id); tk.State != task.Succeeded || tk.DoneItems != 2 || !slices.Equal(tree(t, e), want) {
		t.Fatalf("取消以后重试应该从头来：%s %q %d，存下来的是 %v", tk.State, tk.Error, tk.DoneItems, tree(t, e))
	}
}

// 种子里的文件夹名字首尾有空格：建出来的文件夹没有空格，里面的照样存得进去。
func TestOfflineSpacesInFolder(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{" 全集 /第一季 /一.txt", " 全集 /二.txt"}, states: []offline.State{offline.Done}}
	_, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	tk := e.wait(e.offline(transfer.OfflineParams{}))
	want := []string{"全集/第一季/一.txt", "全集/二.txt"}
	slices.Sort(want)
	if tk.State != task.Succeeded || !slices.Equal(tree(t, e), want) {
		t.Fatalf("%s %q %v，存下来的是 %v", tk.State, tk.Error, tk.Failures, tree(t, e))
	}
}

// 没存进去、留着的文件：任务删掉以后没有别的办法再用到，跟着清掉。别的任务的、旁边的不能动。
func TestOfflineDeleteDropsKept(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"集/一.txt"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	quit := e.reboot(nil, tools)
	noErr(t, os.WriteFile(filepath.Join(e.dir, "a", "集"), nil, 0o644))
	kept := func(id int64) string { return filepath.Join(tmp, "task-"+strconv.FormatInt(id, 10)) }
	var ids []int64
	for range 5 {
		id := e.offline(transfer.OfflineParams{})
		if tk := e.wait(id); tk.State != task.Failed || gone(kept(id)) {
			t.Fatalf("应该留着没存进去的：%s %q", tk.State, tk.Error)
		}
		ids = append(ids, id)
	}
	other := filepath.Join(tmp, "别人的")
	noErr(t, os.Mkdir(other, 0o755))
	left := func(want ...bool) {
		t.Helper()
		for i, w := range want {
			if gone(kept(ids[i])) == w {
				t.Errorf("第 %d 个任务留着的文件：还在 %v，应该是 %v", i+1, !w, w)
			}
		}
		if gone(other) {
			t.Error("不是任务的目录不能动")
		}
	}
	noErr(t, e.tasks.Delete(ids[0]))
	left(false, true, true, true, true)

	// 数据库里记的目录不是这个任务自己的：不动。
	_, err := e.db.Exec(`UPDATE tasks SET layout = json_set(layout, '$.dir', ?) WHERE id = ?`, other, ids[1])
	noErr(t, err, e.tasks.Delete(ids[1]))
	left(false, true, true, true, true)

	quit() // 下面的任务排着队就行，不让它们真的开始
	// 还在排队就取消。
	_, err = e.db.Exec(`UPDATE tasks SET state = ? WHERE id = ?`, task.Waiting, ids[2])
	noErr(t, err, e.tasks.Cancel(ids[2]))
	left(false, true, false, true, true)

	// 正在排队的不清，别人的不清，清掉的一起清。
	_, err = e.db.Exec(`UPDATE tasks SET state = ? WHERE id = ?`, task.Waiting, ids[3])
	noErr(t, err, e.tasks.ClearFinished(e.admin.ID+1))
	left(false, true, false, true, true)
	noErr(t, e.tasks.ClearFinished(e.admin.ID))
	left(false, true, false, true, false)
}

// 还没下完就失败的（工具不让登录了），任务从列表里删掉时，工具里的那个和下了一半的文件跟着删。工具里早就没有的不算没删掉。
func TestOfflineDeleteClearsTool(t *testing.T) {
	g := newGW(t)
	tool := &keepTool{files: []string{"一.txt"}, states: []offline.State{offline.Downloading}}
	tmp, tools := offlineDir(t, g.env, tool)
	defer g.reboot(nil, tools)()
	g.srv.Tasks = g.tasks
	admin := g.login("admin")
	half := func() (int64, string) { // 下到一半失败，返回任务和它的目录
		tool.mu.Lock()
		tool.fail = offline.ErrAuth
		tool.mu.Unlock()
		id := g.offline(transfer.OfflineParams{})
		dir := filepath.Join(tmp, "task-"+strconv.FormatInt(id, 10))
		if tk := g.wait(id); tk.State != task.Failed || gone(dir) {
			t.Fatalf("应该下到一半失败：%s %q", tk.State, tk.Error)
		}
		return id, dir
	}
	del := func(id int64) any {
		t.Helper()
		code, out := admin.do("DELETE", "/api/v1/tasks/"+strconv.FormatInt(id, 10), nil)
		if _, err := g.tasks.Get(id); code != 200 || err == nil {
			t.Fatalf("任务应该删掉：%d %v", code, out)
		}
		return out["warning"]
	}

	id, dir := half()
	if w := del(id); w != nil || tool.wiped != 1 || !gone(dir) {
		t.Fatalf("工具里的应该连文件一起删：%v，删了 %d 次", w, tool.wiped)
	}
	id, dir = half()
	tool.stuck = offline.ErrNotFound
	if w := del(id); w != nil || !gone(dir) {
		t.Fatalf("工具里已经没有的不用提醒：%v", w)
	}
	// 工具连不上：任务照样删，如实说。
	tool.stuck = errors.New("连不上 qBittorrent")
	id, dir = half()
	if w, _ := del(id).(string); !strings.Contains(w, "还有 1 个没删掉") || !strings.Contains(w, "连不上 qBittorrent") || !gone(dir) {
		t.Fatalf("没删掉要说清楚：%q", w)
	}
	half()
	half()
	if code, out := admin.do("POST", "/api/v1/tasks/clear", nil); code != 200 || !strings.Contains(out["warning"].(string), "还有 2 个没删掉") {
		t.Fatalf("清空时也要说：%d %v", code, out)
	}
	if left, _ := g.tasks.List(0); len(left) != 0 {
		t.Fatalf("都应该清掉：%d 个", len(left))
	}
}

// 取消的时候工具正好连不上：记着还欠一个，重新下载之前、或者任务删掉时再删。
func TestOfflineStrayRemovedLater(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt"}, states: []offline.State{offline.Downloading}}
	_, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	set := func(stuck error, st offline.State) {
		tool.mu.Lock()
		tool.stuck, tool.states = stuck, []offline.State{st}
		tool.mu.Unlock()
	}
	canceled := func(id int64) {
		t.Helper()
		_, _, before := tool.counts()
		eventually(t, "开始下载", func() bool { _, _, asked := tool.counts(); return asked > before })
		noErr(t, e.tasks.Cancel(id))
		if tk := e.wait(id); tk.State != task.Canceled || !strings.Contains(tk.Error, "可能还在下载") {
			t.Fatalf("应该取消并提示工具没清掉：%s %q", tk.State, tk.Error)
		}
	}
	down := errors.New("连不上")
	set(down, offline.Downloading)
	id := e.offline(transfer.OfflineParams{})
	canceled(id)
	noErr(t, e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Failed || !strings.Contains(tk.Error, "旧任务") {
		t.Fatalf("旧任务还没清掉就不能重新下载：%s %q", tk.State, tk.Error)
	}
	if added, _, _ := tool.counts(); added != 1 {
		t.Fatalf("新旧任务不能同时写入同一个目录，已经提交 %d 次", added)
	}
	set(nil, offline.Done)
	noErr(t, e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Succeeded || tool.wiped != 2 { // 上次欠的一个，这次存好以后的一个
		t.Fatalf("重试时应该先删掉上次欠的：%s %q，删了 %d 次", tk.State, tk.Error, tool.wiped)
	}

	set(down, offline.Downloading)
	id = e.offline(transfer.OfflineParams{})
	canceled(id)
	var left *task.Leftover
	if err := e.tasks.Delete(id); !errors.As(err, &left) || left.N != 1 {
		t.Fatalf("还是没删掉，要说：%v", err)
	}
	id = e.offline(transfer.OfflineParams{})
	canceled(id)
	set(nil, offline.Downloading)
	noErr(t, e.tasks.Delete(id))
	if tool.wiped != 3 {
		t.Fatalf("删任务时应该把欠的删掉：%d 次", tool.wiped)
	}
}

// 正在运行时误点一次重试不能清掉已记录的失败项，否则重启时会把存了一半的误当成全部存好。
func TestOfflineInvalidRetryPreservesFailures(t *testing.T) {
	e := newEnv(t)
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, created_at)
		VALUES (?, ?, ?, '离线下载', '{}', 0)`, transfer.KindOffline, task.Running, e.admin.ID)
	noErr(t, err)
	id, err := res.LastInsertId()
	noErr(t, err)
	_, err = e.db.Exec(`INSERT INTO task_failures(task_id, path, error) VALUES (?, '/甲/一.txt', '存储不可用')`, id)
	noErr(t, err)
	if err := e.tasks.Retry(id); err == nil {
		t.Fatal("运行中的任务不能重试")
	}
	tk, err := e.tasks.Get(id)
	noErr(t, err)
	if len(tk.Failures) != 1 || tk.State != task.Running {
		t.Fatalf("不应删掉失败记录：%+v", tk)
	}
}

// 没存进去的还占着多少，任务里要写着；重试存好、任务没了就不再写。还没下完的按下到的算。
func TestOfflineKeptSize(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"集/一.txt", "集/二.txt"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	quit := e.reboot(nil, tools)
	defer func() { quit() }()
	block := filepath.Join(e.dir, "a", "集")
	noErr(t, os.WriteFile(block, nil, 0o644))
	id := e.offline(transfer.OfflineParams{})
	size := int64(2 * len("内容：集/一.txt"))
	if tk := e.wait(id); tk.State != task.Failed || tk.Kept != size {
		t.Fatalf("应该写着占了 %d：%s %q %d", size, tk.State, tk.Error, tk.Kept)
	}
	noErr(t, os.Remove(block), e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Succeeded || tk.Kept != 0 {
		t.Fatalf("存好了就不占了：%s %q %d", tk.State, tk.Error, tk.Kept)
	}

	// 下到一半失败：文件先撑到了最后的大小，按下到的算。
	tool.mu.Lock()
	tool.states, tool.fail = []offline.State{offline.Downloading}, offline.ErrAuth
	tool.mu.Unlock()
	if tk := e.wait(e.offline(transfer.OfflineParams{})); tk.State != task.Failed || tk.Kept != 0 {
		t.Fatalf("一点都没下到，不该说占了地方：%s %q %d", tk.State, tk.Error, tk.Kept)
	}

	// 排队时取消：清掉了，不再写着。
	tool.mu.Lock()
	tool.states = []offline.State{offline.Done}
	tool.mu.Unlock()
	noErr(t, os.RemoveAll(block), os.WriteFile(block, nil, 0o644))
	id = e.offline(transfer.OfflineParams{})
	e.wait(id)
	quit() // 排着队就行，不让它真的开始
	_, err := e.db.Exec(`UPDATE tasks SET state = ? WHERE id = ?`, task.Waiting, id)
	noErr(t, err, e.tasks.Cancel(id))
	if tk, _ := e.tasks.Get(id); tk.State != task.Canceled || tk.Kept != 0 || !gone(filepath.Join(tmp, "task-"+strconv.FormatInt(id, 10))) {
		t.Fatalf("取消了就不占了：%s %d", tk.State, tk.Kept)
	}
}
