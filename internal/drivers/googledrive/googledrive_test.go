package googledrive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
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

type gfile struct {
	ID      string
	Name    string
	Mime    string
	Parents []string
	Data    []byte
	Trashed bool
	Created int
}

type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	files   map[string]*gfile
	seq     int
	access  string
	refresh string
	limit   int
	session map[string]*upSession
	puts    int
	queries int
}

type upSession struct {
	meta   map[string]any
	update string
	buf    []byte
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, files: map[string]*gfile{}, refresh: randHex(8), session: map[string]*upSession{}}
	f.files["rootid"] = &gfile{ID: "rootid", Name: "My Drive", Mime: folderMime}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(parent, name, mime string, data []byte) *gfile {
	f.seq++
	id := fmt.Sprintf("id%02d%s", f.seq, randHex(4))
	g := &gfile{ID: id, Name: name, Mime: mime, Parents: []string{parent}, Data: data, Created: f.seq}
	f.files[id] = g
	return g
}

func (f *fake) meta(g *gfile) map[string]any {
	m := map[string]any{"id": g.ID, "name": g.Name, "mimeType": g.Mime, "parents": g.Parents, "modifiedTime": "2024-01-02T03:04:05Z"}
	if g.Mime != folderMime && !strings.HasPrefix(g.Mime, appsPrefix) {
		m["size"] = strconv.Itoa(len(g.Data))
		m["md5Checksum"] = "m" + g.ID
	}
	return m
}

func (f *fake) json(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fake) gerr(w http.ResponseWriter, status int, reason string) {
	f.json(w, status, map[string]any{"error": map[string]any{"code": status, "message": reason, "errors": []map[string]string{{"reason": reason}}}})
}

var qRe = regexp.MustCompile(`^'((?:[^'\\]|\\.)*)' in parents and (?:name = '((?:[^'\\]|\\.)*)' and )?trashed = false$`)

