package dropbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

type entry struct {
	dir  bool
	data []byte
}

type fake struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	items    map[string]*entry // 路径（以 / 开头）→ 条目
	access   string
	refresh  string
	limit    int
	sessions map[string][]byte
	appends  int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, items: map[string]*entry{}, refresh: randHex(8), sessions: map[string][]byte{}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) json(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fake) conflict(w http.ResponseWriter, summary string) {
	f.json(w, 409, map[string]any{"error_summary": summary, "error": map[string]string{".tag": "x"}})
}

func (f *fake) meta(p string) map[string]any {
	e := f.items[p]
	m := map[string]any{"name": path.Base(p), "id": "id:" + p, "path_display": p}
	if e.dir {
		m[".tag"] = "folder"
	} else {
		m[".tag"] = "file"
		m["size"] = len(e.data)
		m["server_modified"] = "2024-01-02T03:04:05Z"
		m["client_modified"] = "2023-01-02T03:04:05Z"
		m["content_hash"] = "h" + strconv.Itoa(len(e.data))
	}
	return m
}

func (f *fake) children(dir string) []string {
	var out []string
	for p := range f.items {
		if path.Dir(p) == dir && p != dir {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/token" {
		r.ParseForm()
		if r.Form.Get("refresh_token") != f.refresh || r.Form.Get("client_id") != "key" || r.Form.Get("client_secret") != "sec" {
			f.json(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		f.access = randHex(8)
		f.json(w, 200, map[string]any{"access_token": f.access, "expires_in": 14400})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access {
		f.json(w, 401, map[string]any{"error_summary": "expired_access_token/"})
		return
	}
	if f.limit > 0 {
		f.limit--
		w.Header().Set("Retry-After", "0")
		f.json(w, 429, map[string]any{"error_summary": "too_many_requests/"})
		return
	}
	var args map[string]any
	var data []byte
	if strings.HasPrefix(r.URL.Path, "/c/") {
		h := r.Header.Get("Dropbox-API-Arg")
		for _, c := range h {
			if c >= 0x80 {
				f.t.Error("Dropbox-API-Arg 里有非 ASCII 字符")
			}
		}
		json.Unmarshal([]byte(h), &args)
		data, _ = io.ReadAll(r.Body)
	} else if r.ContentLength > 0 {
		json.NewDecoder(r.Body).Decode(&args)
	}
	str := func(k string) string { s, _ := args[k].(string); return s }
	norm := func(p string) string {
		if p == "" {
			return "/"
		}
		return p
	}
	switch strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/c"), "/2") {
	case "/files/list_folder", "/files/list_folder/continue":
		dir, off := norm(str("path")), 0
		if c := str("cursor"); c != "" {
			d, o, _ := strings.Cut(c, "|")
			dir = d
			off, _ = strconv.Atoi(o)
		}
		if dir != "/" && (f.items[dir] == nil || !f.items[dir].dir) {
			f.conflict(w, "path/not_found/..")
			return
		}
		kids := f.children(dir)
		end := min(off+2, len(kids))
		var ents []map[string]any
		for _, k := range kids[off:end] {
			ents = append(ents, f.meta(k))
		}
		f.json(w, 200, map[string]any{"entries": ents, "cursor": dir + "|" + strconv.Itoa(end), "has_more": end < len(kids)})
	case "/files/get_metadata":
		if f.items[str("path")] == nil {
			f.conflict(w, "path/not_found/...")
			return
		}
		f.json(w, 200, f.meta(str("path")))
	case "/files/get_temporary_link":
		e := f.items[str("path")]
		if e == nil {
			f.conflict(w, "path/not_found/...")
			return
		}
		if e.dir {
			f.conflict(w, "path/not_file/..")
			return
		}
		f.json(w, 200, map[string]any{"metadata": f.meta(str("path")), "link": f.srv.URL + "/dl" + str("path")})
	case "/files/create_folder_v2":
		p := str("path")
		if f.items[p] != nil {
			f.conflict(w, "path/conflict/folder/..")
			return
		}
		f.items[p] = &entry{dir: true}
		f.json(w, 200, map[string]any{"metadata": f.meta(p)})
	case "/files/move_v2", "/files/copy_v2":
		from, to := str("from_path"), str("to_path")
		if f.items[from] == nil {
			f.conflict(w, "from_lookup/not_found/..")
			return
		}
		if f.items[to] != nil {
			f.conflict(w, "to/conflict/file/..")
			return
		}
		move := strings.HasSuffix(r.URL.Path, "move_v2")
		for p, e := range f.items {
			if p == from || strings.HasPrefix(p, from+"/") {
				f.items[to+strings.TrimPrefix(p, from)] = &entry{dir: e.dir, data: e.data}
				if move {
					delete(f.items, p)
				}
			}
		}
		f.json(w, 200, map[string]any{"metadata": f.meta(to)})
	case "/files/delete_v2":
		p := str("path")
		if f.items[p] == nil {
			f.conflict(w, "path_lookup/not_found/..")
			return
		}
		for k := range f.items {
			if k == p || strings.HasPrefix(k, p+"/") {
				delete(f.items, k)
			}
		}
		f.json(w, 200, map[string]any{"metadata": map[string]string{".tag": "file"}})
	case "/users/get_space_usage":
		if r.ContentLength > 0 {
			f.t.Error("get_space_usage 不应该带请求体")
		}
		f.json(w, 200, map[string]any{"used": 5, "allocation": map[string]any{".tag": "individual", "allocated": 50}})
	case "/files/upload":
		f.commit(w, args, data)
	case "/files/upload_session/start":
		sid := randHex(4)
		f.sessions[sid] = data
		f.json(w, 200, map[string]string{"session_id": sid})
	case "/files/upload_session/append_v2", "/files/upload_session/finish":
		cur := args["cursor"].(map[string]any)
		sid := cur["session_id"].(string)
		if int(cur["offset"].(float64)) != len(f.sessions[sid]) {
			f.conflict(w, "lookup_failed/incorrect_offset/..")
			return
		}
		f.sessions[sid] = append(f.sessions[sid], data...)
		if strings.HasSuffix(r.URL.Path, "append_v2") {
			f.appends++
			w.Write([]byte("null"))
			return
		}
		f.commit(w, args["commit"].(map[string]any), f.sessions[sid])
	default:
		w.WriteHeader(400)
		w.Write([]byte("unknown endpoint"))
	}
}

func (f *fake) commit(w http.ResponseWriter, c map[string]any, data []byte) {
	p := c["path"].(string)
	if f.items[p] != nil && c["mode"] != "overwrite" {
		f.conflict(w, "path/conflict/file/..")
		return
	}
	f.items[p] = &entry{data: data}
	f.json(w, 200, f.meta(p))
}

func setup(t *testing.T, root string) (*Dropbox, *fake, *cloudtest.Env) {
	f := newFake(t)
	f.items["/data"] = &entry{dir: true}
	f.items["/data/a.txt"] = &entry{data: []byte("aaa")}
	f.items["/data/b.txt"] = &entry{data: []byte("bbbb")}
	f.items["/data/c"] = &entry{dir: true}
	f.items["/other"] = &entry{dir: true}
	env := &cloudtest.Env{Cfg: Config{AppKey: "key", AppSecret: "sec", RefreshToken: f.refresh, Root: root, ChunkSize: 1}, Client: f.srv.Client()}
	d := &Dropbox{ep: &endpoints{Token: f.srv.URL + "/token", API: f.srv.URL + "/2", Content: f.srv.URL + "/c/2"}}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	d.api.BaseDelay = time.Millisecond
	return d, f, env
}

func TestListAndOpen(t *testing.T) {
	d, f, env := setup(t, "")
	ctx := context.Background()
	if env.SaveCalls() != 0 {
		t.Fatal("刷新令牌没变时不应该写回")
	}
	f.mu.Lock()
	f.limit = 2
	f.mu.Unlock()
	ents, err := d.List(ctx, driver.Ref{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 3 || ents[0].Name != "a.txt" || ents[0].Size != 3 || ents[0].Hashes["dropbox"] != "h3" || !ents[2].IsDir {
		t.Fatalf("列目录不对：%+v", ents)
	}
	if ents[0].ModTime.Year() != 2023 {
		t.Fatal("修改时间应该用客户端时间")
	}
	if _, err := d.List(ctx, driver.Ref{Path: "/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应该是 ErrNotFound：%v", err)
	}
	l, err := d.Open(ctx, driver.Ref{Path: "/data/a.txt"}, driver.OpenOptions{})
	if err != nil || l.URL != f.srv.URL+"/dl/data/a.txt" || time.Until(l.Expires) < 3*time.Hour {
		t.Fatalf("临时链接不对：%+v %v", l, err)
	}
	if _, err := d.Open(ctx, driver.Ref{Path: "/data/c"}, driver.OpenOptions{}); err == nil {
		t.Fatal("目录不能取链接")
	}
	if e, err := d.Stat(ctx, driver.Ref{Path: "/"}); err != nil || !e.IsDir {
		t.Fatal("根目录应该是目录")
	}
	used, total, err := d.Space(ctx)
	if err != nil || used != 5 || total != 50 {
		t.Fatalf("容量不对：%d %d %v", used, total, err)
	}
	// 令牌过期：401 后刷新再试。
	f.mu.Lock()
	f.access = "expired"
	f.mu.Unlock()
	if _, err := d.Stat(ctx, driver.Ref{Path: "/data/a.txt"}); err != nil {
		t.Fatal(err)
	}
}

func TestWriteWithRoot(t *testing.T) {
	d, f, _ := setup(t, "/data")
	ctx := context.Background()
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "c"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("同名应该是 ErrExists：%v", err)
	}
	if e, err := d.Mkdir(ctx, driver.Ref{Path: "/c"}, "新目录"); err != nil || !e.IsDir || f.items["/data/c/新目录"] == nil {
		t.Fatalf("新建目录失败：%v", err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a.txt"}, "b.txt"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改成已有的名字应该是 ErrExists：%v", err)
	}
	if e, err := d.Rename(ctx, driver.Ref{Path: "/a.txt"}, "a2.txt"); err != nil || e.Name != "a2.txt" {
		t.Fatalf("改名失败：%v", err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/a2.txt"}, driver.Ref{Path: "/c"}); err != nil || f.items["/data/c/a2.txt"] == nil {
		t.Fatalf("移动失败：%v", err)
	}
	if _, err := d.Copy(ctx, driver.Ref{Path: "/b.txt"}, driver.Ref{Path: "/c"}); err != nil || f.items["/data/b.txt"] == nil || f.items["/data/c/b.txt"] == nil {
		t.Fatalf("复制失败：%v", err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/c"}, driver.Ref{Path: "/c/新目录"}); err == nil {
		t.Fatal("不能移动到自己里面")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil || f.items["/data"] == nil {
		t.Fatal("不能删根目录")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/c"}); err != nil || f.items["/data/c/b.txt"] != nil {
		t.Fatalf("删除失败：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/c"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("再删应该是 ErrNotFound：%v", err)
	}
}

func TestPut(t *testing.T) {
	d, f, _ := setup(t, "")
	ctx := context.Background()
	e, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "报告.txt", Size: -1, Reader: strings.NewReader("hello"), ModTime: time.Now()})
	if err != nil || e.Size != 5 || string(f.items["/data/报告.txt"].data) != "hello" {
		t.Fatalf("小文件上传失败：%+v %v", e, err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "a.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该是 ErrExists：%v", err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "a.txt", Size: 1, Reader: strings.NewReader("x"), Overwrite: true}); err != nil || string(f.items["/data/a.txt"].data) != "x" {
		t.Fatalf("覆盖失败：%v", err)
	}
	big := make([]byte, 3<<20+5)
	rand.Read(big)
	for _, size := range []int64{int64(len(big)), -1} {
		f.appends = 0
		e, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "big" + strconv.FormatInt(size, 10), Size: size, Reader: bytes.NewReader(big)})
		if err != nil || e.Size != int64(len(big)) || !bytes.Equal(f.items["/data/big"+strconv.FormatInt(size, 10)].data, big) {
			t.Fatalf("分片上传失败（大小 %d）：%v", size, err)
		}
		if f.appends != 2 {
			t.Fatalf("应该追加两片：%d", f.appends)
		}
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/nope"}, driver.Upload{Name: "x", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("目录不存在应该是 ErrNotFound：%v", err)
	}
}

func TestAPIArg(t *testing.T) {
	in := map[string]string{"path": "/文档/😀"}
	s, _ := apiArg(in)
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			t.Fatalf("有非 ASCII 字符：%s", s)
		}
	}
	var back map[string]string
	if json.Unmarshal([]byte(s), &back) != nil || back["path"] != in["path"] || !strings.Contains(s, "d83d") {
		t.Fatalf("编码不对：%s", s)
	}
}
