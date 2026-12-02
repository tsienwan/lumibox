package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/update"
)

// 设置页的“更新”分区走的接口：看状态、检查更新、切换自动/手动、立即升级；只有管理员能用。
func TestUpdateAPI(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)

	rel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+update.DefaultRepo+"/releases/latest" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"tag_name":"v0.2.0","html_url":"https://example.com/releases/v0.2.0","assets":[]}`)
	}))
	defer rel.Close()
	// 没有编译进发布公钥：能检查更新，不能升级。
	up := update.New(update.Config{Version: "v0.1.0", API: rel.URL, DataDir: e.dir + "/data"})

	srv := gateway.New(gateway.Config{Version: "v0.1.0", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Updater: up})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	admin := newClient(t, ts.URL)
	if code, _ := admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"}); code != 200 {
		t.Fatalf("管理员登录失败：%d", code)
	}
	code, s := admin.do("GET", "/api/v1/admin/update", nil)
	if code != 200 || s["current"] != "v0.1.0" || s["state"] != "idle" || s["auto"] != false || s["can_apply"] != false || s["reason"] == "" {
		t.Fatalf("状态不对：%d %v", code, s)
	}
	code, s = admin.do("POST", "/api/v1/admin/update/check", nil)
	if code != 200 || s["latest"] != "v0.2.0" || s["newer"] != true || s["checked_at"] == nil {
		t.Fatalf("检查更新结果不对：%d %v", code, s)
	}
	// 这个构建不能升级：不能选自动升级，也不能立即升级。
	if code, _ = admin.do("PUT", "/api/v1/admin/update", map[string]bool{"auto": true}); code != 400 {
		t.Fatalf("不能升级的构建不应该能选自动升级：%d", code)
	}
	if code, _ = admin.do("POST", "/api/v1/admin/update/apply", nil); code != 400 {
		t.Fatalf("不能升级的构建不应该能立即升级：%d", code)
	}
	code, s = admin.do("PUT", "/api/v1/admin/update", map[string]bool{"auto": false})
	if code != 200 || s["auto"] != false || st.Update().Auto {
		t.Fatalf("保存手动升级失败：%d %v", code, s)
	}

	// 普通用户看不到。
	e.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	bob := newClient(t, ts.URL)
	bob.do("POST", "/api/v1/auth/login", map[string]string{"name": "bob", "password": "password1"})
	for _, c := range []struct{ m, p string }{{"GET", "/api/v1/admin/update"}, {"POST", "/api/v1/admin/update/check"}, {"POST", "/api/v1/admin/update/apply"}} {
		if code, _ := bob.do(c.m, c.p, nil); code != 403 {
			t.Errorf("%s %s 普通用户应该是 403，得到 %d", c.m, c.p, code)
		}
	}
}

// 能升级的构建：选自动升级会保存；立即升级会在后台下载，签名不对时拒绝并报告错误。
func TestUpdateAPIApplyRejectsBadSignature(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)

	var rel *httptest.Server
	rel = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + update.DefaultRepo + "/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v0.2.0","assets":[{"name":%q,"browser_download_url":%q},{"name":%q,"browser_download_url":%q}]}`,
				update.AssetName(), rel.URL+"/bin", update.AssetName()+".sig", rel.URL+"/sig")
		case "/bin":
			io.WriteString(w, "#!/bin/sh\necho v0.2.0\n")
		case "/sig":
			io.WriteString(w, "bm90IGEgc2lnbmF0dXJl")
		default:
			http.NotFound(w, r)
		}
	}))
	defer rel.Close()
	// 运行时生成的一把公钥：发布页上的签名不是它签的。
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	key := base64.StdEncoding.EncodeToString(pub)
	up := update.New(update.Config{Version: "v0.1.0", PubKey: key, API: rel.URL, DataDir: e.dir + "/data",
		Restart: func(string) { t.Error("签名不对时不应该重启") }})
	if !up.Status().CanApply {
		t.Skip("这个平台不支持升级：" + up.Status().Reason)
	}
	srv := gateway.New(gateway.Config{Version: "v0.1.0", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Updater: up})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	admin := newClient(t, ts.URL)
	admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})

	if code, s := admin.do("PUT", "/api/v1/admin/update", map[string]bool{"auto": true}); code != 200 || s["auto"] != true || !st.Update().Auto {
		t.Fatalf("保存自动升级失败：%d %v", code, s)
	}
	code, s := admin.do("POST", "/api/v1/admin/update/apply", nil)
	if code != 202 || s["state"] != "downloading" {
		t.Fatalf("立即升级应该返回 202 和下载中：%d %v", code, s)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, s = admin.do("GET", "/api/v1/admin/update", nil)
		if s["state"] == "idle" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("升级一直没有结束：%v", s)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if s["error"] != "签名验证失败：这不是用发布私钥签过的文件" {
		t.Fatalf("签名不对时应该报告签名错误：%v", s)
	}
}
