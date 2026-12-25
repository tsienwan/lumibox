package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

func num(n int) *int { return &n }

// ferry 是一季的命名规则，存到 /甲/影视/群星渡口 (2023)。
func ferry() transfer.OfflineParams {
	return transfer.OfflineParams{Dst: "/甲/影视/群星渡口 (2023)", Place: &transfer.Place{Kind: "series", Name: "群星渡口", Season: num(1)}}
}

func sorted(s ...string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

// 带命名规则的一次放成标准的名字：不动下好的文件，也不多一层文件夹。
func TestOfflinePlace(t *testing.T) {
	for _, c := range []struct {
		name  string
		p     transfer.OfflineParams
		files []string
		want  []string
	}{
		{"电影", transfer.OfflineParams{Dst: "/甲/影视/雾港来信 (2021)", Place: &transfer.Place{Kind: "movie", Name: "雾港来信 (2021)"}},
			[]string{"Fog.2021/Fog.2021.mkv", "Fog.2021/Fog.2021.chs.srt", "Fog.2021/info.txt"},
			[]string{"影视/雾港来信 (2021)/雾港来信 (2021).mkv", "影视/雾港来信 (2021)/雾港来信 (2021).chs.srt", "影视/雾港来信 (2021)/info.txt"}},
		{"剧集", ferry(), []string{"群星渡口/第01集.mp4", "群星渡口/第02集.mp4", "群星渡口/说明.txt"},
			[]string{"影视/群星渡口 (2023)/Season 01/群星渡口 S01E01.mp4", "影视/群星渡口 (2023)/Season 01/群星渡口 S01E02.mp4", "影视/群星渡口 (2023)/说明.txt"}},
		{"漫画，图片文件夹", transfer.OfflineParams{Dst: "/甲/漫画/星港漫游 (林某)", Place: &transfer.Place{Kind: "comic", Name: "星港漫游", Author: "林某", Episode: num(1), EpisodeTo: num(2)}},
			[]string{"星港漫游/第01话/001.jpg", "星港漫游/第01话/002.jpg", "星港漫游/第02话/001.jpg", "星港漫游/招募.jpg"},
			[]string{"漫画/星港漫游 (林某)/星港漫游 Ch.001/001.jpg", "漫画/星港漫游 (林某)/星港漫游 Ch.001/002.jpg", "漫画/星港漫游 (林某)/星港漫游 Ch.002/001.jpg", "漫画/星港漫游 (林某)/招募.jpg"}},
		{"小说", transfer.OfflineParams{Dst: "/甲/小说/长夜行 (某某)", Place: &transfer.Place{Kind: "novel", Name: "长夜行", Author: "某某"}},
			[]string{"长夜行/epub/长夜行.epub", "长夜行/长夜行 精校版.txt", "长夜行/使用说明.txt"},
			[]string{"小说/长夜行 (某某)/长夜行 (某某).epub", "小说/长夜行 (某某)/长夜行 (某某).txt", "小说/长夜行 (某某)/Other/使用说明.txt"}},
		{"名字不动", transfer.OfflineParams{Dst: "/甲/影视/群星夜话", Place: &transfer.Place{Kind: "series", Name: "群星夜话", Keep: true}},
			[]string{"群星夜话 合集/第5期.mp4", "群星夜话 合集/花絮/a.mp4"}, []string{"影视/群星夜话/第5期.mp4", "影视/群星夜话/花絮/a.mp4"}},
		{"其他", transfer.OfflineParams{Dst: "/甲/书", Place: &transfer.Place{Kind: "item", Name: "雾港手册"}}, []string{"x.pdf"}, []string{"书/雾港手册.pdf"}},
		{"没有规则", transfer.OfflineParams{Dst: "/甲/影视"}, []string{"群星渡口/第01集.mp4", "说明.txt"}, []string{"影视/群星渡口/第01集.mp4", "影视/说明.txt"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			tool := &keepTool{files: c.files, states: []offline.State{offline.Done}}
			_, tools := offlineDir(t, e, tool)
			e.xfer.RegisterOffline(e.tasks, 1, tools)
			if tk := e.wait(e.offline(c.p)); tk.State != task.Succeeded || !slices.Equal(tree(t, e), sorted(c.want...)) {
				t.Fatalf("%s %q %v，存下来的是 %v", tk.State, tk.Error, tk.Failures, tree(t, e))
			}
			for i, f := range c.files {
				if got := e.read("/甲/" + c.want[i]); got != "内容："+f {
					t.Errorf("%s 的内容是 %q", c.want[i], got)
				}
			}
		})
	}
}

// 定名字的时候网盘连不上：下好的留着，不能当成目标是空的。恢复以后重试，照样是标准名，不重新下载。
func TestOfflinePlaceStorageDown(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"G/01.mkv"}, states: []offline.State{offline.Done}}
	tmp, tools := offlineDir(t, e, tool)
	quit := e.reboot(nil, tools)
	list, err := e.fs.ListStorages()
	noErr(t, err)
	i := slices.IndexFunc(list, func(s vfs.StorageView) bool { return s.MountPath == "/甲" })
	_, err = e.fs.SetStorageDisabled(e.ctx, list[i].ID, true)
	noErr(t, err)
	id := e.offline(ferry())
	if tk := e.wait(id); tk.State != task.Failed || !strings.Contains(tk.Error, "看不了目标目录里有什么") || gone(filepath.Join(tmp, "task-1", "G", "01.mkv")) {
		t.Fatalf("应该失败、留着下好的：%s %q", tk.State, tk.Error)
	}
	defer e.reboot(quit, tools)() // 工具也不记得了
	_, err = e.fs.SetStorageDisabled(e.ctx, list[i].ID, false)
	noErr(t, err, e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Succeeded || !slices.Equal(tree(t, e), []string{"影视/群星渡口 (2023)/Season 01/群星渡口 S01E01.mkv"}) {
		t.Fatalf("恢复以后重试应该存好：%s %q，存下来的是 %v", tk.State, tk.Error, tree(t, e))
	}
	if added, _, _ := tool.counts(); added != 1 {
		t.Fatalf("不该重新下载：加了 %d 次", added)
	}
}

