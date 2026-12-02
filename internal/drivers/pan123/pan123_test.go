package pan123

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase/cnbasetest"
)

type node struct {
	id, parent int64
	name       string
	dir        bool
	trashed    bool
	data       []byte
}

type pendingUpload struct {
	parent int64
	name   string
	size   int64
	parts  map[int][]byte
	polls  int
}

type fake struct {
	srv     *httptest.Server
	mu      sync.Mutex
	token   string
	gen     int
	nodes   map[int64]*node
	next    int64
	pending map[string]*pendingUpload
	slices  int
}

func newFake(t *testing.T) *fake {
	f := &fake{nodes: map[int64]*node{}, next: 100, pending: map[string]*pendingUpload{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(parent int64, name string, dir bool, data []byte) *node {
	f.next++
	n := &node{id: f.next, parent: parent, name: name, dir: dir, data: data}
	f.nodes[n.id] = n
	return n
}

func md5hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

func reply(w http.ResponseWriter, code int, msg string, data any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": msg, "data": data})
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Platform") != "open_platform" {
		reply(w, 400, "platform", nil)
		return
	}
	if r.URL.Path == "/api/v1/access_token" {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["clientID"] != "cid" || b["clientSecret"] != "sec" {
			reply(w, 1, "client 错误", nil)
			return
		}
		f.gen++
		f.token = fmt.Sprintf("tok%d", f.gen)
		reply(w, 0, "ok", map[string]string{"accessToken": f.token, "expiredAt": time.Now().Add(24 * time.Hour).Format(time.RFC3339)})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		reply(w, 401, "token 过期", nil)
		return
	}
	if r.URL.Path == "/upload/v2/file/slice" {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			reply(w, 1, "表单", nil)
			return
		}
		file, _, err := r.FormFile("slice")
		if err != nil {
			reply(w, 1, "没有分片", nil)
			return
		}
		data, _ := io.ReadAll(file)
		if md5hex(data) != r.FormValue("sliceMD5") {
			reply(w, 1, "分片 MD5 不对", nil)
			return
		}
		no, _ := strconv.Atoi(r.FormValue("sliceNo"))
		f.pending[r.FormValue("preuploadID")].parts[no] = data
		f.slices++
		reply(w, 0, "ok", nil)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	num := func(k string) int64 {
		switch v := body[k].(type) {
		case float64:
			return int64(v)
		case string:
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
		return 0
	}
	ids := func(k string) []int64 {
		var out []int64
		arr, _ := body[k].([]any)
		for _, v := range arr {
			out = append(out, int64(v.(float64)))
		}
		return out
	}
	q := r.URL.Query()
	switch r.URL.Path {
	case "/api/v1/user/info":
		reply(w, 0, "ok", map[string]any{"uid": 1, "spaceUsed": 30, "spacePermanent": 1000, "spaceTemp": 24})
	case "/api/v2/file/list":
		parent, _ := strconv.ParseInt(q.Get("parentFileId"), 10, 64)
		last, _ := strconv.ParseInt(q.Get("lastFileId"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		var kids []*node
		for _, n := range f.nodes {
			if n.parent == parent && n.id > last {
				kids = append(kids, n)
			}
		}
		sort.Slice(kids, func(i, j int) bool { return kids[i].id < kids[j].id })
		next := int64(-1)
		if len(kids) > limit {
			kids = kids[:limit]
			next = kids[limit-1].id
		}
		list := []map[string]any{}
		for _, n := range kids {
			typ, tr := 0, 0
			if n.dir {
				typ = 1
			}
			if n.trashed {
				tr = 1
			}
			list = append(list, map[string]any{"fileId": n.id, "filename": n.name, "type": typ, "size": len(n.data), "etag": md5hex(n.data), "trashed": tr, "updateAt": "2024-05-06 07:08:09"})
		}
		reply(w, 0, "ok", map[string]any{"lastFileId": next, "fileList": list})
	case "/api/v1/file/download_info":
		id, _ := strconv.ParseInt(q.Get("fileId"), 10, 64)
		if _, ok := f.nodes[id]; !ok {
			reply(w, 5066, "文件不存在", nil)
			return
		}
		reply(w, 0, "ok", map[string]string{"downloadUrl": f.srv.URL + "/dl/" + q.Get("fileId")})
	case "/upload/v1/file/mkdir":
		n := f.add(num("parentID"), body["name"].(string), true, nil)
		reply(w, 0, "ok", map[string]int64{"dirID": n.id})
	case "/api/v1/file/name":
		n := f.nodes[num("fileId")]
		n.name = body["fileName"].(string)
		reply(w, 0, "ok", nil)
	case "/api/v1/file/move":
		for _, id := range ids("fileIDs") {
			f.nodes[id].parent = num("toParentFileID")
		}
		reply(w, 0, "ok", nil)
	case "/api/v1/file/trash":
		for _, id := range ids("fileIDs") {
			f.nodes[id].trashed = true
		}
		reply(w, 0, "ok", nil)
	case "/upload/v2/file/create":
		etag, _ := body["etag"].(string)
		name, _ := body["filename"].(string)
		parent := num("parentFileId")
		if num("duplicate") == 2 {
			for _, n := range f.nodes {
				if n.parent == parent && n.name == name && !n.trashed {
					n.trashed = true
				}
			}
		}
		for _, n := range f.nodes {
			if !n.dir && !n.trashed && md5hex(n.data) == etag {
				nn := f.add(parent, name, false, n.data)
				reply(w, 0, "ok", map[string]any{"fileID": nn.id, "reuse": true})
				return
			}
		}
		id := fmt.Sprintf("pre%d", len(f.pending)+1)
		f.pending[id] = &pendingUpload{parent: parent, name: name, size: num("size"), parts: map[int][]byte{}}
		reply(w, 0, "ok", map[string]any{"preuploadID": id, "reuse": false, "sliceSize": 4, "servers": []string{f.srv.URL}})
	case "/upload/v2/file/upload_complete":
		p := f.pending[body["preuploadID"].(string)]
		p.polls++
		if p.polls == 1 {
			// 第一次轮询还没合并完。
			reply(w, 0, "ok", map[string]any{"completed": false})
			return
		}
		var all []byte
		for i := 1; i <= len(p.parts); i++ {
			all = append(all, p.parts[i]...)
		}
		n := f.add(p.parent, p.name, false, all)
		reply(w, 0, "ok", map[string]any{"completed": true, "fileID": n.id})
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T) (*fake, *Pan123, *cnbasetest.Env) {
	f := newFake(t)
	env := cnbasetest.New(Config{ClientID: "cid", ClientSecret: "sec"}, f.srv.Client(), 3)
	d := &Pan123{api: f.srv.URL, lim: cnbase.NewLimiter(0)}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, d, env
}

func TestTokenRefresh(t *testing.T) {
	f, d, env := setup(t)
	if env.Saved("access_token") != "tok1" {
		t.Fatalf("初始化后应写回：%q", env.Saved("access_token"))
	}
	f.mu.Lock()
	f.token = "revoked"
	f.mu.Unlock()
	used, total, err := d.Space(context.Background())
	if err != nil || used != 30 || total != 1024 {
		t.Fatalf("容量：%d %d %v", used, total, err)
	}
	if env.Saved("access_token") != "tok2" {
		t.Fatalf("401 后应换新令牌并写回：%q", env.Saved("access_token"))
	}
}

func TestListAndOpen(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add(0, "many", true, nil)
	for i := 0; i < 150; i++ {
		f.add(dir.id, fmt.Sprintf("f%03d", i), false, []byte("x"))
	}
	f.add(dir.id, "gone", false, nil).trashed = true
	f.mu.Unlock()
	es, err := d.List(ctx, driver.Ref{Path: "/many"})
	if err != nil || len(es) != 150 {
		t.Fatalf("翻页并过滤回收站：%d %v", len(es), err)
	}
	if es[0].Hashes["md5"] == "" || es[0].ModTime.UTC().Hour() != 23 {
		t.Fatalf("条目信息不对：%+v", es[0])
	}
	l, err := d.Open(ctx, driver.Ref{Path: "/many/f042"}, driver.OpenOptions{Redirect: true})
	if err != nil || !strings.Contains(l.URL, "/dl/") {
		t.Fatalf("取链接：%+v %v", l, err)
	}
	if _, err := d.Open(ctx, driver.Ref{Path: "/many/gone"}, driver.OpenOptions{}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("回收站里的文件应当 ErrNotFound：%v", err)
	}
}

func TestWriteOps(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	for _, n := range []string{"a", "b"} {
		if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "a"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名应当 ErrExists：%v", err)
	}
	data := []byte("123 cloud upload test")
	e, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "f", Size: int64(len(data)), Reader: bytes.NewReader(data)})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	id, _ := strconv.ParseInt(e.ID, 10, 64)
	got, slices := f.nodes[id].data, f.slices
	f.mu.Unlock()
	if !bytes.Equal(got, data) || slices != 6 {
		t.Fatalf("分片上传：%q %d", got, slices)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "same", Size: -1, Reader: bytes.NewReader(data)}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "small", Size: 2, Reader: strings.NewReader("hi")}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.slices != 7 {
		t.Fatalf("秒传不应传分片，小文件一片：%d", f.slices)
	}
	f.mu.Unlock()
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "f", Size: 1, Reader: strings.NewReader("z")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖应当 ErrExists：%v", err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "f", Size: 1, Reader: strings.NewReader("z"), Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if es, _ := d.List(ctx, driver.Ref{Path: "/a"}); len(es) != 2 {
		t.Fatalf("覆盖后应当只有两个文件：%+v", es)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a/small"}, "s2"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/a/s2"}, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Copy(ctx, driver.Ref{Path: "/b/s2"}, driver.Ref{Path: "/a"}); err != nil {
		t.Fatalf("文件复制（秒传）：%v", err)
	}
	if _, err := d.Copy(ctx, driver.Ref{Path: "/b"}, driver.Ref{Path: "/a"}); !errors.Is(err, driver.ErrNotSupported) {
		t.Fatalf("目录复制应交给上层：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/b/s2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b/s2"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删除根目录")
	}
}
