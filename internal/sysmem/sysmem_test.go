package sysmem

import (
	"runtime/debug"
	"testing"
	"testing/fstest"
)

func TestLimit(t *testing.T) {
	const mem = "MemTotal:        8000000 kB\nMemFree:          100000 kB\n"
	const mb = 1 << 20
	for name, c := range map[string]struct {
		files map[string]string
		want  int64
	}{
		"查不到":             {nil, 0},
		"没有限额":            {map[string]string{"proc/meminfo": mem, "proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "max\n"}, 8000000 << 10},
		"容器里":             {map[string]string{"proc/meminfo": mem, "proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "1073741824\n"}, 1024 * mb},
		"systemd 服务，上级更小": {map[string]string{"proc/meminfo": mem, "proc/self/cgroup": "0::/a.slice/b.service\n", "sys/fs/cgroup/a.slice/memory.max": "268435456\n", "sys/fs/cgroup/a.slice/b.service/memory.max": "536870912\n"}, 256 * mb},
		"cgroup v1":       {map[string]string{"proc/meminfo": mem, "proc/self/cgroup": "5:cpu,cpuacct:/x\n4:memory:/docker/abc\n", "sys/fs/cgroup/memory/memory.limit_in_bytes": "536870912\n"}, 512 * mb},
		"v1 没有限额":         {map[string]string{"proc/meminfo": mem, "proc/self/cgroup": "4:memory:/\n", "sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n"}, 8000000 << 10},
	} {
		root := fstest.MapFS{}
		for p, s := range c.files {
			root[p] = &fstest.MapFile{Data: []byte(s)}
		}
		if got := limit(root); got != c.want {
			t.Errorf("%s：得到 %d，应该是 %d", name, got, c.want)
		}
	}
}

func TestProtect(t *testing.T) {
	old := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(old)
	t.Setenv("GOMEMLIMIT", "900MiB")
	debug.SetMemoryLimit(900 << 20)
	if Protect(); debug.SetMemoryLimit(-1) != 900<<20 {
		t.Fatal("用户自己设了的不该改")
	}
	t.Setenv("GOMEMLIMIT", "")
	if Protect(); Limit() > 0 && debug.SetMemoryLimit(-1) != Limit()/4*3 {
		t.Fatalf("应该是能用的四分之三，得到 %d", debug.SetMemoryLimit(-1))
	}
}
