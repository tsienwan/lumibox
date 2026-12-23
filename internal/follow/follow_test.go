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
