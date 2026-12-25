package local

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Prepare 实现 driver.Preparer：目录还不存在时，管理员确认之后替他建好（官方镜像里没有 shell，自己建不了）。
//
// 建错地方比建不了更糟：硬盘没挂上时，文件会写到别处，挂上之后又看不见；写进容器自己的文件系统的，重建容器就没了。所以
//   - 只建最后一级，上一级不在多半是路径写错了或者没挂上；
//   - 容器自己的文件系统和内存盘里不建；
//   - 它自己原来的、别的存储用着的目录不建，包括它们的上级：以前是在的，现在不在是没挂上。
func (l *Local) Prepare(config map[string]any, used []map[string]any, create bool) error {
	text := func(m map[string]any) string { s, _ := m["root"].(string); return strings.TrimSpace(s) }
	root := text(config)
	if !filepath.IsAbs(root) {
		return nil // 写得不对的由 Init 报
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		return nil // 已经在了；别的问题也由 Init 报
	}
	if slices.Contains(strings.Split(filepath.ToSlash(root), "/"), "..") {
		return errors.New("要新建的目录，路径里不能有 ..")
	}
	root = filepath.Clean(root)
	for _, u := range used {
		// Rel 按系统规则比较盘符和每一级目录，IsLocal 排除相邻的同名前缀及上级。
		dir := filepath.Clean(text(u))
		if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
			return nil // 由 Init 报目录不存在
		}
	}
	if _, err := os.Lstat(root); err == nil {
		return errDangling(root)
	}
	parent := filepath.Dir(root)
	at := parent // 最近的一级存在的目录
	for !exists(at) && at != filepath.Dir(at) {
		at = filepath.Dir(at)
	}
	switch point, fstype := mountOf(at); {
	case fstype == "tmpfs" || fstype == "ramfs":
		return fmt.Errorf("这里是内存，重启后数据会丢：%s。请换成硬盘上的目录", root)
	case point == "/" && fstype == "overlay", (point == "/" || point == "") && containerized(): // 查不到挂载表时按最坏的算
		return fmt.Errorf("这里是容器自己的文件系统，重建后数据会丢：%s。先把服务器上的目录挂进容器，再填容器里的路径", root)
	}
	if at != parent {
		return fmt.Errorf("上一级目录也不存在：%s。检查路径，以及硬盘有没有挂上；要建多级时，先在服务器上建好上一级", parent)
	}
	if !create {
		return &driver.MissingDirError{Dir: root}
	}
	err := os.Mkdir(root, 0o755)
	switch {
	case err == nil || exists(root):
		return nil
	case errors.Is(err, fs.ErrExist):
		return errDangling(root)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("没有权限新建目录：%s。让%s能写它的上一级", root, runner())
	case errors.Is(err, syscall.EROFS):
		return fmt.Errorf("上一级是只读的，建不了目录：%s。改成可写的再试", root)
	}
	return fmt.Errorf("建不了目录：%w", err)
}

func errDangling(p string) error {
	return fmt.Errorf("这里有一个失效的链接，它指向的地方不存在：%s", p)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// 测试里会换掉这两个。
var (
	// mountTable 是 Linux 上本进程看到的挂载表，别的系统上为空。
	mountTable = func() string { b, _ := os.ReadFile("/proc/self/mountinfo"); return string(b) }
	// containerized 报告是不是在 Docker 或 Podman 的容器里。
	containerized = func() bool { return exists("/.dockerenv") || exists("/run/.containerenv") }
)

var unescapeMount = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// mountOf 返回目录所在的挂载点和文件系统类型；查不到时都为空。
func mountOf(dir string) (point, fstype string) {
	if p, err := filepath.EvalSymlinks(dir); err == nil {
		dir = p
	}
	for _, line := range strings.Split(mountTable(), "\n") {
		// 36 35 98:0 /源里的目录 /挂载点 选项 可选项… - 类型 来源 选项
		left, right, _ := strings.Cut(line, " - ")
		l, r := strings.Fields(left), strings.Fields(right)
		if len(l) < 5 || len(r) == 0 {
			continue
		}
		p := unescapeMount.Replace(l[4])
		in := p == "/" || dir == p || strings.HasPrefix(dir, p+"/")
		if in && len(p) >= len(point) { // 一样长的是后来盖在上面的
			point, fstype = p, r[0]
		}
	}
	return point, fstype
}
