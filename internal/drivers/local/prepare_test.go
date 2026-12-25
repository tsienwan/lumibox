package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

// fakeMounts 换掉本机的挂载表和“是不是在容器里”，测试结束后换回来。
func fakeMounts(t *testing.T, table string, inContainer bool) {
	m, c := mountTable, containerized
	t.Cleanup(func() { mountTable, containerized = m, c })
	mountTable = func() string { return table }
	containerized = func() bool { return inContainer }
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func TestPrepareStorageCase(t *testing.T) {
	fakeMounts(t, "", false)
	dir := t.TempDir()
	root := filepath.Join(dir, "MediaStore")
	config := func(p string) map[string]any { return map[string]any{"root": p} }
	for _, used := range []string{root, filepath.Join(root, "child")} {
		// Windows 的盘符与目录名都可能换了大小写，其他系统保留原有大小写语义。
		candidate := filepath.Join(dir, "mediastore")
		if runtime.GOOS == "windows" {
			candidate = strings.ToLower(candidate)
		}
		err := (&Local{}).Prepare(config(candidate), []map[string]any{config(used)}, false)
		var miss *driver.MissingDirError
		if runtime.GOOS == "windows" {
			if err != nil {
				t.Fatalf("原目录或其上级不能询问新建：%v", err)
			}
			if err = (&Local{}).Prepare(config(candidate), []map[string]any{config(used)}, true); err != nil || isDir(candidate) {
				t.Fatalf("不应重新创建失联的目录：%v", err)
			}
		} else if !errors.As(err, &miss) {
			t.Fatalf("不同大小写的独立目录应先询问：%v", err)
		}
	}
	if err := (&Local{}).Prepare(config(root), []map[string]any{config(root + "2")}, true); err != nil || !isDir(root) {
		t.Fatalf("相同前缀不能误判为上级：%v", err)
	}
}

func TestPrepare(t *testing.T) {
	fakeMounts(t, "", false)
	dir := t.TempDir()
	at := func(p string) map[string]any { return map[string]any{"root": p} }
	used := func(p string) []map[string]any { return []map[string]any{{"root": p}} }
	l := &Local{}
	film := filepath.Join(dir, "电影")

	var miss *driver.MissingDirError
	if err := l.Prepare(at(film), nil, false); !errors.As(err, &miss) || miss.Dir != film || isDir(film) {
		t.Fatalf("没确认之前只报告缺哪个目录，不能建：%v", err)
	}
	for _, u := range []string{film, film + "/", film + "/动画"} {
		if err := l.Prepare(at(film), used(u), true); err != nil || isDir(film) {
			t.Fatalf("现有的存储用着 %s，不在了多半是硬盘没挂上，不能建：%v", u, err)
		}
	}
	for _, p := range []string{filepath.Join(dir, "没挂上", "电影"), filepath.Join(dir, "没挂上", "a", "b")} {
		if err := l.Prepare(at(p), nil, true); err == nil || !strings.Contains(err.Error(), "上一级目录也不存在") || isDir(filepath.Join(dir, "没挂上")) {
			t.Fatalf("上一级不存在时不能逐级建：%v", err)
		}
	}
	if err := l.Prepare(at(dir+"/x/../电影"), nil, true); err == nil || isDir(film) {
		t.Fatalf("带 .. 的路径不能建：%v", err)
	}
	if err := l.Prepare(at(film+"/"), append(used(dir), used(film+"2")...), true); err != nil || !isDir(film) {
		t.Fatalf("确认之后应该建好：%v", err)
	}
	if err := l.Prepare(at(film), nil, false); err != nil {
		t.Fatalf("已经在的目录不用再问：%v", err)
	}
	if err := l.Init(context.Background(), testEnv{Config{Root: film}}); err != nil {
		t.Fatal(err)
	}
	l.Close()
}

// 加载存储时目录不在，只报错：启动时硬盘没挂上，建一个空的顶上去，文件就写到别处去了。
func TestInitNeverCreates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "没挂上")
	err := (&Local{}).Init(context.Background(), testEnv{Config{Root: p}})
	if err == nil || !strings.Contains(err.Error(), "目录不存在："+p) || strings.Contains(err.Error(), "no such file") || isDir(p) {
		t.Fatalf("应该用中文说清目录不存在，并且不建：%v", err)
	}
}

