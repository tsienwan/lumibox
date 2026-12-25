package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
)

func TestVersions(t *testing.T) {
	for _, v := range []string{"v1.2.3", "v0.0.1", "v10.20.30", "1.2.3"} {
		if !validVersion(v) {
			t.Errorf("%s 应该是合法版本", v)
		}
	}
	for _, v := range []string{"dev", "local", "vv1.2.3", "v1.2", "v1.2.3-rc1", "v01.2.3", "v1.2.x", "v-1.2.3", ""} {
		if validVersion(v) {
			t.Errorf("%s 不应该是合法版本", v)
		}
	}
	cases := []struct {
		a, b string
		want bool
	}{
		{"v1.2.4", "v1.2.3", true}, {"v1.10.0", "v1.9.9", true}, {"v2.0.0", "v1.99.99", true}, {"v0.2.0", "v0.1.9", true},
		{"v1.2.3", "v1.2.3", false}, {"v1.2.2", "v1.2.3", false}, {"v1.9.9", "v1.10.0", false},
		{"1.2.4", "v1.2.3", true}, {"v1.2.3", "1.2.3", false},
		{"v1.2.3", "dev", false}, {"dev", "v1.2.3", false}, {"v1.2.4-rc1", "v1.2.3", false},
	}
	for _, c := range cases {
		if Newer(c.a, c.b) != c.want {
			t.Errorf("Newer(%s, %s) 应该是 %v", c.a, c.b, c.want)
		}
	}
}

func TestSignVerify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("binary-content")
	sig := []byte(Sign(priv, bin))
	if err := Verify(pub, bin, sig); err != nil {
		t.Fatal(err)
	}
	if Verify(pub, []byte("binary-content!"), sig) == nil {
		t.Error("内容被改过应该验不过")
	}
	if Verify(other, bin, sig) == nil {
		t.Error("换一把公钥应该验不过")
	}
	if Verify(pub, bin, []byte("not-base64!!")) == nil {
		t.Error("乱写的签名应该验不过")
	}
	// 直接对文件内容签名（没有用途前缀）的签名不能通过：防止别处的签名被拿来冒充。
	raw := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, bin))
	if Verify(pub, bin, []byte(raw)) == nil {
		t.Error("没有用途前缀的签名应该验不过")
	}
}

func TestCannotApply(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	key := base64.StdEncoding.EncodeToString(pub)
	cases := []Config{
		{Version: "dev", PubKey: key},
		{Version: "v1.0.0", PubKey: ""},
		{Version: "v1.0.0", PubKey: "bad"},
		{Version: "v1.0.0", PubKey: key, API: "http://updates.example.com"},
	}
	for _, c := range cases {
		c.DataDir = t.TempDir()
		u := New(c)
		if u.Status().CanApply {
			t.Errorf("%+v 不应该能升级", c)
		}
		if u.Apply(context.Background()) == nil {
			t.Errorf("%+v 升级应该失败", c)
		}
	}
}

// 由部署工具管理的实例只检查新版本，不自己升级。
func TestManaged(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	key := base64.StdEncoding.EncodeToString(pub)
	for by, want := range map[string]string{"hostower": "这个实例由 Hostower 管理：在 Hostower 的“应用 → 已安装”里更新，这里只检查新版本。", "other-tool": "这个实例由部署工具管理：请在部署它的地方更新，这里只检查新版本。"} {
		u := New(Config{Version: "v1.0.0", PubKey: key, DataDir: t.TempDir(), ManagedBy: by})
		st := u.Status()
		if st.CanApply || !st.Managed || st.Reason != want {
			t.Errorf("%s：%+v", by, st)
		}
		if u.Apply(context.Background()) == nil {
			t.Errorf("%s：升级应该失败", by)
		}
	}
	st := New(Config{Version: "v1.0.0", PubKey: key, DataDir: t.TempDir()}).Status()
	if st.Managed || st.CanApply != (runtime.GOOS != "windows") {
		t.Errorf("没设时应按当前平台决定能否自动升级：%+v", st)
	}
	if runtime.GOOS == "windows" && st.Reason != "Windows 上不支持自动升级，请手动替换程序" {
		t.Errorf("应说明如何手动升级：%+v", st)
	}
}

