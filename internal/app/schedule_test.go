package app

import (
	"fmt"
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