// 存到一半失败，重启，工具也说找不到了，再重试：名字和第一次定的一样，只补没存成的，没有带编号的第二份。
func TestOfflinePlaceRetry(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"G/01.mkv", "G/S02E01.mkv", "G/01.srt"}, states: []offline.State{offline.Done}}
	_, tools := offlineDir(t, e, tool)
	quit := e.reboot(nil, tools)
	e.fs.Mkdir(e.ctx, "/甲", "影视")
	e.fs.Mkdir(e.ctx, "/甲/影视", "群星渡口 (2023)")
	e.fs.Mkdir(e.ctx, "/甲/影视/群星渡口 (2023)", "Season 01")
	e.put("/甲/影视/群星渡口 (2023)/Season 01", "群星渡口 S01E01.mp4", "以前的")
	// 目标目录能写，里面的一个季文件夹另有规则、不让写。
	u, err := e.auth.CreateUser("ming", "password1", auth.RoleUser, "/")
	noErr(t, err)
	rule := func(p, effect string) int64 {
		r, err := e.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: p, Actions: access.AllActions, Effect: effect})
		noErr(t, err)
		return r.ID
	}
	rule("/甲", "allow")
	deny := rule("/甲/影视/群星渡口 (2023)/Season 02", "deny")
	p := ferry()
	p.Place.Label = "2160p"
	p.V, p.URL = 1, "magnet:?xt=urn:btih:x"
	id, err := e.tasks.Submit(transfer.KindOffline, u.ID, "", p)
	noErr(t, err)
	if tk := e.wait(id); tk.State != task.Failed || tk.DoneItems != 2 || len(tk.Failures) != 1 || !strings.Contains(tk.Failures[0].Path, "S02E01") {
		t.Fatalf("不让写的季文件夹里的应该拦下来：%s %q %v", tk.State, tk.Error, tk.Failures)
	}
	if !strings.Contains(e.layout(id), `"placed":true`) {
		t.Fatalf("定好的名字要记下来，不能重试时再定一次：%s", e.layout(id))
	}
	defer e.reboot(quit, tools)()
	noErr(t, e.acc.DeleteRule(deny), e.tasks.Retry(id))
	want := []string{"Season 01/群星渡口 S01E01.mp4", "Season 01/群星渡口 S01E01 - 2160p.mkv", "Season 01/群星渡口 S01E01 - 2160p.srt", "Season 02/群星渡口 S02E01.mkv"}
	for i := range want {
		want[i] = "影视/群星渡口 (2023)/" + want[i]
	}
	if tk := e.wait(id); tk.State != task.Succeeded || !slices.Equal(tree(t, e), sorted(want...)) {
		t.Fatalf("重试应该只补那一个：%s %q，存下来的是 %v", tk.State, tk.Error, tree(t, e))
	}
	if added, _, _ := tool.counts(); added != 1 {
		t.Fatalf("不该重新下载：加了 %d 次", added)
	}
}

