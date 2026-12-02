//go:build unix

package update

import (
	"os"
	"syscall"
)

// Exec 把当前进程原地换成 path（进程号不变，容器不会因此停止）。成功时不返回。
func Exec(path string) error {
	env := append(os.Environ(), HandoffEnv+"=1")
	return syscall.Exec(path, os.Args, env)
}