// fakeRelease 是一个假的发布页：最新版本 tag，本平台的程序 bin 和签名 sig。
func fakeRelease(t *testing.T, tag string, bin []byte, sig string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + DefaultRepo + "/releases/latest":
			fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://example.com/r","assets":[{"name":%q,"browser_download_url":%q},{"name":%q,"browser_download_url":%q}]}`,
				tag, AssetName(), srv.URL+"/bin", AssetName()+".sig", srv.URL+"/sig")
		case "/bin":
			w.Write(bin)
		case "/sig":
			w.Write([]byte(sig))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCheck(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	srv := fakeRelease(t, "v1.3.0", nil, "")
	u := New(Config{Version: "v1.2.0", PubKey: base64.StdEncoding.EncodeToString(pub), API: srv.URL, DataDir: t.TempDir()})
	if err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := u.Status(); st.Latest != "v1.3.0" || !st.Newer || st.State != "idle" {
		t.Fatalf("状态不对：%+v", st)
	}
	// 开发版本也能检查，只是不算有更新、不能升级。
	d := New(Config{Version: "dev", API: srv.URL, DataDir: t.TempDir()})
	if err := d.Check(context.Background()); err != nil || d.Status().Newer || d.Status().CanApply {
		t.Fatalf("开发版本检查结果不对：%v %+v", err, d.Status())
	}
	// 还没有发布时给出明确的提示。
	empty := httptest.NewServer(http.NotFoundHandler())
	defer empty.Close()
	if err := New(Config{Version: "v1.0.0", API: empty.URL}).Check(context.Background()); err != ErrNoRelease {
		t.Fatalf("没有发布时应该是 ErrNoRelease，得到 %v", err)
	}
}

func TestApplyRejectsBadSignature(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("#!/bin/sh\necho v9.9.9\n")
	cases := map[string]string{
		"other-key":  Sign(otherPriv, bin),
		"garbage":    "not-a-signature",
		"other-file": Sign(otherPriv, []byte("other")),
		"empty":      "",
	}
	for name, sig := range cases {
		t.Run(name, func(t *testing.T) {
			srv := fakeRelease(t, "v9.9.9", bin, sig)
			dataDir := t.TempDir()
			restarted := false
			u := New(Config{Version: "v1.0.0", PubKey: base64.StdEncoding.EncodeToString(pub), API: srv.URL, DataDir: dataDir,
				Restart: func(string) { restarted = true }})
			if err := u.Apply(context.Background()); err == nil {
				t.Fatal("签名不对时应该拒绝升级")
			}
			if restarted {
				t.Fatal("签名不对时不应该重启")
			}
			if _, err := os.Stat(stagedPath(dataDir)); !os.IsNotExist(err) {
				t.Fatal("签名不对时不应该把文件放进数据目录")
			}
			if st := u.Status(); st.Error == "" || st.State != "idle" {
				t.Fatalf("状态不对：%+v", st)
			}
		})
	}
}

func TestStagedRejectsTampered(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key := base64.StdEncoding.EncodeToString(pub)
	dataDir := t.TempDir()
	bin := []byte("pretend program")
	if _, err := stage(dataDir, bin, []byte(Sign(priv, bin))); err != nil {
		t.Fatal(err)
	}
	// 数据目录里的文件被改过：启动时不接力，并且删掉它。
	if err := os.WriteFile(stagedPath(dataDir), []byte("pretend program!"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := Staged(dataDir, "v1.0.0", key); ok {
		t.Fatal("被改过的新版本不应该接力")
	}
	if _, err := os.Stat(stagedPath(dataDir)); !os.IsNotExist(err) {
		t.Fatal("被改过的新版本应该被删掉")
	}
}
