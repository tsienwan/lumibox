package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cloud/cloudtest"
)

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

type obj struct {
	dir  bool
	data []byte
	mod  time.Time
}

type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	items   map[string]*obj
	pass    string
	token   string
	logins  int
	limit   int
	pending map[string]*obj // 异步复制：下一次查询时才出现
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, pass: randHex(6), pending: map[string]*obj{}, items: map[string]*obj{
		"/": {dir: true}, "/data": {dir: true}, "/data/a.txt": {data: []byte("aaa")}, "/data/b.txt": {data: []byte("bb")},
		"/data/sub": {dir: true}, "/other": {dir: true},
	}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) reply(w http.ResponseWriter, code int, msg string, data any) {
	json.NewEncoder(w).Encode(map[string]any{"code": code, "message": msg, "data": data})
}

func (f *fake) objResp(p string) map[string]any {
	o := f.items[p]
	m := map[string]any{"name": path.Base(p), "size": len(o.data), "is_dir": o.dir, "modified": "2024-01-02T03:04:05Z", "sign": "sig", "hashinfo": `{"md5":"m"}`}
	if !o.dir {
		m["raw_url"] = ""
	}
	return m
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limit > 0 {
		f.limit--
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	for p, o := range f.pending {
		f.items[p] = o
		delete(f.pending, p)
	}
	if r.URL.Path == "/api/auth/login" {
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		if b["username"] != "admin" || b["password"] != f.pass {
			f.reply(w, 400, "password is incorrect", nil)
			return
		}
		f.logins++
		f.token = randHex(8)
		f.reply(w, 200, "success", map[string]string{"token": f.token})
		return
	}
	if r.Header.Get("Authorization") != f.token {
		f.reply(w, 401, "token is expired", nil)
		return
	}
	if r.URL.Path == "/api/fs/put" {
		p, _ := url.PathUnescape(r.Header.Get("File-Path"))
		if f.items[p] != nil && r.Header.Get("Overwrite") == "false" {
			f.reply(w, 403, "file exists", nil)
			return
		}
		data, _ := io.ReadAll(r.Body)
		ms, _ := strconv.ParseInt(r.Header.Get("Last-Modified"), 10, 64)
		f.items[p] = &obj{data: data, mod: time.UnixMilli(ms)}
		f.reply(w, 200, "success", nil)
		return
	}
	var b struct {
		Path     string   `json:"path"`
		Password string   `json:"password"`
		Name     string   `json:"name"`
		SrcDir   string   `json:"src_dir"`
		DstDir   string   `json:"dst_dir"`
		Dir      string   `json:"dir"`
		Names    []string `json:"names"`
	}
	json.NewDecoder(r.Body).Decode(&b)
	notFound := func() { f.reply(w, 500, "failed get objs: object not found", nil) }
	switch r.URL.Path {
	case "/api/fs/list":
		if b.Password != "mp" {
			f.reply(w, 403, "password is incorrect or you have no permission", nil)
			return
		}
		if o := f.items[b.Path]; o == nil || !o.dir {
			notFound()
			return
		}
		var kids []string
		for p := range f.items {
			if p != "/" && path.Dir(p) == b.Path {
				kids = append(kids, p)
			}
		}
		sort.Strings(kids)
		content := []map[string]any{}
		for _, k := range kids {
			content = append(content, f.objResp(k))
		}
		f.reply(w, 200, "success", map[string]any{"content": content, "total": len(content)})
	case "/api/fs/get":
		if f.items[b.Path] == nil {
			notFound()
			return
		}
		f.reply(w, 200, "success", f.objResp(b.Path))
	case "/api/fs/mkdir":
		f.items[b.Path] = &obj{dir: true}
		f.reply(w, 200, "success", nil)
	case "/api/fs/rename":
		f.move(b.Path, path.Join(path.Dir(b.Path), b.Name), false)
		f.reply(w, 200, "success", nil)
	case "/api/fs/move", "/api/fs/copy":
		for _, n := range b.Names {
			src := path.Join(b.SrcDir, n)
			if f.items[src] == nil {
				notFound()
				return
			}
			f.move(src, path.Join(b.DstDir, n), r.URL.Path == "/api/fs/copy")
		}
		f.reply(w, 200, "success", nil)
	case "/api/fs/remove":
		for _, n := range b.Names {
			p := path.Join(b.Dir, n)
			for k := range f.items {
				if k == p || strings.HasPrefix(k, p+"/") {
					delete(f.items, k)
				}
			}
		}
		f.reply(w, 200, "success", nil)
	default:
		w.WriteHeader(404)
	}
}

func (f *fake) move(from, to string, copy bool) {
	for p, o := range f.items {
		if p == from || strings.HasPrefix(p, from+"/") {
			np := to + strings.TrimPrefix(p, from)
			if copy {
				f.pending[np] = &obj{dir: o.dir, data: o.data}
			} else {
				f.items[np] = o
				delete(f.items, p)
			}
		}
	}
}

func setup(t *testing.T) (*Remote, *fake) {
	f := newFake(t)
	env := &cloudtest.Env{Cfg: Config{Address: f.srv.URL + "/", Username: "admin", Password: f.pass, MetaPassword: "mp", Root: "/data"}, Client: f.srv.Client()}
	r := &Remote{}
	if err := r.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	r.api.BaseDelay = time.Millisecond
	return r, f
}

func TestListOpenRelogin(t *testing.T) {
	r, f := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.limit = 1
	f.mu.Unlock()
	ents, err := r.List(ctx, driver.Ref{Path: "/"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 3 || ents[0].Name != "a.txt" || ents[0].Size != 3 || ents[0].Hashes["md5"] != "m" || !ents[2].IsDir {
		t.Fatalf("列目录不对：%+v", ents)
	}
	if _, err := r.Stat(ctx, driver.Ref{Path: "/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应该是 ErrNotFound：%v", err)
	}
	// 会话过期：重新登录再试。
	f.mu.Lock()
	f.token = "expired"
	f.mu.Unlock()
	l, err := r.Open(ctx, driver.Ref{Path: "/a.txt"}, driver.OpenOptions{})
	if err != nil || l.URL != f.srv.URL+"/d/data/a.txt?sign=sig" {
		t.Fatalf("下载地址不对：%+v %v", l, err)
	}
	if f.logins != 2 {
		t.Fatalf("应该重新登录一次：%d", f.logins)
	}
}

func TestWriteRemote(t *testing.T) {
	r, f := setup(t)
	ctx := context.Background()
	if _, err := r.Mkdir(ctx, driver.Ref{Path: "/"}, "sub"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("同名应该是 ErrExists：%v", err)
	}
	if e, err := r.Mkdir(ctx, driver.Ref{Path: "/"}, "new"); err != nil || !e.IsDir {
		t.Fatalf("新建目录失败：%v", err)
	}
	if e, err := r.Rename(ctx, driver.Ref{Path: "/a.txt"}, "c.txt"); err != nil || e.Name != "c.txt" {
		t.Fatalf("改名失败：%v", err)
	}
	if _, err := r.Rename(ctx, driver.Ref{Path: "/c.txt"}, "b.txt"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改成已有名字应该是 ErrExists：%v", err)
	}
	f.items["/data/C.txt"] = &obj{data: []byte("另一个")}
	if _, err := r.Rename(ctx, driver.Ref{Path: "/c.txt"}, "C.txt"); !errors.Is(err, driver.ErrExists) || string(f.items["/data/C.txt"].data) != "另一个" {
		t.Fatalf("只差大小写的是另一个文件，不能盖掉：%v", err)
	}
	delete(f.items, "/data/C.txt")
	for _, name := range []string{"C.txt", "c.txt"} {
		if e, err := r.Rename(ctx, driver.Ref{Path: "/" + map[string]string{"C.txt": "c.txt", "c.txt": "C.txt"}[name]}, name); err != nil || e.Name != name {
			t.Fatalf("只改大小写应该可以：%v", err)
		}
	}
	if _, err := r.Move(ctx, driver.Ref{Path: "/c.txt"}, driver.Ref{Path: "/sub"}); err != nil || f.items["/data/sub/c.txt"] == nil {
		t.Fatalf("移动失败：%v", err)
	}
	if e, err := r.Copy(ctx, driver.Ref{Path: "/b.txt"}, driver.Ref{Path: "/sub"}); err != nil || e.Name != "b.txt" {
		t.Fatalf("复制失败：%v", err)
	}
	if err := r.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删根目录")
	}
	if err := r.Remove(ctx, driver.Ref{Path: "/sub"}); err != nil || f.items["/data/sub/b.txt"] != nil {
		t.Fatalf("删除失败：%v", err)
	}
	if err := r.Remove(ctx, driver.Ref{Path: "/sub"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("再删应该是 ErrNotFound：%v", err)
	}
	mt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if e, err := r.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "上传 #1.txt", Size: 5, Reader: strings.NewReader("hello"), ModTime: mt}); err != nil || e.Size != 5 {
		t.Fatalf("上传失败：%+v %v", e, err)
	}
	if o := f.items["/data/上传 #1.txt"]; o == nil || string(o.data) != "hello" || !o.mod.Equal(mt) {
		t.Fatal("上传的内容或时间不对")
	}
	if _, err := r.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "b.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该是 ErrExists：%v", err)
	}
	if _, err := r.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "b.txt", Size: -1, Reader: strings.NewReader("xyz"), Overwrite: true}); err != nil || string(f.items["/data/b.txt"].data) != "xyz" {
		t.Fatalf("覆盖失败：%v", err)
	}
}
