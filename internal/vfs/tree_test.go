package vfs

import (
	"reflect"
	"testing"
)

func TestTreeLookup(t *testing.T) {
	tr := newTree()
	a := &Mount{ID: 1, Path: "/a"}
	ab := &Mount{ID: 2, Path: "/a/b"}
	x := &Mount{ID: 3, Path: "/x/y/z"}
	for _, m := range []*Mount{a, ab, x} {
		tr.insert(m)
	}
	cases := []struct {
		in    string
		mount *Mount
		inner string
	}{
		{"/a", a, "/"},
		{"/a/c/d", a, "/c/d"},
		{"/a/b", ab, "/"},
		{"/a/b/c", ab, "/c"},
		{"/a/bb", a, "/bb"},
		{"/x/y", nil, ""},
		{"/x/y/z/1", x, "/1"},
		{"/", nil, ""},
		{"/a/../a/b/./c", ab, "/c"},
	}
	for _, c := range cases {
		m, inner := tr.lookup(c.in)
		if m != c.mount || inner != c.inner {
			t.Errorf("lookup(%q) = %v %q，期望 %v %q", c.in, m, inner, c.mount, c.inner)
		}
	}
}

func TestTreeVirtual(t *testing.T) {
	tr := newTree()
	tr.insert(&Mount{ID: 1, Path: "/media/movies"})
	tr.insert(&Mount{ID: 2, Path: "/media/music"})
	tr.insert(&Mount{ID: 3, Path: "/docs"})
	names, ok := tr.virtualChildren("/")
	if !ok || !reflect.DeepEqual(names, []string{"docs", "media"}) {
		t.Fatalf("根目录的虚拟子目录不对：%v %v", names, ok)
	}
	names, ok = tr.virtualChildren("/media")
	if !ok || !reflect.DeepEqual(names, []string{"movies", "music"}) {
		t.Fatalf("/media 的虚拟子目录不对：%v", names)
	}
	if _, ok := tr.virtualChildren("/nope"); ok {
		t.Fatal("不存在的路径不应该是挂载树节点")
	}
	if n := tr.child("/media", "movies"); n == nil || n.mount == nil || n.mount.ID != 1 {
		t.Fatal("child 应该找到挂载点")
	}
}

func TestValidMountPath(t *testing.T) {
	for _, ok := range []string{"/", "/a", "/本地/备份", "a/b"} {
		if _, err := validMountPath(ok); err != nil {
			t.Errorf("%q 应该合法：%v", ok, err)
		}
	}
	if p, _ := validMountPath("/a/../b/"); p != "/b" {
		t.Errorf("挂载路径没有规范化：%q", p)
	}
}

func TestDirCacheDropPrefix(t *testing.T) {
	c := newDirCache()
	for _, k := range []string{"1:/", "1:/a", "1:/a/b", "1:/ab", "2:/a"} {
		c.put(k, nil, 1e12)
	}
	c.dropPrefix("1:/a")
	for k, want := range map[string]bool{"1:/": true, "1:/a": false, "1:/a/b": false, "1:/ab": true, "2:/a": true} {
		if _, ok := c.get(k); ok != want {
			t.Errorf("缓存 %s：存在=%v，期望 %v", k, ok, want)
		}
	}
}
