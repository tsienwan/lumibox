//go:build unix

package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"testing"
)

// 这些测试用一个打印版本号的 shell 脚本冒充新版本的程序。

func TestApply(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key := base64.StdEncoding.EncodeToString(pub)
	bin := []byte("#!/bin/sh\necho v9.9.9\n")
	srv := fakeRelease(t, "v9.9.9", bin, Sign(priv, bin))

	dataDir := t.TempDir()
	var got string
	u := New(Config{Version: "v1.0.0", PubKey: key, API: srv.URL, DataDir: dataDir, Restart: func(p string) { got = p }})
	if err := u.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got != stagedPath(dataDir) || u.Status().State != "restarting" {
		t.Fatalf("应该请求切换到数据目录里的新版本：%q %+v", got, u.Status())
	}
	// 启动时接力：签名对、版本更新 → 接力；切换后没成功启动（标记还在）→ 回滚。
	if p, v, ok := Staged(dataDir, "v1.0.0", key); !ok || p != got || v != "v9.9.9" {
		t.Fatalf("应该接力到新版本：%q %q %v", p, v, ok)
	}
	if err := MarkPending(dataDir); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := Staged(dataDir, "v1.0.0", key); ok {
		t.Fatal("上次切换没成功时应该回滚")
	}
	if _, err := os.Stat(stagedPath(dataDir)); !os.IsNotExist(err) {
		t.Fatal("回滚时应该删掉新版本")
	}
}

func TestApplyDevDoesNotReplace(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("#!/bin/sh\necho v9.9.9\n")
	srv := fakeRelease(t, "v9.9.9", bin, Sign(priv, bin))
	dataDir := t.TempDir()
	restarted := false
	u := New(Config{Version: "v1.0.0", PubKey: base64.StdEncoding.EncodeToString(pub), API: srv.URL, DataDir: dataDir, Dev: true,
		Restart: func(string) { restarted = true }})
	if err := u.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if restarted || u.Status().Notice == "" || u.Status().State != "idle" {
		t.Fatalf("开发模式不应该替换自己：%+v", u.Status())
	}
	if _, err := os.Stat(stagedPath(dataDir)); !os.IsNotExist(err) {
		t.Fatal("开发模式不应该留下新版本")
	}
}

func TestApplyRejectsWrongVersion(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	// 签名是对的，但程序自己报的版本和发布页对不上（拿旧版本冒充新版本）。
	bin := []byte("#!/bin/sh\necho v0.9.0\n")
	srv := fakeRelease(t, "v9.9.9", bin, Sign(priv, bin))
	dataDir := t.TempDir()
	restarted := false
	u := New(Config{Version: "v1.0.0", PubKey: base64.StdEncoding.EncodeToString(pub), API: srv.URL, DataDir: dataDir,
		Restart: func(string) { restarted = true }})
	if err := u.Apply(context.Background()); err == nil || restarted {
		t.Fatalf("版本对不上时应该拒绝：%v", err)
	}
	if _, err := os.Stat(stagedPath(dataDir)); !os.IsNotExist(err) {
		t.Fatal("版本对不上时应该删掉新版本")
	}
}
