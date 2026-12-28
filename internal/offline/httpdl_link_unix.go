//go:build unix

package offline

import (
	"os"
	"syscall"
)

func singleLink(_ *os.File, st os.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Nlink == 1
}
