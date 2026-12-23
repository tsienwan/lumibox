// Package sysmem 查这个程序最多能用多少内存，并让它不要用过头。
package sysmem

import (
	"bufio"
	"io/fs"
	"os"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
)

// Limit 返回最多能用多少字节：容器（或 systemd）给的限额和机器的内存，取小的那个。查不到时是 0（不是 Linux）。
var Limit = sync.OnceValue(func() int64 { return limit(os.DirFS("/")) })

// Protect 让程序用到能用的四分之三时就抓紧回收内存。不设的话，Go 要等垃圾攒到和正在用的一样多才回收：
// 在限额 1 GB 的容器里连着做几张大图的缩略图，前一张占的几百 MB 还没收回，后一张又要，程序就被系统杀掉。
// 用户自己设了 GOMEMLIMIT 的照他的。
func Protect() {
	if m := Limit(); m > 0 && os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(m / 4 * 3)
	}
}

func limit(root fs.FS) int64 {
	least := int64(0)
	take := func(n int64) {
		if n > 0 && (least == 0 || n < least) {
			least = n
		}
	}
	if f, err := root.Open("proc/meminfo"); err == nil {
		defer f.Close()
		for sc := bufio.NewScanner(f); sc.Scan(); {
			if v, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
				kb, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(v, "kB")), 10, 64)
				take(kb << 10)
				break
			}
		}
	}
	// 每一行是“编号:控制器:路径”，cgroup v2 的控制器是空的。上级的限额对下级也有效，所以一层层往上看；
	// 在容器里常常只看得到自己那一层，它就在最上面。
	b, _ := fs.ReadFile(root, "proc/self/cgroup")
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		p := strings.SplitN(line, ":", 3)
		if len(p) != 3 {
			continue
		}
		dir, file := "sys/fs/cgroup", "memory.max"
		if p[1] == "memory" { // cgroup v1
			dir, file = "sys/fs/cgroup/memory", "memory.limit_in_bytes"
		} else if p[1] != "" {
			continue
		}
		for at := path.Clean("/" + p[2]); ; at = path.Dir(at) {
			if v, err := fs.ReadFile(root, path.Join(dir, at, file)); err == nil {
				n, _ := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64) // 没有限额时是 max，或者一个极大的数
				take(n)
			}
			if at == "/" {
				break
			}
		}
	}
	return least
}