// 漫画的一话存到一半失败，下好的又被人清掉，重新下到的还多了一个：剩下的几页放回同一个文件夹，不另起一个“(2)”。
func TestOfflineComicRefill(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"x/第01话/1.jpg", "x/第01话/2.jpg", "x/第02话/1.jpg"}, states: []offline.State{offline.Done}, miss: "x/第01话/2.jpg"}
	_, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	id := e.offline(transfer.OfflineParams{Dst: "/甲/星港漫游", Place: &transfer.Place{Kind: "comic", Name: "星港漫游"}})
	if tk := e.wait(id); tk.State != task.Failed || len(tk.Failures) != 1 {
		t.Fatalf("应该有一页没存进去：%s %q %v", tk.State, tk.Error, tk.Failures)
	}
	tool.mu.Lock()
	tool.miss, tool.files = "", append(tool.files, "x/第03话/1.jpg")
	tool.mu.Unlock()
	noErr(t, e.tasks.Retry(id))
	want := []string{"星港漫游/星港漫游 Ch.001/1.jpg", "星港漫游/星港漫游 Ch.001/2.jpg", "星港漫游/星港漫游 Ch.002/1.jpg", "星港漫游/星港漫游 Ch.003/1.jpg"}
	if tk := e.wait(id); tk.State != task.Succeeded || !slices.Equal(tree(t, e), want) {
		t.Fatalf("%s %q %v，存下来的是 %v", tk.State, tk.Error, tk.Failures, tree(t, e))
	}
}

// slowDrive 像有的网盘：建目录是先看有没有、过一会儿再建，存文件也是先看、存完才出现。twins 数出同一个目录建了两次的。
type slowDrive struct{ *local.Local }

var twins atomic.Int32

func (d slowDrive) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if _, err := d.Local.Stat(ctx, driver.Ref{Path: path.Join(parent.Path, name)}); err == nil {
		return driver.Entry{}, driver.ErrExists
	}
	time.Sleep(50 * time.Millisecond)
	e, err := d.Local.Mkdir(ctx, parent, name)
	if errors.Is(err, driver.ErrExists) {
		twins.Add(1)
	}
	return e, err
}

func (d slowDrive) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if _, err := d.Local.Stat(ctx, driver.Ref{Path: path.Join(dir.Path, up.Name)}); err != nil && up.Name == "被抢.txt" {
		// 存着存着，别处先放了一个同名的进来。
		io.CopyN(io.Discard, up.Reader, 3)
		d.Local.Put(ctx, dir, driver.Upload{Name: up.Name, Size: 6, Reader: strings.NewReader("别的")})
		return driver.Entry{}, driver.ErrExists
	}
	up.Reader = io.MultiReader(readFunc(func([]byte) (int, error) { time.Sleep(100 * time.Millisecond); return 0, io.EOF }), up.Reader)
	return d.Local.Put(ctx, dir, up)
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func init() {
	driver.Register(driver.Info{Slug: "test-slow", Name: "慢的存储", Category: driver.CategoryLocal, Config: local.Config{}, NoCache: true,
		New: func() driver.Driver { return slowDrive{&local.Local{}} }})
}