func unq(s string) string { return strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(s) }

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	if p == "/token" {
		r.ParseForm()
		if r.Form.Get("refresh_token") != f.refresh {
			f.json(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		f.access = randHex(8)
		f.json(w, 200, map[string]any{"access_token": f.access, "expires_in": 3600})
		return
	}
	if strings.HasPrefix(p, "/session/") {
		f.uploadChunk(w, r, strings.TrimPrefix(p, "/session/"))
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access {
		f.gerr(w, 401, "authError")
		return
	}
	if f.limit > 0 {
		f.limit--
		f.gerr(w, 403, "userRateLimitExceeded")
		return
	}
	if r.URL.Query().Get("supportsAllDrives") != "true" {
		f.t.Errorf("没有带 supportsAllDrives：%s", r.URL)
	}
	body := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		json.NewDecoder(r.Body).Decode(&body)
	}
	q := r.URL.Query()
	switch {
	case p == "/upload/files" && r.Method == "POST", strings.HasPrefix(p, "/upload/files/") && r.Method == "PATCH":
		if q.Get("uploadType") != "resumable" {
			f.gerr(w, 400, "badRequest")
			return
		}
		sid := randHex(4)
		f.session[sid] = &upSession{meta: body, update: strings.TrimPrefix(p, "/upload/files/")}
		if p == "/upload/files" {
			f.session[sid].update = ""
		}
		w.Header().Set("Location", f.srv.URL+"/session/"+sid)
		w.WriteHeader(200)
	case p == "/api/about":
		f.json(w, 200, map[string]any{"storageQuota": map[string]string{"limit": "100", "usage": "7"}})
	case p == "/api/files" && r.Method == "GET":
		f.queries++
		m := qRe.FindStringSubmatch(q.Get("q"))
		if m == nil {
			f.gerr(w, 400, "invalidQuery")
			return
		}
		parent, name := unq(m[1]), unq(m[2])
		var hits []*gfile
		for _, g := range f.files {
			if !g.Trashed && len(g.Parents) > 0 && g.Parents[0] == parent && (m[2] == "" || g.Name == name) {
				hits = append(hits, g)
			}
		}
		sort.Slice(hits, func(a, b int) bool { return hits[a].Created < hits[b].Created })
		off, _ := strconv.Atoi(q.Get("pageToken"))
		end := min(off+2, len(hits))
		var out []map[string]any
		for _, g := range hits[off:end] {
			out = append(out, f.meta(g))
		}
		resp := map[string]any{"files": out}
		if end < len(hits) {
			resp["nextPageToken"] = strconv.Itoa(end)
		}
		f.json(w, 200, resp)
	case p == "/api/files" && r.Method == "POST":
		parents := body["parents"].([]any)
		g := f.add(parents[0].(string), body["name"].(string), body["mimeType"].(string), nil)
		f.json(w, 200, f.meta(g))
	case strings.HasPrefix(p, "/api/files/"):
		id, act, _ := strings.Cut(strings.TrimPrefix(p, "/api/files/"), "/")
		if id == "root" {
			id = "rootid"
		}
		g := f.files[id]
		if g == nil || g.Trashed {
			f.gerr(w, 404, "notFound")
			return
		}
		switch {
		case r.Method == "GET" && act == "export":
			w.Write([]byte("exported " + g.Name + " as " + q.Get("mimeType")))
		case r.Method == "GET" && q.Get("alt") == "media":
			w.Write(g.Data)
		case r.Method == "GET":
			f.json(w, 200, f.meta(g))
		case r.Method == "PATCH":
			if n, ok := body["name"].(string); ok {
				g.Name = n
			}
			if t, ok := body["trashed"].(bool); ok {
				g.Trashed = t
			}
			if a := q.Get("addParents"); a != "" {
				if q.Get("removeParents") != strings.Join(g.Parents, ",") {
					f.t.Error("移动时没有去掉原来的父目录")
				}
				g.Parents = []string{a}
			}
			f.json(w, 200, f.meta(g))
		case r.Method == "POST" && act == "copy":
			parents := body["parents"].([]any)
			c := f.add(parents[0].(string), body["name"].(string), g.Mime, g.Data)
			f.json(w, 200, f.meta(c))
		default:
			f.gerr(w, 400, "badRequest")
		}
	default:
		f.gerr(w, 404, "notFound")
	}
}

func (f *fake) uploadChunk(w http.ResponseWriter, r *http.Request, sid string) {
	s := f.session[sid]
	if s == nil {
		f.gerr(w, 404, "notFound")
		return
	}
	f.puts++
	data, _ := io.ReadAll(r.Body)
	cr := r.Header.Get("Content-Range")
	var a, b int64
	var total string
	if strings.HasPrefix(cr, "bytes */") {
		total = strings.TrimPrefix(cr, "bytes */")
	} else {
		fmt.Sscanf(cr, "bytes %d-%d/%s", &a, &b, &total)
		if a != int64(len(s.buf)) || b-a+1 != int64(len(data)) {
			f.gerr(w, 400, "badRange")
			return
		}
		if total == "*" && len(data)%chunkUnit != 0 {
			f.t.Error("中间的分片没有按 256 KiB 对齐")
		}
	}
	s.buf = append(s.buf, data...)
	if total == "*" || strconv.Itoa(len(s.buf)) != total {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(s.buf)-1))
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	var g *gfile
	if s.update != "" {
		g = f.files[s.update]
		g.Data = s.buf
	} else {
		g = f.add(s.meta["parents"].([]any)[0].(string), s.meta["name"].(string), "application/octet-stream", s.buf)
	}
	f.json(w, 200, f.meta(g))
}

