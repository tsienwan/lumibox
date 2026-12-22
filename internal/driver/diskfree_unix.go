//go:build linux || darwin

package driver

import "syscall"

// diskFree 返回 dir 所在的磁盘还能写多少字节；查不到时 ok 为假。
func diskFree(dir string) (free int64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