// eachTool 按链接给出不同的文件：链接就是文件列表。
type eachTool struct {
	mu sync.Mutex
	n  int
	m  map[string][]string
}

func (x *eachTool) Slug() string                { return "qbittorrent" }
func (x *eachTool) Ready(context.Context) error { return nil }
func (x *eachTool) Add(_ context.Context, src offline.Source, dir string) (string, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.n++
	h, files := fmt.Sprint(x.n), strings.Split(src.URL, "|")
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(src.URL+"："+f), 0o644)); err != nil {
			return "", err
		}
	}
	if x.m == nil {
		x.m = map[string][]string{}
	}
	x.m[h] = files
	return h, nil
}
func (x *eachTool) Status(_ context.Context, h string) (offline.Status, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	st := offline.Status{State: offline.Done}
	for _, f := range x.m[h] {
		st.Files = append(st.Files, offline.File{Path: f})
	}
	return st, nil
}
func (x *eachTool) Remove(context.Context, string, bool) error { return nil }

// 几个任务同时往一个新文件夹里存：只建一个文件夹；要存成同一个名字时各占各的，谁也不盖掉谁。
func TestOfflinePlaceTogether(t *testing.T) {
	e := newEnv(t)
	e.storage("/慢", "test-slow", map[string]any{"root": filepath.Join(e.dir, "b")})
	_, tools := offlineDir(t, e, &eachTool{})
	e.xfer.RegisterOffline(e.tasks, 4, tools)
	twins.Store(0)
	var ids []int64
	for _, u := range []string{"01.mkv|a", "02.mkv", "甲/03.mkv", "乙/03.mkv", "被抢.txt"} {
		p := ferry()
		p.V, p.URL, p.Dst = 1, u, "/慢/影视/群星渡口 (2023)"
		if u == "被抢.txt" {
			p.Dst, p.Place = "/慢", nil
		}
		id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, u, p)
		noErr(t, err)
		ids = append(ids, id)
	}
	for _, id := range ids {
		if tk := e.wait(id); tk.State != task.Succeeded {
			t.Fatalf("%s 没存好：%s %q %v", tk.Title, tk.State, tk.Error, tk.Failures)
		}
	}
	if twins.Load() != 0 {
		t.Errorf("同一个文件夹建了两次")
	}
	var names, both []string
	items, err := e.fs.List(e.ctx, "/慢/影视/群星渡口 (2023)/Season 01", true)
	noErr(t, err)
	for _, it := range items {
		names = append(names, it.Name)
		if strings.Contains(it.Name, "E03") {
			both = append(both, e.read("/慢/影视/群星渡口 (2023)/Season 01/"+it.Name))
		}
	}
	if want := sorted("群星渡口 S01E01.mkv", "群星渡口 S01E02.mkv", "群星渡口 S01E03.mkv", "群星渡口 S01E03 (1).mkv"); !slices.Equal(sorted(names...), want) {
		t.Errorf("存下来的是 %v，应该是 %v", names, want)
	}
	if want := sorted("甲/03.mkv：甲/03.mkv", "乙/03.mkv：乙/03.mkv"); !slices.Equal(sorted(both...), want) {
		t.Errorf("同一集的两份都要在：%v", both)
	}
	if a, b := e.read("/慢/被抢.txt"), e.read("/慢/被抢 (1).txt"); a != "别的" || b != "被抢.txt：被抢.txt" {
		t.Errorf("名字被抢时应该换名、从头再存：%q %q", a, b)
	}
}

