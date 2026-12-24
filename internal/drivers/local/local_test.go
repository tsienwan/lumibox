package local

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

type testEnv struct{ cfg Config }

func (e testEnv) Config(dst any) error {
	b, _ := json.Marshal(e.cfg)
	return json.Unmarshal(b, dst)
}
func (testEnv) SaveSecret(string, string) error { return nil }
func (testEnv) HTTP() *http.Client              { return http.DefaultClient }
func (testEnv) Logger() *slog.Logger            { return slog.Default() }
func (testEnv) Limits() driver.Limits           { return driver.Limits{UploadConcurrency: 1} }

func newLocal(t *testing.T) (*Local, string) {
	dir := t.TempDir()
	l := &Local{}
	if err := l.Init(context.Background(), testEnv{Config{Root: dir}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, dir
}

// 只差大小写的可能是另一个文件，不能盖掉；没列出来的隐藏文件也一样。
func TestRenameCaseOnly(t *testing.T) {
	ctx := context.Background()
	l, dir := newLocal(t)
	for _, c := range [][2]string{{"a.txt", "A.txt"}, {".b", ".B"}} {
		os.WriteFile(filepath.Join(dir, c[0]), []byte("自己"), 0o644)
		if e, err := l.Rename(ctx, driver.Ref{Path: "/" + c[0]}, c[0]); err != nil || e.Name != c[0] {
			t.Fatalf("改成原来的名字等于没改：%v", err)
		}
		if e, err := l.Rename(ctx, driver.Ref{Path: "/" + c[0]}, c[1]); err != nil || e.Name != c[1] {
			t.Fatalf("只改大小写应该可以：%v", err)
		}
		if f, err := os.OpenFile(filepath.Join(dir, c[0]), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err != nil {
			continue // 这块硬盘不分大小写
		} else {
			f.WriteString("另一个")
			f.Close()
		}
		if _, err := l.Rename(ctx, driver.Ref{Path: "/" + c[1]}, c[0]); !errors.Is(err, driver.ErrExists) {
			t.Fatalf("%s 已经是另一个文件了：%v", c[0], err)
		}
		for i, want := range []string{"另一个", "自己"} {
			if b, _ := os.ReadFile(filepath.Join(dir, c[i])); string(b) != want {
				t.Fatalf("%s 的内容变了：%q", c[i], b)
			}
		}
	}
}

func TestLocalRoundTrip(t *testing.T) {
	ctx := context.Background()
	l, _ := newLocal(t)
	if _, err := l.Mkdir(ctx, driver.Ref{Path: "/"}, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Put(ctx, driver.Ref{Path: "/docs"}, driver.Upload{Name: "a.txt", Size: 5, Reader: strings.NewReader("hello")}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Put(ctx, driver.Ref{Path: "/docs"}, driver.Upload{Name: "a.txt", Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该报已存在：%v", err)
	}
	ents, err := l.List(ctx, driver.Ref{Path: "/docs"})
	if err != nil || len(ents) != 1 || ents[0].Name != "a.txt" || ents[0].Size != 5 {
		t.Fatalf("列目录不对：%+v %v", ents, err)
	}
	link, err := l.Open(ctx, driver.Ref{Path: "/docs/a.txt"}, driver.OpenOptions{})
	if err != nil || link.Reader == nil || link.Size != 5 {
		t.Fatalf("打开文件失败：%v", err)
	}
	rc, _ := link.Reader.ReadRange(ctx, 1, 3)
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "ell" {
		t.Fatalf("按范围读取不对：%q", b)
	}
	if _, err := l.Rename(ctx, driver.Ref{Path: "/docs/a.txt"}, "b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := l.Remove(ctx, driver.Ref{Path: "/docs"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不应该能删除根目录")
	}
	if _, err := l.Stat(ctx, driver.Ref{Path: "/docs"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应该不存在：%v", err)
	}
}

func TestLocalCannotEscape(t *testing.T) {
	ctx := context.Background()
	l, dir := newLocal(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip("这个系统上不能创建符号链接：", err)
	}
	if _, err := l.Open(ctx, driver.Ref{Path: "/link/secret"}, driver.OpenOptions{}); err == nil {
		t.Fatal("不应该能通过符号链接读到根目录以外的文件")
	}
	if _, err := l.Open(ctx, driver.Ref{Path: "/../" + filepath.Base(outside) + "/secret"}, driver.OpenOptions{}); err == nil {
		t.Fatal("不应该能用 .. 逃出根目录")
	}
	ents, _ := l.List(ctx, driver.Ref{Path: "/"})
	for _, e := range ents {
		if e.Name == "link" {
			t.Fatal("指向根目录以外的符号链接不应该出现在列表里")
		}
	}
}

func TestLocalValidName(t *testing.T) {
	ctx := context.Background()
	l, _ := newLocal(t)
	for _, n := range []string{"", ".", "..", "a/b", `a\b`} {
		if _, err := l.Mkdir(ctx, driver.Ref{Path: "/"}, n); err == nil {
			t.Errorf("名字 %q 应该被拒绝", n)
		}
	}
}

// atEOF 读完 r 之后调用 then，再报告读完：像取消和读到结尾赶在了一起。
type atEOF struct {
	r    io.Reader
	then func()
}

func (a atEOF) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if err == io.EOF {
		a.then()
	}
	return n, err
}

// 读到结尾时已经取消了的，不能拿来换下旧文件，也不留下临时文件。
func TestPutCancelAtEOF(t *testing.T) {
	l, dir := newLocal(t)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("old"), 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := l.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "a.txt", Size: -1, Reader: atEOF{strings.NewReader("half"), cancel}, Overwrite: true}); !errors.Is(err, context.Canceled) {
		t.Errorf("应该报告取消：%v", err)
	}
	ents, _ := os.ReadDir(dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); len(ents) != 1 || string(b) != "old" {
		t.Errorf("旧文件应该原样保留、没有别的文件：%v %q", ents, b)
	}
}