// 容器自己的文件系统和内存盘里的东西留不住，不在那里建目录。
func TestPrepareRefusesVolatile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上没有挂载表")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vol := filepath.Join(dir, "挂 进来")
	os.Mkdir(vol, 0o755)
	line := func(point, fstype string) string {
		return "36 35 98:0 / " + strings.ReplaceAll(point, " ", `\040`) + " rw,noatime shared:1 - " + fstype + " none rw\n"
	}
	for _, c := range []struct {
		name, table string
		in          bool
		parent      string
		want        string // 空表示应该建得成
	}{
		{"容器层", line("/", "overlay"), true, dir, "容器自己的文件系统"},
		{"容器层，上一级也不在", line("/", "overlay"), true, filepath.Join(dir, "没挂"), "容器自己的文件系统"},
		{"容器里挂进来的目录", line("/", "overlay") + line(vol, "ext4"), true, vol, ""},
		{"名字开头一样的不是同一个目录", line("/", "overlay") + line(dir[:len(dir)-1], "ext4"), true, dir, "容器自己的文件系统"},
		{"容器的根不是 overlay", line("/", "btrfs"), true, dir, "容器自己的文件系统"},
		{"在容器里，但查不到挂载表", "", true, dir, "容器自己的文件系统"},
		{"内存盘", line("/", "ext4") + line(dir, "tmpfs"), false, dir, "内存"},
		{"同一处后挂的算数", line("/", "ext4") + line(dir, "tmpfs") + line(dir, "ext4"), false, dir, ""},
		{"直接装在机器上", line("/", "ext4"), false, dir, ""},
	} {
		fakeMounts(t, c.table, c.in)
		p := filepath.Join(c.parent, "新的")
		for _, create := range []bool{false, true} {
			err := (&Local{}).Prepare(map[string]any{"root": p}, nil, create)
			var miss *driver.MissingDirError
			switch {
			case c.want != "":
				if err == nil || !strings.Contains(err.Error(), c.want) || isDir(p) {
					t.Fatalf("%s：应该拒绝并说清“%s”：%v", c.name, c.want, err)
				}
			case create && (err != nil || !isDir(p)), !create && !errors.As(err, &miss):
				t.Fatalf("%s：create=%v：%v", c.name, create, err)
			}
		}
		os.Remove(p)
	}
}

// 上一级是链接时，按链接指到的地方算；失效的链接不问要不要建，直接说清。
func TestPrepareFollowsLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上建链接要另外的权限")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vol, layer := filepath.Join(dir, "vol"), filepath.Join(dir, "layer")
	os.Mkdir(vol, 0o755)
	os.Mkdir(layer, 0o755)
	os.Symlink(layer, filepath.Join(vol, "出去"))
	os.Symlink(filepath.Join(dir, "没有"), filepath.Join(vol, "断了"))
	fakeMounts(t, "1 0 0:1 / / rw - overlay none rw\n2 1 0:2 / "+vol+" rw - ext4 none rw\n", true)
	for _, create := range []bool{false, true} {
		err := (&Local{}).Prepare(map[string]any{"root": filepath.Join(vol, "出去", "新的")}, nil, create)
		if err == nil || !strings.Contains(err.Error(), "容器自己的文件系统") || isDir(filepath.Join(layer, "新的")) {
			t.Fatalf("上一级是指到容器层的链接，不能建过去：create=%v：%v", create, err)
		}
		err = (&Local{}).Prepare(map[string]any{"root": filepath.Join(vol, "断了")}, nil, create)
		if err == nil || !strings.Contains(err.Error(), "失效的链接") || isDir(filepath.Join(dir, "没有")) {
			t.Fatalf("失效的链接应该直接说清：create=%v：%v", create, err)
		}
	}
}

func TestPrepareNoPermission(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("root 不受权限限制")
	}
	fakeMounts(t, "", false)
	dir := t.TempDir()
	os.Chmod(dir, 0o555)
	defer os.Chmod(dir, 0o755)
	if err := (&Local{}).Prepare(map[string]any{"root": filepath.Join(dir, "x")}, nil, true); err == nil || !strings.Contains(err.Error(), "没有权限") {
		t.Fatalf("应该说清没有权限：%v", err)
	}
}
