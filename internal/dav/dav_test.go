package dav

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	_ "github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/store"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// broken 里的 a.txt 有 100 字节，读到一半就断，像从网盘取内容时断了线。写进来的只看读到了什么，不看上下文。
type broken struct{}

func (broken) Init(context.Context, driver.Env) error { return nil }
func (broken) Close() error                           { return nil }
func (broken) List(context.Context, driver.Ref) ([]driver.Entry, error) {
	return []driver.Entry{{Name: "a.txt", Size: 100}}, nil
}
func (broken) Open(context.Context, driver.Ref, driver.OpenOptions) (*driver.Link, error) {
	return &driver.Link{Size: 100, Reader: driver.RangeReaderFunc(func(context.Context, int64, int64) (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(strings.NewReader(strings.Repeat("x", 50)), iotest.ErrReader(io.ErrUnexpectedEOF))), nil
	})}, nil
}

func (broken) Put(_ context.Context, _ driver.Ref, up driver.Upload) (driver.Entry, error) {
	n, err := io.Copy(io.Discard, up.Reader)
	return driver.Entry{Name: up.Name, Size: n}, err
}

func init() {
	driver.Register(driver.Info{Slug: "broken-test", Name: "测试", Config: struct{}{}, New: func() driver.Driver { return broken{} }})
}

// testDAV 是用 net/http 起的 WebDAV 服务：/disk 是本地目录 dir，/broken 是上面那个。
type testDAV struct {
	*httptest.Server
	t       *testing.T
	dir     string
	pwd     string
	served  chan struct{} // 每做完一个请求给一个
	uploads atomic.Int32  // 记下了几次上传成功
}

func newDAV(t *testing.T) *testDAV {
	t.Helper()
	data := t.TempDir()
	db, err := store.Open(filepath.Join(data, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, p, auto, _ := secrets.LoadOrCreateKey("", data)
	sec, err := secrets.New(db, key, p, auto)
	if err != nil {
		t.Fatal(err)
	}
	d := &testDAV{t: t, dir: t.TempDir(), served: make(chan struct{}, 100)}
	m := vfs.New(db, sec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(m.Close)
	for _, in := range []vfs.StorageInput{
		{MountPath: "/disk", Driver: "local", Config: map[string]any{"root": d.dir}},
		{MountPath: "/broken", Driver: "broken-test", Config: map[string]any{}},
	} {
		if v, err := m.CreateStorage(context.Background(), in); err != nil || v.Status != vfs.StatusOK {
			t.Fatalf("添加存储失败：%v %s", err, v.Error)
		}
	}
	acc, err := access.New(db)
	if err != nil {
		t.Fatal(err)
	}
	users := auth.New(db)
	u, err := users.CreateUser("admin", "password1", auth.RoleAdmin, "/")
	if err != nil {
		t.Fatal(err)
	}
	if d.pwd, _, err = users.CreateAppPassword(u, "测试", []string{"/"}, false); err != nil {
		t.Fatal(err)
	}
	s := &Server{Auth: users, Access: acc, FS: m, ClientIP: func(*http.Request) string { return "127.0.0.1" },
		Record: func(e activity.Event) {
			if e.Action == "file.upload" {
				d.uploads.Add(1)
			}
		}}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
		d.served <- struct{}{}
	}))
	t.Cleanup(d.Close)
	return d
}

// send 在一条新连接上原样发出请求，rest 是请求行、地址和认证以外的头，加上空行和内容。
func (d *testDAV) send(method, p, rest string) net.Conn {
	d.t.Helper()
	c, err := net.Dial("tcp", d.Listener.Addr().String())
	if err != nil {
		d.t.Fatal(err)
	}
	req := http.Request{Header: http.Header{}}
	req.SetBasicAuth("admin", d.pwd)
	if _, err := fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: example.com\r\nAuthorization: %s\r\n%s", method, p, req.Header.Get("Authorization"), rest); err != nil {
		d.t.Fatal(err)
	}
	return c
}

// status 读出最后的状态码，跳过 100 Continue。
func (d *testDAV) status(c net.Conn) int {
	d.t.Helper()
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for r := bufio.NewReader(c); ; {
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			d.t.Fatal(err)
		}
		if resp.StatusCode != http.StatusContinue {
			return resp.StatusCode
		}
	}
}

// reset 把 /disk 换成只有一个内容是 old 的 a.txt；old 为空时什么都没有。
func (d *testDAV) reset(old string) {
	d.t.Helper()
	d.uploads.Store(0)
	ents, _ := os.ReadDir(d.dir)
	for _, e := range ents {
		os.Remove(filepath.Join(d.dir, e.Name()))
	}
	if old != "" {
		if err := os.WriteFile(filepath.Join(d.dir, "a.txt"), []byte(old), 0o644); err != nil {
			d.t.Fatal(err)
		}
	}
}