func setup(t *testing.T) (*GoogleDrive, *fake, map[string]*gfile) {
	f := newFake(t)
	ids := map[string]*gfile{}
	ids["data"] = f.add("rootid", "data", folderMime, nil)
	ids["other"] = f.add("rootid", "other", folderMime, nil)
	ids["a"] = f.add(ids["data"].ID, "a.txt", "text/plain", []byte("aaa"))
	ids["dup1"] = f.add(ids["data"].ID, "dup.txt", "text/plain", []byte("first"))
	ids["dup2"] = f.add(ids["data"].ID, "dup.txt", "text/plain", []byte("second"))
	ids["doc"] = f.add(ids["data"].ID, "Report", appsPrefix+"document", nil)
	ids["form"] = f.add(ids["data"].ID, "Survey", appsPrefix+"form", nil)
	ids["quote"] = f.add(ids["data"].ID, "it's.txt", "text/plain", []byte("q"))
	env := &cloudtest.Env{Cfg: Config{ClientID: "cid", ClientSecret: "sec", RefreshToken: f.refresh, GoogleDocs: "export", ChunkSize: 1}, Client: f.srv.Client()}
	g := &GoogleDrive{ep: &endpoints{Token: f.srv.URL + "/token", API: f.srv.URL + "/api", Upload: f.srv.URL + "/upload"}}
	if err := g.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	g.api.BaseDelay = time.Millisecond
	return g, f, ids
}

