//go:build unix

package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// plantTool 是一个假的外部下载工具：添加任务时由 plant 在任务目录里随便放东西，然后报告下载好了 files 这些文件。
type plantTool struct {
	plant func(dir string)
	files []string
}

func (p *plantTool) Slug() string                { return "qbittorrent" }
func (p *plantTool) Ready(context.Context) error { return nil }
func (p *plantTool) Add(_ context.Context, _ offline.Source, dir string) (string, error) {
	p.plant(dir)
	return "1", nil
}
func (p *plantTool) Status(context.Context, string) (offline.Status, error) {
	st := offline.Status{State: offline.Done}
	for _, f := range p.files {
		st.Files = append(st.Files, offline.File{Path: f, Size: 1})
	}
	return st, nil
}
func (p *plantTool) Remove(context.Context, string, bool) error { return nil }

// plantedDownload 用假工具跑一个离线下载任务，存到 /甲，返回结束后的任务。
func plantedDownload(t *testing.T, e *env, tool *plantTool) *task.Task {
	t.Helper()
	tmp := offline.DefaultDir(filepath.Join(e.dir, "data"))
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	e.xfer.RegisterOffline(e.tasks, 1, func(string, offline.Source) (offline.Tool, string, string, error) { return tool, tmp, "", nil })
	id, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "离线下载", transfer.OfflineParams{V: 1, URL: "magnet:?xt=urn:btih:x", Dst: "/甲"})
	if err != nil {
		t.Fatal(err)
	}
	return e.wait(id)
}

func noErr(t *testing.T, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// 外部工具能在下载目录里放任何东西，带符号链接的种子也会在里面建链接。指到任务目录外面的不能跟着走，
// 不然数据库和主密钥就被传进网盘了；命名管道、目录也不能当成文件来传。
func TestOfflineKeepsInsideTaskDir(t *testing.T) {
	e := newEnv(t)
	data := filepath.Join(e.dir, "data")
	tool := &plantTool{
		files: []string{"正常.txt", "合集/别名.txt", "绝对.txt", "相对.txt", "外面/master.key", "别的任务.txt", "绕圈.txt", "管道", "合集", "没有.txt"},
		plant: func(dir string) {
			noErr(t,
				os.WriteFile(filepath.Join(dir, "正常.txt"), []byte("正常的内容"), 0o644),
				os.Mkdir(filepath.Join(dir, "合集"), 0o755),
				os.Symlink("../正常.txt", filepath.Join(dir, "合集", "别名.txt")), // 指向同一个任务里的，照常
				os.Symlink(filepath.Join(data, "lumibox.db"), filepath.Join(dir, "绝对.txt")),
				os.Symlink("../../master.key", filepath.Join(dir, "相对.txt")),
				os.Symlink("../..", filepath.Join(dir, "外面")),
				os.MkdirAll(filepath.Join(dir, "..", "task-999"), 0o755),
				os.WriteFile(filepath.Join(dir, "..", "task-999", "别人的.txt"), []byte("别人的"), 0o644),
				os.Symlink("../task-999/别人的.txt", filepath.Join(dir, "别的任务.txt")),
				os.Symlink("绕圈.txt", filepath.Join(dir, "绕圈.txt")), // qBittorrent 会把种子里越界的链接改成指向自己
				syscall.Mkfifo(filepath.Join(dir, "管道"), 0o644),
			)
		},
	}
	tk := plantedDownload(t, e, tool)

	var got []string
	noErr(t, filepath.WalkDir(filepath.Join(e.dir, "a"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(e.dir, "a"), p)
			got = append(got, filepath.ToSlash(rel))
		}
		return err
	}))
	slices.Sort(got)
	if want := []string{"合集/别名.txt", "正常.txt"}; !slices.Equal(got, want) {
		t.Fatalf("只该存进 %v，实际存了 %v", want, got)
	}
	if e.read("/甲/正常.txt") != "正常的内容" || e.read("/甲/合集/别名.txt") != "正常的内容" {
		t.Fatal("存进去的内容不对")
	}
	why := map[string]string{}
	for _, f := range tk.Failures {
		why[strings.TrimPrefix(f.Path, "/")] = f.Error
	}
	for _, x := range [][2]string{
		{"绝对.txt", "是个链接"}, {"相对.txt", "是个链接"}, {"外面/master.key", "是个链接"}, {"别的任务.txt", "是个链接"}, {"绕圈.txt", "是个链接"},
		{"管道", "不是普通文件"}, {"合集", "不是普通文件"}, {"没有.txt", "找不到"},
	} {
		if !strings.Contains(why[x[0]], x[1]) {
			t.Errorf("%s 应该报“%s”：%q", x[0], x[1], why[x[0]])
		}
	}
	if tk.State != task.Failed || len(tk.Failures) != 8 {
		t.Fatalf("没存成的都要说明：%s %v", tk.State, tk.Failures)
	}
	// 清理时只清任务自己的目录，链接指到的东西还在。
	for _, p := range []string{"lumibox.db", "master.key", "offline/task-999/别人的.txt"} {
		if _, err := os.Stat(filepath.Join(data, p)); err != nil {
			t.Errorf("清理不能碰任务目录外面的东西：%v", err)
		}
	}
}

// 任务目录本身也可能被换成链接：它所在的临时目录外部工具能写。
func TestOfflineTaskDirReplaced(t *testing.T) {
	for name, target := range map[string]string{"绝对": "", "相对": "..", "别的任务": "task-999"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			data := filepath.Join(e.dir, "data")
			tool := &plantTool{files: []string{"master.key"}, plant: func(dir string) {
				if target == "" {
					target = data
				}
				noErr(t,
					os.MkdirAll(filepath.Join(dir, "..", "task-999"), 0o755),
					os.WriteFile(filepath.Join(dir, "..", "task-999", "master.key"), []byte("别人的"), 0o644),
					os.Remove(dir), os.Symlink(target, dir))
			}}
			tk := plantedDownload(t, e, tool)
			if tk.State != task.Failed {
				t.Fatalf("任务目录被换掉时应该失败：%+v", tk)
			}
			if _, err := os.Stat(filepath.Join(e.dir, "a", "master.key")); err == nil {
				t.Fatal("跟着换掉的任务目录走到外面去了")
			}
			for _, p := range []string{"lumibox.db", "master.key", "offline/task-999/master.key"} {
				if _, err := os.Stat(filepath.Join(data, p)); err != nil {
					t.Errorf("清理不能碰任务目录外面的东西：%v", err)
				}
			}
		})
	}
}

// 任务还没开始，就有人先占着任务目录的名字放了链接：不能往链接指的地方下载。
func TestOfflineTaskDirPlanted(t *testing.T) {
	e := newEnv(t)
	data := filepath.Join(e.dir, "data")
	tmp := offline.DefaultDir(data)
	noErr(t, os.MkdirAll(tmp, 0o755), os.Symlink(data, filepath.Join(tmp, "task-1")))
	tk := plantedDownload(t, e, &plantTool{plant: func(dir string) {
		noErr(t, os.WriteFile(filepath.Join(dir, "塞进来的"), nil, 0o644))
	}})
	if tk.ID != 1 {
		t.Fatalf("测试假定第一个任务的编号是 1：%d", tk.ID)
	}
	if _, err := os.Stat(filepath.Join(data, "塞进来的")); err == nil || tk.State != task.Failed {
		t.Fatalf("不能下载到链接指的地方：%s %v", tk.State, err)
	}
}