// files 列出 /disk 里的全部文件和内容，太长的只写长度。
func (d *testDAV) files() string {
	d.t.Helper()
	ents, err := os.ReadDir(d.dir)
	if err != nil {
		d.t.Fatal(err)
	}
	out := []string{}
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(d.dir, e.Name()))
		if len(b) > 20 {
			b = fmt.Appendf(nil, "（%d 字节）", len(b))
		}
		out = append(out, e.Name()+"="+string(b))
	}
	return strings.Join(out, " ")
}

// 传到一半断开的，不能当成传完了：旧文件原样保留，不留下残缺的文件，也不留下临时文件。
func TestPutCutShort(t *testing.T) {
	d := newDAV(t)
	const part = 100000
	half := strings.Repeat("x", part)
	for name, rest := range map[string]string{
		"声明了长度": "Content-Length: 200000\r\n\r\n" + half,
		"分块传输":  fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", part, half),
	} {
		for old, want := range map[string]string{"": "", "old": "a.txt=old"} {
			t.Run(name+"/"+old, func(t *testing.T) {
				d.reset(old)
				c := d.send("PUT", "/dav/disk/a.txt", rest)
				// 等到前一半已经写进临时文件，驱动在等后一半，再断开。
				for i := 0; ; i++ {
					if tmp, _ := filepath.Glob(filepath.Join(d.dir, ".lumibox-upload-*")); len(tmp) == 1 {
						if fi, err := os.Stat(tmp[0]); err == nil && fi.Size() == part {
							break
						}
					}
					if i == 1000 {
						t.Fatalf("前一半一直没写进去：%s", d.files())
					}
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(20 * time.Millisecond)
				c.Close()
				<-d.served
				if got := d.files(); got != want {
					t.Errorf("应该是 %q，得到 %q", want, got)
				}
				if d.uploads.Load() != 0 {
					t.Error("没传完的不该记成上传了")
				}
			})
		}
		// 上面的本地驱动自己也会看上下文；这里确认驱动读到的就是错误，不是正常的结尾。
		t.Run(name+"/不看上下文的驱动", func(t *testing.T) {
			d.uploads.Store(0)
			d.send("PUT", "/dav/broken/b.txt", rest).Close()
			<-d.served
			if d.uploads.Load() != 0 {
				t.Error("驱动把半截内容当成传完的了")
			}
		})
	}
}

// 传完整的照常成功，包括空文件，以及长度写少了的（多出来的不算这个请求的）。
func TestPutWhole(t *testing.T) {
	d := newDAV(t)
	for name, c := range map[string]struct{ rest, want string }{
		"声明了长度":  {"Content-Length: 3\r\n\r\nnew", "new"},
		"分块传输":   {"Transfer-Encoding: chunked\r\n\r\n3\r\nnew\r\n0\r\n\r\n", "new"},
		"空文件":    {"Content-Length: 0\r\n\r\n", ""},
		"没写长度":   {"\r\n", ""},
		"分块的空文件": {"Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n", ""},
		"先问再传":   {"Expect: 100-continue\r\nContent-Length: 3\r\n\r\nnew", "new"},
		"长度写少了":  {"Content-Length: 3\r\n\r\nnewer", "new"},
	} {
		t.Run(name, func(t *testing.T) {
			d.reset("old")
			conn := d.send("PUT", "/dav/disk/a.txt", c.rest)
			defer conn.Close()
			if code := d.status(conn); code != http.StatusCreated {
				t.Errorf("状态码是 %d", code)
			}
			<-d.served
			if got := d.files(); got != "a.txt="+c.want || d.uploads.Load() != 1 {
				t.Errorf("应该换成 %q，得到 %q，记了 %d 次", c.want, got, d.uploads.Load())
			}
		})
	}
}

// COPY 是服务器自己边读边写，读到一半断了的也一样。
func TestCopyCutShort(t *testing.T) {
	d := newDAV(t)
	c := d.send("COPY", "/dav/broken/a.txt", "Destination: /dav/disk/a.txt\r\nContent-Length: 0\r\n\r\n")
	defer c.Close()
	if code := d.status(c); code != http.StatusInternalServerError {
		t.Errorf("状态码是 %d", code)
	}
	<-d.served
	if got := d.files(); got != "" || d.uploads.Load() != 0 {
		t.Errorf("留下了 %q，记了 %d 次上传", got, d.uploads.Load())
	}
}
