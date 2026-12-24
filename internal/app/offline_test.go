package app

import (
	"os"
	"path/filepath"
	"testing"
)

// 启动好以后，默认的离线下载目录就在：外部下载工具（例如另一个容器里的 qBittorrent）要挂它，
// 不能等第一次下载才建，不然工具因为目录不存在而启动不了。
func TestOfflineDirReadyAtStart(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	start := func() {
		t.Helper()
		// 端口写成不合法的，走到监听那一步就停：前面的准备都做完了。
		if err := Run(Config{Listen: "127.0.0.1:99999", DataDir: data, Version: "test"}, nil); err == nil {
			t.Fatal("端口不合法时应该启动不了")
		}
	}
	start()
	dir := filepath.Join(data, "offline")
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("启动后应该有离线下载目录：%v", err)
	}
	if fi.Mode().Perm()&0o700 != 0o700 {
		t.Fatalf("离线下载目录自己要能读写：%v", fi.Mode())
	}
	// 再启动一次：里面没传完的东西还在。
	keep := filepath.Join(dir, "task-1")
	if err := os.Mkdir(keep, 0o755); err != nil {
		t.Fatal(err)
	}
	start()
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("重启不能动没传完的下载：%v", err)
	}
}

// 建不了默认的离线下载目录时只是下载用不了，别的照常：不能因为它启动不了。
func TestOfflineDirNotCreatable(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "offline"), []byte("占着这个名字的文件"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(Config{Listen: "127.0.0.1:99999", DataDir: data, Version: "test"}, nil)
	if err == nil {
		t.Fatal("端口不合法时应该启动不了")
	}
	if _, serr := os.Stat(filepath.Join(data, "lumibox.db")); serr != nil {
		t.Fatalf("应该继续启动，走到监听那一步才停：%v（%v）", serr, err)
	}
}