// 目标有同名文件时，给新文件加的编号不能把它放到另有写入限制的路径。
func TestOfflineNumberedPermissions(t *testing.T) {
	e := newEnv(t)
	tool := &keepTool{files: []string{"一.txt"}, states: []offline.State{offline.Done}}
	_, tools := offlineDir(t, e, tool)
	defer e.reboot(nil, tools)()
	e.put("/甲", "一.txt", "原有的")
	u, err := e.auth.CreateUser("ming", "password1", auth.RoleUser, "/")
	noErr(t, err)
	_, err = e.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/甲", Actions: access.AllActions, Effect: "allow"})
	noErr(t, err)
	deny, err := e.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/甲/一 (1).txt", Actions: access.AllActions, Effect: "deny"})
	noErr(t, err)
	id, err := e.tasks.Submit(transfer.KindOffline, u.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
	noErr(t, err)
	if tk := e.wait(id); tk.State != task.Failed || tk.Kept == 0 || !slices.Equal(saved(t, e), []string{"一.txt"}) {
		t.Fatalf("应保留被挡住的下载：%+v，存下来的是 %v", tk, saved(t, e))
	}
	noErr(t, e.acc.DeleteRule(deny.ID), e.tasks.Retry(id))
	if tk := e.wait(id); tk.State != task.Succeeded || e.read("/甲/一.txt") != "原有的" || e.read("/甲/一 (1).txt") != "内容：一.txt" {
		t.Fatalf("恢复权限后重试不应覆盖原件：%+v", tk)
	}
}

// 两个接口都收 place；写得不对的当场拒绝，一个任务都不建。令牌接口写明支持。
func TestOfflinePlaceAPI(t *testing.T) {
	g := newGW(t)
	tool := &keepTool{files: []string{"G/01.mkv"}, states: []offline.State{offline.Done}}
	_, tools := offlineDir(t, g.env, tool)
	g.xfer.RegisterOffline(g.tasks, 1, tools)
	admin := g.login("admin")
	if code, out := admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": "qbittorrent", "tools": []map[string]any{
		{"slug": "qbittorrent", "enabled": true, "config": map[string]any{"url": "http://192.0.2.1:8080"}}}}); code != 200 {
		t.Fatalf("保存设置失败：%v", out)
	}
	const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	count := func() (n int) { g.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n); return }
	post := func(place string, urls ...string) (int, map[string]any) {
		u, _ := json.Marshal(urls)
		return admin.do("POST", "/api/v1/fs/offline", `{"urls":`+string(u)+`,"dst":"/甲/影视/群星渡口 (2023)","place":`+place+`}`)
	}
	put := func(place string) (int, map[string]any) {
		return admin.do("PUT", "/api/v1/fs/offline/torrent?"+url.Values{"dst": {"/甲/影视/群星渡口 (2023)"}, "name": {"x.torrent"}, "place": {place}}.Encode(), "d4:infod4:name1:xee")
	}
	const good = `{"kind":"series","name":" 群星渡口 ","season":1}`
	for _, bad := range []string{`{}`, `{"kind":"tv","name":"a"}`, `{"kind":"movie","name":"../a"}`, `{"kind":"movie","name":""}`, `{"kind":"series","name":"a","season":100}`,
		`{"kind":"series","name":"a","season":"1"}`, `{"kind":"movie","name":"a","path":"/x"}`, `[]`, `{"kind":"movie","name":"a","label":"1/2"}`, `{"kind":"comic","name":"a","author":"b/c"}`, `{"kind":"item","name":"a","keep":true}`} {
		if code, out := post(bad, magnet); code != 400 {
			t.Errorf("应该拒绝 %s：%d %v", bad, code, out)
		}
		if code, out := put(bad); code != 400 {
			t.Errorf("种子那条也应该拒绝 %s：%d %v", bad, code, out)
		}
	}
	if code, _ := post(good, magnet, magnet); code != 400 {
		t.Errorf("带命名规则时一次只能一个链接：%d", code)
	}
	if n := count(); n != 0 {
		t.Fatalf("被拒绝的不能建任务：%d 个", n)
	}
	code, out := post(good, magnet)
	if code != 200 {
		t.Fatalf("提交失败：%v", out)
	}
	tk := g.wait(int64(out["tasks"].([]any)[0].(float64)))
	if tk.State != task.Succeeded || tk.Title != "离线下载 群星渡口" {
		t.Fatalf("%s %q %q", tk.State, tk.Error, tk.Title)
	}
	if code, out = put(`{"kind":"series","name":"群星渡口","season":2,"episode":3,"episode_to":4}`); code != 200 {
		t.Fatalf("提交种子失败：%v", out)
	}
	if tk = g.wait(int64(out["task"].(float64))); tk.State != task.Succeeded || tk.Title != "离线下载 群星渡口" {
		t.Fatalf("%s %q %q", tk.State, tk.Error, tk.Title)
	}
	if want := []string{"影视/群星渡口 (2023)/Season 01/群星渡口 S01E01.mkv", "影视/群星渡口 (2023)/Season 02/群星渡口 S02E03-E04.mkv"}; !slices.Equal(tree(t, g.env), want) {
		t.Fatalf("存下来的是 %v", tree(t, g.env))
	}
	if code, out = put(`{"kind":"comic","name":"群星渡口","author":" 林某 "}`); code != 200 { // 里面没有书：原样放着
		t.Fatalf("提交漫画失败：%v", out)
	}
	if tk = g.wait(int64(out["task"].(float64))); tk.State != task.Succeeded || !g.exists("/甲/影视/群星渡口 (2023)/01.mkv") {
		t.Fatalf("%s %q %v", tk.State, tk.Error, tree(t, g.env))
	}
	// 电影、剧集记的是它们自己的文件夹，不是“Season 01”，也不会一个都没记。
	g.wantRecent(admin, " |  | /甲/影视 1 群星渡口 (2023)")
	// null 和不写一样。
	if code, out = post("null", magnet); code != 200 {
		t.Fatalf("place 为 null 时应该照常：%v", out)
	}

	// 一个下载工具都没启用时也要说支持：不能看工具列表。
	admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": "", "tools": []map[string]any{{"slug": "qbittorrent", "enabled": false, "config": map[string]any{"url": "http://192.0.2.1:8080"}}}})
	api, _ := g.token(g.admin, true, "/甲")
	if code, body := api("GET", "/token"); code != 200 || !strings.Contains(body, `"offline_place":1`) {
		t.Fatalf("令牌接口应该写明支持整理名字：%d %s", code, body)
	}
}

