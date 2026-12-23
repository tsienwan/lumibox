package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
	"github.com/tsienwan/lumibox/internal/vfs"
)

type schedEnv struct {
	*gwEnv
	c *client
}

var nightly = map[string]any{"every": "day", "at": "03:00", "tz": "Asia/Shanghai"}

// save 保存一个定时任务，返回编号。
func (g *schedEnv) save(id int, kind string, params map[string]any, more ...any) int {
	g.t.Helper()
	body := map[string]any{"kind": kind, "when": nightly, "params": params, "enabled": true}
	for i := 0; i+1 < len(more); i += 2 {
		body[more[i].(string)] = more[i+1]
	}
	method, p := "POST", "/api/v1/admin/schedules"
	if id != 0 {
		method, p = "PUT", fmt.Sprintf("%s/%d", p, id)
	}
	code, out := g.c.do(method, p, body)
	if code != 200 {
		g.t.Fatalf("保存失败：%d %v", code, out)
	}
	list := out["items"].([]any)
	if id != 0 {
		return id
	}
	return int(list[len(list)-1].(map[string]any)["id"].(float64))
}

// run 立即跑一次，等它结束，返回结果和错误。
func (g *schedEnv) run(id int) (state, result, errText string) {
	g.t.Helper()
	if code, out := g.c.do("POST", fmt.Sprintf("/api/v1/admin/schedules/%d/run", id), nil); code != 200 {
		g.t.Fatalf("%d %v", code, out)
	}
	for i := 0; i < 500; i++ {
		_, out := g.c.do("GET", "/api/v1/admin/schedules", nil)
		for _, x := range out["items"].([]any) {
			m := x.(map[string]any)
			if int(m["id"].(float64)) != id || m["last_end"].(float64) == 0 || m["last_state"] == "waiting" || m["last_state"] == "running" {
				continue
			}
			return m["last_state"].(string), m["last_result"].(string), m["last_error"].(string)
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.t.Fatal("一直没有结束")
	return
}

func newSched(t *testing.T) *schedEnv {
	g := newGW(t)
	return &schedEnv{g, g.login("admin")}
}

func (g *schedEnv) write(p, content string, at time.Time) {
	g.t.Helper()
	f := filepath.Join(g.dir, filepath.FromSlash(p))
	os.MkdirAll(filepath.Dir(f), 0o755)
	if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
		g.t.Fatal(err)
	}
	os.Chtimes(f, at, at)
}

func (g *schedEnv) want(id int, state, result, errPart string) {
	g.t.Helper()
	s, r, e := g.run(id)
	if s != state || r != result || !strings.Contains(e, errPart) {
		g.t.Fatalf("得到 %s %q %q，应该是 %s %q %q", s, r, e, state, result, errPart)
	}
}

func TestSyncOneWay(t *testing.T) {
	g := newSched(t)
	old := time.Now().Add(-48 * time.Hour)
	g.write("a/照片/1.txt", "一", old)
	g.write("a/照片/深/2.txt", "二二", old)
	g.write("b/存/自己的.txt", "别动", old)
	id := g.save(0, "sync", map[string]any{"src": "/甲/照片", "dst": "/乙/存"})
	g.want(id, "succeeded", "新增 2 个，更新 0 个", "")
	if g.read("/乙/存/深/2.txt") != "二二" || g.read("/乙/存/自己的.txt") != "别动" {
		t.Fatal("内容不对")
	}
	g.want(id, "succeeded", "没有变化", "")

	// 目标的时间不准（很多网盘存的是上传时间，或者带时区偏差）：源没变就不重复传。
	early := old.Add(-10 * time.Hour)
	os.Chtimes(filepath.Join(g.dir, "b", "存", "1.txt"), early, early)
	g.want(id, "succeeded", "没有变化", "")
	// 源改了（大小没变），目标的时间比它新，也要更新。
	g.write("a/照片/1.txt", "乙", old.Add(time.Hour))
	now := time.Now()
	os.Chtimes(filepath.Join(g.dir, "b", "存", "1.txt"), now, now)
	g.want(id, "succeeded", "新增 0 个，更新 1 个", "")
	if g.read("/乙/存/1.txt") != "乙" {
		t.Error("没有更新")
	}
	// 源里删掉的，默认不删目标。
	g.remove(g.c, true, "/甲/照片/深")
	g.want(id, "succeeded", "没有变化", "")
	if !g.exists("/乙/存/深/2.txt") {
		t.Error("默认不该删目标")
	}

	// 一边是文件一边是目录：报出来，不动它。
	g.write("a/照片/自己的.txt/x.txt", "x", old)
	g.want(id, "failed", "没有变化", "一边是文件")
	if g.read("/乙/存/自己的.txt") != "别动" {
		t.Error("被改了")
	}
}

func TestSyncMirror(t *testing.T) {
	g := newSched(t)
	old := time.Now().Add(-48 * time.Hour)
	g.write("a/源/1.txt", "1", old)
	g.write("a/源/2.txt", "2", old)
	g.write("b/镜/旧/a.txt", "a", old)
	g.write("b/镜/旧/b.txt", "b", old)
	g.write("b/镜/c.txt", "c", old)
	p := map[string]any{"src": "/甲/源", "dst": "/乙/镜", "mirror": true, "max_delete": 2}
	id := g.save(0, "sync", p)
	// 多出来 3 个文件，上限是 2：该传的照传，一个都不删。
	g.want(id, "failed", "新增 2 个，更新 0 个", "多出来 3 个文件，超过一次最多删 2 个")
	if !g.exists("/乙/镜/c.txt") || !g.exists("/乙/镜/旧/a.txt") {
		t.Fatal("超过上限还是删了")
	}
	p["max_delete"] = 3
	g.save(id, "sync", p)
	g.want(id, "succeeded", "新增 0 个，更新 0 个，删除 2 项", "")
	if g.exists("/乙/镜/c.txt") || g.exists("/乙/镜/旧") {
		t.Fatal("没有删")
	}
	if rows := g.trash(g.c); len(rows) != 2 {
		t.Fatalf("应该都在回收站里：%+v", rows)
	}
	var auto []actRow
	for _, r := range g.activity(g.c, "?group=file") {
		if r.via == "system" {
			auto = append(auto, r)
		}
	}
	if len(auto) != 1 || auto[0].action != "file.trash" || auto[0].n != 2 || auto[0].user != "admin" {
		t.Errorf("操作记录：%+v", auto)
	}

	// 源目录空了（多半是硬盘没挂上），不能把目标也清空。
	os.Rename(filepath.Join(g.dir, "a", "源"), filepath.Join(g.dir, "a", "藏"))
	os.Mkdir(filepath.Join(g.dir, "a", "源"), 0o755)
	g.want(id, "failed", "没有变化", "源目录是空的")
	// 源整个不见了也一样。
	os.Remove(filepath.Join(g.dir, "a", "源"))
	g.want(id, "failed", "没有变化", "")
	if !g.exists("/乙/镜/1.txt") || !g.exists("/乙/镜/2.txt") {
		t.Fatal("目标被清掉了")
	}
	os.Rename(filepath.Join(g.dir, "a", "藏"), filepath.Join(g.dir, "a", "源"))

	// 只差大小写的不算多出来的。
	g.write("b/镜/README.md", "r", old)
	g.write("a/源/readme.md", "r", old)
	if s, _, e := g.run(id); s != "succeeded" {
		t.Errorf("%s %s", s, e)
	}
	if !g.exists("/乙/镜/README.md") && !g.exists("/乙/镜/readme.md") {
		t.Error("只差大小写的被删了")
	}
	if n := len(g.trash(g.c)); n != 2 {
		t.Errorf("回收站里多了东西：%d", n)
	}

	// 源里挂着的存储停用了：它的内容看不见，不能当成删掉了。
	g.write("b/镜/多余.txt", "x", old)
	os.MkdirAll(filepath.Join(g.dir, "c"), 0o755)
	g.storage("/甲/源/盘", "local", map[string]any{"root": filepath.Join(g.dir, "c")})
	l, _ := g.fs.ListStorages()
	for _, s := range l {
		if s.MountPath == "/甲/源/盘" {
			g.fs.SetStorageDisabled(g.ctx, s.ID, true)
		}
	}
	g.want(id, "failed", "没有变化", "停用了或者连不上")
	if !g.exists("/乙/镜/多余.txt") {
		t.Error("不该删")
	}
}

func TestScheduleChecks(t *testing.T) {
	g := newSched(t)
	g.fs.Mkdir(g.ctx, "/甲", "子")
	off := vfs.TrashOff
	l, _ := g.fs.ListStorages()
	for _, s := range l {
		if s.MountPath == "/乙" {
			if _, err := g.fs.UpdateStorage(g.ctx, s.ID, vfs.StorageInput{MountPath: s.MountPath, Driver: s.Driver, Config: s.Config, Trash: &off}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		kind   string
		params map[string]any
		want   string
	}{
		{"sync", map[string]any{"src": "/甲", "dst": "/甲/子"}, "一个在另一个里面"},
		{"sync", map[string]any{"src": "/甲/子", "dst": "/甲"}, "一个在另一个里面"},
		{"sync", map[string]any{"src": "/甲", "dst": "/甲"}, "同一个目录"},
		{"sync", map[string]any{"src": "/甲", "dst": ""}, "请选择目录"},
		{"sync", map[string]any{"src": "/甲", "dst": "/乙/没有"}, ""},
		{"sync", map[string]any{"src": "/甲", "dst": "/乙", "mirror": true, "max_delete": 0}, "一次最多删几个"},
		{"sync", map[string]any{"src": "/甲", "dst": "/乙", "mirror": true, "max_delete": 10}, "没有开回收站"},
		{"backup", map[string]any{"dst": "/乙", "keep": 3}, "请填写备份口令"},
		{"backup", map[string]any{"dst": "/乙", "keep": 0}, "份数"},
		{"shell", map[string]any{}, "不认识"},
	} {
		code, out := g.c.do("POST", "/api/v1/admin/schedules", map[string]any{"kind": c.kind, "when": nightly, "params": c.params, "enabled": true})
		if code == 200 || !strings.Contains(fmt.Sprint(out), c.want) {
			t.Errorf("%s %v：%d %v", c.kind, c.params, code, out)
		}
	}
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	bob := g.login("bob")
	for _, m := range []string{"GET", "POST"} {
		if code, _ := bob.do(m, "/api/v1/admin/schedules", map[string]any{}); code != 403 {
			t.Errorf("普通用户 %s：%d", m, code)
		}
	}

	// 保存它的管理员不再是管理员，就不替他跑。
	id := g.save(0, "index", map[string]any{"paths": []string{"/甲"}})
	g.want(id, "succeeded", "", "")
	boss, _ := g.auth.CreateUser("boss", "password1", auth.RoleAdmin, "/")
	c2 := g.login("boss")
	if code, out := g.c.do("PUT", fmt.Sprintf("/api/v1/admin/users/%d", g.admin.ID), map[string]any{"name": "admin", "role": "user", "root": "/"}); code != 200 {
		// 不能给自己降级时由另一个管理员来做。
		if code, out = c2.do("PUT", fmt.Sprintf("/api/v1/admin/users/%d", g.admin.ID), map[string]any{"name": "admin", "role": "user", "root": "/"}); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
	}
	if code, out := c2.do("POST", fmt.Sprintf("/api/v1/admin/schedules/%d/run", id), nil); code != 400 || !strings.Contains(fmt.Sprint(out), "不再是管理员") {
		t.Errorf("%d %v", code, out)
	}
	_ = boss
}

// 根目录不是 / 的管理员：接口给出的参数原样交回去要存得进去，目录不能变；根目录外面的照旧不让用。
func TestScheduleRootedAdmin(t *testing.T) {
	g := newSched(t)
	g.write("a/照片/1.txt", "一", time.Now().Add(-time.Hour))
	g.fs.Mkdir(g.ctx, "/甲", "存")
	if _, err := g.auth.CreateUser("sub", "password1", auth.RoleAdmin, "/甲"); err != nil {
		t.Fatal(err)
	}
	sub := &schedEnv{g.gwEnv, g.login("sub")}
	params := func(id int) map[string]any {
		_, out := sub.c.do("GET", "/api/v1/admin/schedules", nil)
		for _, x := range out["items"].([]any) {
			if m := x.(map[string]any); int(m["id"].(float64)) == id {
				return m["params"].(map[string]any)
			}
		}
		t.Fatalf("没有 %d", id)
		return nil
	}
	sync := g.save(0, "sync", map[string]any{"src": "/甲/照片", "dst": "/甲/存"})
	back := g.save(0, "backup", map[string]any{"dst": "/甲/存", "keep": 2}, "passphrase", "night-pass-2026")
	// 停用、启用和改时间都是把整条交回去；多存几次也不能越拼越长。
	for range 2 {
		sub.save(sync, "sync", params(sync))
		sub.save(back, "backup", params(back))
	}
	if p := params(sync); p["src"] != "/甲/照片" || p["dst"] != "/甲/存" {
		t.Errorf("同步的目录变了：%v", p)
	}
	if p := params(back); p["dst"] != "/甲/存" {
		t.Errorf("备份的目录变了：%v", p)
	}
	if code, r := g.preview(sub.c, sync, params(sync)); code != 200 || part(r, "add") != "1 3 1.txt" {
		t.Errorf("预演：%d %v", code, r)
	}
	sub.want(sync, "succeeded", "新增 1 个，更新 0 个", "")
	for _, dst := range []string{"/乙", "/", "/甲/../乙", "/甲乙"} {
		code, out := sub.c.do("POST", "/api/v1/admin/schedules", map[string]any{"kind": "backup", "when": nightly, "enabled": true,
			"params": map[string]any{"dst": dst, "keep": 2}, "passphrase": "night-pass-2026"})
		if code != 403 {
			t.Errorf("根目录外面的 %s：%d %v", dst, code, out)
		}
	}
}

func TestScheduledBackup(t *testing.T) {
	g := newSched(t)
	g.fs.Mkdir(g.ctx, "/乙", "备份")
	g.put("/乙/备份", "lumibox-backup-20200101-000000Z.zip", "别的面板存的")
	id := g.save(0, "backup", map[string]any{"dst": "/乙/备份", "keep": 2}, "passphrase", "night-pass-2026")
	names := []string{}
	for i := 0; i < 3; i++ {
		s, name, e := g.run(id)
		if s != "succeeded" {
			t.Fatalf("%s %s", s, e)
		}
		names = append(names, name)
		time.Sleep(1100 * time.Millisecond) // 文件名精确到秒
	}
	if g.exists("/乙/备份/"+names[0]) || !g.exists("/乙/备份/"+names[1]) || !g.exists("/乙/备份/"+names[2]) {
		t.Errorf("应该只留最近两份：%v", names)
	}
	if !g.exists("/乙/备份/lumibox-backup-20200101-000000Z.zip") {
		t.Error("不是自己存的被删了")
	}
	// 存下来的确实能还原，并且口令不出现在接口里。
	f, err := os.Open(filepath.Join(g.dir, "b", "备份", names[2]))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, _ := f.Stat()
	if _, err := backup.Stage(f, fi.Size(), "wrong-pass-1", t.TempDir()); err == nil {
		t.Error("口令不对也能还原")
	}
	if _, err := backup.Stage(f, fi.Size(), "night-pass-2026", t.TempDir()); err != nil {
		t.Error(err)
	}
	if _, out := g.c.do("GET", "/api/v1/admin/schedules", nil); strings.Contains(fmt.Sprint(out), "night-pass") {
		t.Error("接口回显了口令")
	}
	left, _ := filepath.Glob(filepath.Join(g.dir, "data", "tmp-backup", "*"))
	if len(left) != 0 {
		t.Errorf("数据目录里留下了临时文件：%v", left)
	}
	// 改设置时口令留空不改；换了目录，原来的备份留在原处。
	g.save(id, "backup", map[string]any{"dst": "/甲", "keep": 1})
	if s, _, e := g.run(id); s != "succeeded" {
		t.Errorf("%s %s", s, e)
	}
	if !g.exists("/乙/备份/"+names[1]) || !g.exists("/乙/备份/"+names[2]) {
		t.Error("换目录后不该动原来的")
	}
	if code, _ := g.c.do("DELETE", fmt.Sprintf("/api/v1/admin/schedules/%d", id), nil); code != 200 {
		t.Error(code)
	}
	if g.sec.Has(fmt.Sprintf("schedule/%d/passphrase", id)) {
		t.Error("删除后口令还在")
	}
}

// preview 预演一次同步，返回结果（最后一行）。
func (g *schedEnv) preview(c *client, id int, params map[string]any) (int, map[string]any) {
	g.t.Helper()
	b, _ := json.Marshal(map[string]any{"id": id, "params": params})
	req, _ := http.NewRequest("POST", c.base+"/api/v1/admin/schedules/preview", bytes.NewReader(b))
	req.Header.Set("Origin", c.base)
	resp, err := c.c.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	var last map[string]any
	for dec := json.NewDecoder(resp.Body); ; {
		var v map[string]any
		if dec.Decode(&v) != nil {
			break
		}
		last = v
	}
	if r, ok := last["result"].(map[string]any); ok {
		return resp.StatusCode, r
	}
	return resp.StatusCode, last
}

// part 把预演里的一类写成“个数 字节数 路径…”。
func part(r map[string]any, k string) string {
	p, _ := r[k].(map[string]any)
	s := fmt.Sprint(p["files"], " ", p["bytes"])
	for _, it := range p["items"].([]any) {
		s += " " + it.(map[string]any)["path"].(string)
	}
	return s
}

func TestSyncExclude(t *testing.T) {
	g := newSched(t)
	old := time.Now().Add(-48 * time.Hour)
	for _, f := range []string{"1.txt", "1.tmp", "缓存/x", "深/缓存/y", "深/2.txt"} {
		g.write("a/源/"+f, "新", old)
	}
	// 目标里：排除的留着，多出来的目录里有排除的东西时只删旁边的。
	for _, f := range []string{"自己.TMP", "缓存/旧", "旧目录/a.txt", "旧目录/深/b.tmp", "旧目录/空/c.txt"} {
		g.write("b/镜/"+f, "旧", old)
	}
	p := map[string]any{"src": "/甲/源", "dst": "/乙/镜", "mirror": true, "max_delete": 10, "exclude": []string{"# 不要的", "*.tmp", "缓存/"}}
	code, r := g.preview(g.c, 0, p)
	if code != 200 || part(r, "add") != "2 6 深/2.txt 1.txt" || part(r, "update") != "0 0" || part(r, "delete") != "2 6 旧目录/空 旧目录/a.txt" || r["dirs"].(float64) != 1 || r["why"] != "" {
		t.Fatalf("预演：%d %v", code, r)
	}
	if g.exists("/乙/镜/1.txt") || !g.exists("/乙/镜/旧目录/a.txt") {
		t.Fatal("预演不该动文件")
	}
	id := g.save(0, "sync", p)
	g.want(id, "succeeded", "新增 2 个，更新 0 个，删除 2 项", "")
	for f, want := range map[string]bool{"1.txt": true, "深/2.txt": true, "1.tmp": false, "缓存/x": false, "深/缓存": false,
		"自己.TMP": true, "缓存/旧": true, "旧目录/深/b.tmp": true, "旧目录/a.txt": false, "旧目录/空": false} {
		if g.exists("/乙/镜/"+f) != want {
			t.Errorf("%s 在不在目标里应该是 %v", f, want)
		}
	}
	g.want(id, "succeeded", "没有变化", "")
	// 源里只剩排除的东西，和空目录一样，不删目标。
	g.remove(g.c, true, "/甲/源/1.txt", "/甲/源/深/2.txt", "/甲/源/深/缓存", "/甲/源/深")
	g.want(id, "failed", "没有变化", "源目录是空的")

	p["exclude"] = []string{"!1.txt"}
	if code, out := g.preview(g.c, id, p); code != 400 || !strings.Contains(fmt.Sprint(out), "排除规则") {
		t.Errorf("写错的规则：%d %v", code, out)
	}
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	if code, _ := g.preview(g.login("bob"), 0, p); code != 403 {
		t.Errorf("普通用户能预演：%d", code)
	}
}

// 一次要删的太多时停下来，看过之后同意的是哪些就只删哪些。
func TestSyncHeld(t *testing.T) {
	g := newSched(t)
	got := make(chan string, 20)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got <- fmt.Sprint(m["title"])
	}))
	defer hook.Close()
	g.c.do("PUT", "/api/v1/admin/notify/webhook", map[string]any{"enabled": true, "config": map[string]string{"url": hook.URL}})
	old := time.Now().Add(-48 * time.Hour)
	for i := range 10 {
		g.write(fmt.Sprintf("a/源/%d.txt", i), "x", old)
	}
	p := map[string]any{"src": "/甲/源", "dst": "/乙/镜", "mirror": true, "max_delete": 100}
	os.MkdirAll(filepath.Join(g.dir, "b", "镜"), 0o755)
	id := g.save(0, "sync", p)
	g.want(id, "succeeded", "新增 10 个，更新 0 个", "")
	held := func() int {
		_, out := g.c.do("GET", "/api/v1/admin/schedules", nil)
		return int(out["items"].([]any)[0].(map[string]any)["held"].(float64))
	}
	run := func(approve any) (int, map[string]any) {
		return g.c.do("POST", fmt.Sprintf("/api/v1/admin/schedules/%d/run", id), map[string]any{"approve": approve})
	}
	// 源里一下少了 6 个（10 个里的一半以上）：没到上限也停下来。
	for i := range 6 {
		os.Remove(filepath.Join(g.dir, "a", "源", fmt.Sprintf("%d.txt", i)))
	}
	g.want(id, "failed", "没有变化", "超过一半")
	if held() != 6 || !g.exists("/乙/镜/0.txt") {
		t.Fatalf("应该停下来等人确认：%d", held())
	}
	select {
	case m := <-got:
		if m != "同步停下来等你确认" {
			t.Errorf("通知：%s", m)
		}
	case <-time.After(5 * time.Second):
		t.Error("没有收到通知")
	}
	_, r := g.preview(g.c, id, p)
	if r["held"] != true || !strings.HasPrefix(part(r, "delete"), "6 6 0.txt 1.txt") {
		t.Fatalf("预演：%v", r)
	}
	// 看过之后又多出来一个：同意的不是这一份，还是停下来。
	g.write("b/镜/后来的.txt", "x", old)
	wait := func() {
		t.Helper()
		for range 500 {
			_, out := g.c.do("GET", "/api/v1/admin/schedules", nil)
			if m := out["items"].([]any)[0].(map[string]any); m["last_end"].(float64) != 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("一直没有结束")
	}
	if code, out := run(r["digest"]); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	wait()
	if held() != 7 || !g.exists("/乙/镜/0.txt") {
		t.Fatal("清单变了，不该删")
	}
	_, r = g.preview(g.c, id, p)
	run(r["digest"])
	wait()
	if held() != 0 || g.exists("/乙/镜/0.txt") || g.exists("/乙/镜/后来的.txt") || !g.exists("/乙/镜/9.txt") {
		t.Fatalf("同意之后应该删掉：%d", held())
	}
	// 同意只管那一次。
	for i := 6; i < 9; i++ {
		os.Remove(filepath.Join(g.dir, "a", "源", fmt.Sprintf("%d.txt", i)))
	}
	p["max_delete"] = 2
	g.save(id, "sync", p)
	g.want(id, "failed", "没有变化", "超过一次最多删 2 个")
}
