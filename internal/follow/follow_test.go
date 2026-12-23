package follow

import "testing"

func TestNew(t *testing.T) {
	mv := Move{From: "/a/b", To: "/x", Stay: []string{"/a/b/mnt"}, Taken: []string{"/x/other"}}
	for p, want := range map[string]string{
		"/a/b": "/x", "/a/b/c/d": "/x/c/d", "/a/b/mnt2": "/x/mnt2", // 跟着走的
		"/a": "", "/a/bc": "", "/a/b0": "", "/a/b/mnt": "", "/a/b/mnt/z": "", "/": "", // 没动的
	} {
		if got, ok := mv.New(p); got != want || ok != (want != "") {
			t.Errorf("%s → %q %v，应为 %q", p, got, ok, want)
		}
	}
	if mv.Keeps("/x/c") || !mv.Keeps("/x/other/c") || !(Move{Merge: true}).Keeps("/x/c") {
		t.Error("哪里已有的设置优先，判断得不对")
	}
	if got, _ := (Move{From: "/", To: "/nas"}).New("/"); got != "/nas" {
		t.Errorf("根目录换到 /nas：%q", got)
	}
	if got, _ := (Move{From: "/nas", To: "/"}).New("/nas/a"); got != "/a" {
		t.Errorf("/nas 换到根目录：%q", got)
	}
}

func TestRenamed(t *testing.T) {
	for _, c := range []struct {
		from, to string
		want     bool
	}{{"/a/b", "/a/c", true}, {"/nas", "/disk", true}, {"/a/b", "/b", false}, {"/a/b", "/a/c/b", false}, {"/", "/nas", false}, {"/nas", "/", false}, {"/a", "/a/b", false}} {
		if got := (Move{From: c.from, To: c.to}).Renamed(); got != c.want {
			t.Errorf("%s → %s：%v", c.from, c.to, got)
		}
	}
}

// 限制按只差大小写这类写法的路径也算一份，原来就写对的和 New 一样。
func TestNewFolded(t *testing.T) {
	mv := Move{From: "/a/Big", To: "/x", Stay: []string{"/a/Big/mnt"}}
	for p, want := range map[string]string{
		"/a/Big": "/x", "/a/Big/C": "/x/C", // 正好写着 From
		"/a/big": "/x", "/A/BIG./C": "/x/C", "/a/big/Sub/Dir": "/x/Sub/Dir", // 下面几段照原来的写法
		"/a": "", "/a/bigger": "", "/a/Big/mnt/z": "", "/": "", // 没动的
	} {
		if got, ok := mv.NewFolded(p); ok != (want != "") || ok && got != want {
			t.Errorf("%s → %q %v，应为 %q", p, got, ok, want)
		}
	}
	if np, ok := (Move{From: "/a/big", To: "/a/BIG"}).NewFolded("/a/Big/x"); ok {
		t.Errorf("只是换个大小写写法时，原来的限制本来就管着那里：%s", np)
	}
	if np, _ := (Move{From: "/nas", To: "/"}).NewFolded("/NAS/x"); np != "/x" {
		t.Errorf("/NAS/x 换到根目录：%q", np)
	}
}