// 内置下载：下好以后存失败，重启以后内存里的任务没了，重试也不用再去网站上下一遍。
func TestOfflineBuiltinRetryAfterRestart(t *testing.T) {
	g := newGW(t)
	var hits atomic.Int32
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			hits.Add(1)
		}
		io.WriteString(w, "网页")
	}))
	defer web.Close()
	admin := g.login("admin")
	if code, out := admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": "http", "tools": []map[string]any{
		{"slug": "http", "enabled": true, "config": map[string]any{"allow_private": true}}}}); code != 200 {
		t.Fatalf("保存设置失败：%v", out)
	}
	quit := g.reboot(nil, g.srv.OfflineTool)
	block := filepath.Join(g.dir, "a", "影视")
	noErr(t, os.WriteFile(block, nil, 0o644))
	p := transfer.OfflineParams{V: 1, URL: web.URL + "/a.bin", Dst: "/甲/影视"}
	id, err := g.tasks.Submit(transfer.KindOffline, g.admin.ID, "", p)
	noErr(t, err)
	if tk := g.wait(id); tk.State != task.Failed {
		t.Fatalf("应该没存进去：%s", tk.State)
	}
	n := hits.Load()
	defer g.reboot(quit, g.srv.OfflineTool)()
	noErr(t, os.Remove(block), g.tasks.Retry(id))
	if tk := g.wait(id); tk.State != task.Succeeded || g.read("/甲/影视/a.bin") != "网页" || hits.Load() != n {
		t.Fatalf("重试应该直接存下好的：%s %q，又下了 %d 次", tk.State, tk.Error, hits.Load()-n)
	}
}
