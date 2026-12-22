package app

import (
	"math/rand/v2"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/tsienwan/lumibox/internal/vfs"
)

// remote 挂一个“远程”的存储：另一台 WebDAV 服务器。
func (g *gwEnv) remote(mount string) int64 {
	g.t.Helper()
	srv := httptest.NewServer(&webdav.Handler{FileSystem: webdav.NewMemFS(), LockSystem: webdav.NewMemLS()})
	g.t.Cleanup(srv.Close)
	v, err := g.fs.CreateStorage(g.ctx, vfs.StorageInput{MountPath: mount, Driver: "webdav", Config: map[string]any{"address": srv.URL}})
	if err != nil || v.Status != vfs.StatusOK {
		g.t.Fatalf("挂载远程存储失败：%v %v", err, v.Error)
	}
	return v.ID
}

func (g *gwEnv) limits(c *client, v map[string]any) {
	g.t.Helper()
	if code, out := c.do("PUT", "/api/v1/admin/settings/limits", v); code != 200 {
		g.t.Fatalf("设置限速失败：%d %v", code, out)
	}
}

// noise 是压缩不了的内容。
func noise(n int) string {
	b := make([]byte, n)
	rand.NewChaCha8([32]byte{}).Read(b)
	return string(b)
}

// 限速在设置里一改就生效：下载、上传、任务各限各的，列目录不受影响。
func TestLimits(t *testing.T) {
	g := newGW(t)
	g.remote("/远程")
	admin := g.login("admin")
	big := noise(200 << 10)
	timed := func(f func()) time.Duration {
		start := time.Now()
		f()
		return time.Since(start)
	}
	slow := func(what string, f func()) {
		t.Helper()
		if d := timed(f); d < 600*time.Millisecond {
			t.Errorf("%s 没有限速：只用了 %v", what, d)
		}
	}
	fast := func(what string, f func()) {
		t.Helper()
		if d := timed(f); d > 500*time.Millisecond {
			t.Errorf("%s 不该限速：用了 %v", what, d)
		}
	}
	get := func(p string) {
		t.Helper()
		if code, out := admin.do("GET", p, nil); code != 200 {
			t.Fatalf("读取 %s：%d %v", p, code, out)
		}
	}
	upload := func() { g.save(admin, "/甲", "大.txt", big) }

	fast("没设限速时上传", upload)
	g.limits(admin, map[string]any{"download": 256, "task": 256})
	slow("网页下载", func() { get("/d" + escapePath("/甲/大.txt")) })
	fast("上传", upload)
	fast("列目录", func() { get("/api/v1/fs/list?path=/" + escapePath("甲")) })
	fast("同一台机器上复制", func() {
		g.runTask(admin, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/大.txt"}, "dst": "/乙"})
	})
	slow("复制到远程", func() {
		g.runTask(admin, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/大.txt"}, "dst": "/远程"})
	})
	if it, err := g.fs.Stat(g.ctx, "/远程/大.txt"); err != nil || it.Size != int64(len(big)) {
		t.Fatalf("复制到远程的内容不对：%+v %v", it, err)
	}
	slow("打包下载", func() {
		if files, _, code, _ := g.zipGet(admin, "/甲/大.txt"); code != 200 || len(files) != 1 {
			t.Fatalf("打包下载失败：%d", code)
		}
	})
	slow("分享下载", func() {
		_, out := admin.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/大.txt"}, "allow_download": true, "allow_preview": true})
		id, _ := out["id"].(string)
		if code, out := newClient(t, g.ts.URL).do("GET", "/sd/"+id+"/"+escapePath("大.txt"), nil); code != 200 {
			t.Fatalf("分享下载失败：%d %v", code, out)
		}
	})

	g.limits(admin, map[string]any{"upload": 256})
	slow("上传", upload)
	fast("放开之后下载", func() { get("/d" + escapePath("/甲/大.txt")) })

	// 只在某个时段限：现在不在时段里，就不限。
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format("15:04") }
	g.limits(admin, map[string]any{"upload": 256, "from": at(2 * time.Hour), "to": at(3 * time.Hour), "tz": "UTC"})
	fast("时段外上传", upload)
	g.limits(admin, map[string]any{"upload": 256, "from": at(-time.Hour), "to": at(time.Hour), "tz": "UTC"})
	slow("时段里上传", upload)
}

func TestLimitsCheck(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	for _, v := range []map[string]any{
		{"download": -1}, {"upload": 3}, {"task": 1 << 40},
		{"download": 100, "from": "08:00"}, {"download": 100, "from": "08:00", "to": "08:00", "tz": "UTC"},
		{"download": 100, "from": "08:00", "to": "25:00", "tz": "UTC"}, {"download": 100, "from": "08:00", "to": "20:00", "tz": "火星"},
	} {
		if code, _ := admin.do("PUT", "/api/v1/admin/settings/limits", v); code != 400 {
			t.Errorf("%v 应该被拒绝：%d", v, code)
		}
	}
	g.auth.CreateUser("bob", "password1", "user", "/")
	if code, _ := g.login("bob").do("PUT", "/api/v1/admin/settings/limits", map[string]any{}); code != 403 {
		t.Errorf("普通用户不能改限速：%d", code)
	}
}