func TestListAndResolve(t *testing.T) {
	g, f, ids := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.limit = 1 // 403 限流也要重试
	f.mu.Unlock()
	ents, err := g.List(ctx, driver.Ref{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name)
	}
	want := "a.txt,dup.txt,dup [" + ids["dup2"].ID[:8] + "].txt,Report.docx,it's.txt"
	if strings.Join(names, ",") != want {
		t.Fatalf("列目录不对：\n%v\n%v", strings.Join(names, ","), want)
	}
	// 冷缓存时按路径解析：重名的第二个、导出的文档、带引号的名字。
	g2, _, ids2 := setup(t)
	for _, p := range []string{"/data/dup [" + ids2["dup2"].ID[:8] + "].txt", "/data/it's.txt", "/data/Report.docx"} {
		if _, err := g2.Stat(ctx, driver.Ref{Path: p}); err != nil {
			t.Fatalf("解析 %s 失败：%v", p, err)
		}
	}
	if _, err := g.Stat(ctx, driver.Ref{Path: "/data/nope.txt"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应该是 ErrNotFound：%v", err)
	}
	// 缓存命中时不再查询。
	f.mu.Lock()
	before := f.queries
	f.mu.Unlock()
	g.Open(ctx, driver.Ref{Path: "/data/a.txt"}, driver.OpenOptions{})
	if f.queries != before {
		t.Fatal("缓存没有生效")
	}
}

func TestOpen(t *testing.T) {
	g, f, _ := setup(t)
	ctx := context.Background()
	l, err := g.Open(ctx, driver.Ref{Path: "/data/dup.txt"}, driver.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if l.Header.Get("Authorization") == "" || time.Until(l.Expires) < 10*time.Minute {
		t.Fatalf("链接没带认证头或有效期不对：%+v", l)
	}
	req, _ := http.NewRequest("GET", l.URL, nil)
	req.Header = l.Header
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "first" {
		t.Fatalf("下载内容不对：%q", b)
	}
	l, err = g.Open(ctx, driver.Ref{Path: "/data/Report.docx"}, driver.OpenOptions{})
	if err != nil || l.Reader == nil {
		t.Fatalf("导出失败：%v", err)
	}
	rc, _ := l.Reader.ReadRange(ctx, 9, 6)
	b, _ = io.ReadAll(rc)
	if string(b) != "Report" || l.Size == 0 {
		t.Fatalf("导出内容不对：%q", b)
	}
	if _, err := g.Rename(ctx, driver.Ref{Path: "/data/Report.docx"}, "x.docx"); err == nil {
		t.Fatal("导出的文档不能改名")
	}
	used, total, err := g.Space(ctx)
	if err != nil || used != 7 || total != 100 {
		t.Fatalf("容量不对：%d %d %v", used, total, err)
	}
}

func TestWrite(t *testing.T) {
	g, f, ids := setup(t)
	ctx := context.Background()
	if _, err := g.Mkdir(ctx, driver.Ref{Path: "/data"}, "a.txt"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("同名应该是 ErrExists：%v", err)
	}
	e, err := g.Mkdir(ctx, driver.Ref{Path: "/data"}, "new")
	if err != nil || !e.IsDir {
		t.Fatalf("新建目录失败：%v", err)
	}
	if _, err := g.List(ctx, driver.Ref{Path: "/data/new"}); err != nil {
		t.Fatal(err)
	}
	f.add(ids["data"].ID, "A.txt", "text/plain", []byte("另一个"))
	if _, err := g.Rename(ctx, driver.Ref{Path: "/data/a.txt"}, "A.txt"); !errors.Is(err, driver.ErrExists) || ids["a"].Name != "a.txt" {
		t.Fatalf("只差大小写的是另一个文件：%v", err)
	}
	if e, err := g.Rename(ctx, driver.Ref{Path: "/data/a.txt"}, "a.TXT"); err != nil || e.Name != "a.TXT" {
		t.Fatalf("只改大小写应该可以：%v", err)
	}
	if _, err := g.Rename(ctx, driver.Ref{Path: "/data/a.TXT"}, "a.txt"); err != nil {
		t.Fatal(err)
	}
	if e, err := g.Rename(ctx, driver.Ref{Path: "/data/a.txt"}, "b.txt"); err != nil || e.Name != "b.txt" || ids["a"].Name != "b.txt" {
		t.Fatalf("改名失败：%v", err)
	}
	if _, err := g.Stat(ctx, driver.Ref{Path: "/data/a.txt"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatal("改名后旧路径应该不存在")
	}
	if _, err := g.Move(ctx, driver.Ref{Path: "/data/b.txt"}, driver.Ref{Path: "/other"}); err != nil || ids["a"].Parents[0] != ids["other"].ID {
		t.Fatalf("移动失败：%v", err)
	}
	if _, err := g.Stat(ctx, driver.Ref{Path: "/other/b.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Copy(ctx, driver.Ref{Path: "/data/new"}, driver.Ref{Path: "/other"}); !errors.Is(err, driver.ErrNotSupported) {
		t.Fatalf("复制目录应该交给上层：%v", err)
	}
	if _, err := g.Copy(ctx, driver.Ref{Path: "/other/b.txt"}, driver.Ref{Path: "/data"}); err != nil {
		t.Fatal(err)
	}
	if err := g.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删根目录")
	}
	if err := g.Remove(ctx, driver.Ref{Path: "/other/b.txt"}); err != nil || !ids["a"].Trashed {
		t.Fatalf("删除应该进回收站：%v", err)
	}
	if _, err := g.Stat(ctx, driver.Ref{Path: "/other/b.txt"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatal("删除后应该不存在")
	}
	_ = f
}

func TestPut(t *testing.T) {
	g, f, ids := setup(t)
	ctx := context.Background()
	e, err := g.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "s.txt", Size: 5, Reader: strings.NewReader("hello")})
	if err != nil || e.Size != 5 {
		t.Fatalf("小文件上传失败：%+v %v", e, err)
	}
	if _, err := g.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该是 ErrExists：%v", err)
	}
	if _, err := g.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "empty", Size: 0, Reader: strings.NewReader("")}); err != nil {
		t.Fatalf("空文件上传失败：%v", err)
	}
	big := make([]byte, 2<<20+77)
	rand.Read(big)
	f.puts = 0
	e, err = g.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "big.bin", Size: -1, Reader: bytes.NewReader(big)})
	if err != nil || e.Size != int64(len(big)) || f.puts != 3 {
		t.Fatalf("大小未知的分片上传失败：%+v %v，%d 片", e, err, f.puts)
	}
	l, _ := g.Open(ctx, driver.Ref{Path: "/data/big.bin"}, driver.OpenOptions{})
	if l == nil || l.Size != int64(len(big)) {
		t.Fatal("上传后的文件取不到")
	}
	// 覆盖：更新原文件的内容，ID 不变。
	if _, err := g.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "a.txt", Size: 3, Reader: strings.NewReader("new"), Overwrite: true}); err != nil || string(ids["a"].Data) != "new" {
		t.Fatalf("覆盖失败：%v", err)
	}
}
