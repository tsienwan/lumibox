package onedrive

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

type fitem struct {
	id   string
	dir  bool
	data []byte
}

// fake 是一个内存里的 Graph 驱动器。
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	items   map[string]*fitem // 路径 → 条目
	refresh string
	access  string
	limit   int // 下一个请求返回 429 的次数
	chunks  int
	session map[string]string // 上传会话 → 目标路径
	buf     map[string][]byte
	polls   int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, items: map[string]*fitem{"/": {id: "root-id", dir: true}}, refresh: randHex(8), session: map[string]string{}, buf: map[string][]byte{}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) pathOf(id string) string {
	for p, it := range f.items {
		if it.id == id {
			return p
		}
	}
	return ""
}

func (f *fake) json(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fake) gerr(w http.ResponseWriter, status int, code string) {
	f.json(w, status, map[string]any{"error": map[string]string{"code": code, "message": code}})
}

func (f *fake) item(p string) map[string]any {
	it := f.items[p]
	m := map[string]any{"id": it.id, "name": path.Base(p), "lastModifiedDateTime": "2024-01-02T03:04:05Z",
		"parentReference": map[string]string{"driveId": "drv", "id": "x"}}
	if p == "/" {
		m["root"] = map[string]any{}
		m["name"] = "root"
	}
	if it.dir {
		m["folder"] = map[string]int{"childCount": 0}
	} else {
		m["size"] = len(it.data)
		m["file"] = map[string]any{"hashes": map[string]string{"sha1Hash": "ABC"}}
		m["@microsoft.graph.downloadUrl"] = f.srv.URL + "/dl/" + it.id
	}
	return m
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/oauth2/v2.0/token"):
		r.ParseForm()
		if r.Form.Get("refresh_token") != f.refresh || r.Form.Get("client_secret") != "sec" {
			f.json(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		f.refresh, f.access = randHex(8), randHex(8)
		f.json(w, 200, map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 3600})
		return
	case strings.HasPrefix(p, "/upload/"):
		if r.Header.Get("Authorization") != "" {
			f.t.Error("上传地址不应该带令牌")
		}
		f.upload(w, r, strings.TrimPrefix(p, "/upload/"))
		return
	case strings.HasPrefix(p, "/monitor/"):
		f.polls++
		if f.polls < 2 {
			f.json(w, 202, map[string]string{"status": "inProgress"})
			return
		}
		w.Header().Set("Location", f.srv.URL+"/v1.0/me/drive/items/whatever")
		w.WriteHeader(http.StatusSeeOther)
		return
	case strings.HasPrefix(p, "/dl/"):
		it := f.items[f.pathOf(strings.TrimPrefix(p, "/dl/"))]
		w.Write(it.data)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access {
		f.gerr(w, 401, "InvalidAuthenticationToken")
		return
	}
	if f.limit > 0 {
		f.limit--
		w.Header().Set("Retry-After", "0")
		f.gerr(w, 429, "activityLimitReached")
		return
	}
	rest, ok := strings.CutPrefix(p, "/v1.0/me/drive")
	if !ok {
		f.gerr(w, 404, "itemNotFound")
		return
	}
	if rest == "" {
		f.json(w, 200, map[string]any{"quota": map[string]int64{"used": 10, "total": 100}})
		return
	}
	rest = strings.TrimPrefix(rest, "/")
	var target, action string
	switch {
	case rest == "root" || strings.HasPrefix(rest, "root/"):
		target, action = "/", strings.TrimPrefix(strings.TrimPrefix(rest, "root"), "/")
	case strings.HasPrefix(rest, "root:"):
		inner := rest[len("root:"):]
		i := strings.LastIndex(inner, ":")
		target, action = inner[:i], strings.TrimPrefix(inner[i+1:], "/")
	case strings.HasPrefix(rest, "items/"):
		id, act, _ := strings.Cut(strings.TrimPrefix(rest, "items/"), "/")
		target, action = f.pathOf(id), act
	}
	f.route(w, r, target, action)
}

func (f *fake) route(w http.ResponseWriter, r *http.Request, target, action string) {
	it := f.items[target]
	body := map[string]any{}
	if r.Header.Get("Content-Type") == "application/json" {
		json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case r.Method == "PUT" && action == "content":
		if it != nil && r.URL.Query().Get("@microsoft.graph.conflictBehavior") == "fail" {
			f.gerr(w, 409, "nameAlreadyExists")
			return
		}
		data, _ := io.ReadAll(r.Body)
		f.items[target] = &fitem{id: randHex(4), data: data}
		f.json(w, 201, f.item(target))
		return
	case r.Method == "POST" && action == "createUploadSession":
		sid := randHex(4)
		f.session[sid] = target
		f.json(w, 200, map[string]string{"uploadUrl": f.srv.URL + "/upload/" + sid})
		return
	}
	if it == nil {
		f.gerr(w, 404, "itemNotFound")
		return
	}
	switch {
	case r.Method == "GET" && action == "":
		f.json(w, 200, f.item(target))
	case r.Method == "GET" && strings.HasPrefix(action, "children"):
		var kids []string
		for p := range f.items {
			if p != "/" && path.Dir(p) == target {
				kids = append(kids, p)
			}
		}
		sort.Strings(kids)
		skip, _ := strconv.Atoi(r.URL.Query().Get("skip"))
		end := min(skip+2, len(kids)) // 每页两项，测试翻页
		var vals []map[string]any
		for _, k := range kids[skip:end] {
			vals = append(vals, f.item(k))
		}
		resp := map[string]any{"value": vals}
		if end < len(kids) {
			resp["@odata.nextLink"] = f.srv.URL + r.URL.Path + "?skip=" + strconv.Itoa(end)
		}
		f.json(w, 200, resp)
	case r.Method == "POST" && action == "children":
		np := path.Join(target, body["name"].(string))
		if f.items[np] != nil {
			f.gerr(w, 409, "nameAlreadyExists")
			return
		}
		f.items[np] = &fitem{id: randHex(4), dir: true}
		f.json(w, 201, f.item(np))
	case r.Method == "PATCH":
		np := target
		if n, ok := body["name"].(string); ok {
			np = path.Join(path.Dir(target), n)
		}
		if pr, ok := body["parentReference"].(map[string]any); ok {
			np = path.Join(f.pathOf(pr["id"].(string)), path.Base(target))
		}
		if f.items[np] != nil {
			f.gerr(w, 409, "nameAlreadyExists")
			return
		}
		f.relocate(target, np, false)
		f.json(w, 200, f.item(np))
	case r.Method == "POST" && action == "copy":
		pr := body["parentReference"].(map[string]any)
		if pr["driveId"] != "drv" {
			f.t.Error("复制时应该带上驱动器 ID")
		}
		f.relocate(target, path.Join(f.pathOf(pr["id"].(string)), path.Base(target)), true)
		w.Header().Set("Location", f.srv.URL+"/monitor/"+randHex(4))
		w.WriteHeader(http.StatusAccepted)
	case r.Method == "DELETE":
		for p := range f.items {
			if p == target || strings.HasPrefix(p, target+"/") {
				delete(f.items, p)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f.gerr(w, 400, "invalidRequest")
	}
}

func (f *fake) relocate(from, to string, keep bool) {
	for p, it := range f.items {
		if p == from || strings.HasPrefix(p, from+"/") {
			np := to + strings.TrimPrefix(p, from)
			if keep {
				f.items[np] = &fitem{id: randHex(4), dir: it.dir, data: it.data}
			} else {
				f.items[np] = it
				delete(f.items, p)
			}
		}
	}
}

func (f *fake) upload(w http.ResponseWriter, r *http.Request, sid string) {
	target, ok := f.session[sid]
	if !ok {
		f.gerr(w, 404, "itemNotFound")
		return
	}
	if r.Method == "DELETE" {
		delete(f.session, sid)
		w.WriteHeader(204)
		return
	}
	var a, b, total int64
	fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &a, &b, &total)
	data, _ := io.ReadAll(r.Body)
	if a != int64(len(f.buf[sid])) || b-a+1 != int64(len(data)) {
		f.gerr(w, 416, "invalidRange")
		return
	}
	if b+1 < total && len(data)%chunkUnit != 0 {
		f.t.Error("分片没有按 320 KiB 对齐")
	}
	f.chunks++
	if f.chunks == 2 {
		// 第二块第一次失败一次，测试单块重试。
		f.chunks++
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	f.buf[sid] = append(f.buf[sid], data...)
	if b+1 < total {
		f.json(w, 202, map[string]any{"nextExpectedRanges": []string{fmt.Sprintf("%d-", b+1)}})
		return
	}
	f.items[target] = &fitem{id: randHex(4), data: f.buf[sid]}
	f.json(w, 201, f.item(target))
}

func setup(t *testing.T) (*OneDrive, *fake, *cloudtest.Env) {
	f := newFake(t)
	f.items["/data"] = &fitem{id: "data-id", dir: true}
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		f.items["/data/"+n] = &fitem{id: randHex(4), data: []byte("content of " + n)}
	}
	f.items["/data/sub"] = &fitem{id: "sub-id", dir: true}
	f.items["/other"] = &fitem{id: "other-id", dir: true}
	env := &cloudtest.Env{Cfg: Config{ClientID: "cid", ClientSecret: "sec", RefreshToken: f.refresh, ChunkSize: 1}, Client: f.srv.Client()}
	d := &OneDrive{hosts: &hosts{Login: f.srv.URL, Graph: f.srv.URL}}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	d.api.BaseDelay = time.Millisecond
	return d, f, env
}

func TestInitRefreshSaved(t *testing.T) {
	d, f, env := setup(t)
	if env.Saved("refresh_token") != f.refresh {
		t.Fatal("换发的刷新令牌没有写回")
	}
	used, total, err := d.Space(context.Background())
	if err != nil || used != 10 || total != 100 {
		t.Fatalf("容量不对：%d %d %v", used, total, err)
	}
	// 令牌被服务端作废：401 后自动刷新再试。
	f.mu.Lock()
	f.access = "revoked"
	f.mu.Unlock()
	if _, err := d.Stat(context.Background(), driver.Ref{Path: "/data"}); err != nil {
		t.Fatal(err)
	}
	if env.Saved("refresh_token") != f.refresh {
		t.Fatal("第二次换发的刷新令牌没有写回")
	}
}

func TestListPagingAndErrors(t *testing.T) {
	d, f, _ := setup(t)
	f.mu.Lock()
	f.limit = 2 // 先限流两次
	f.mu.Unlock()
	ents, err := d.List(context.Background(), driver.Ref{Path: "/data"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "a.txt,b.txt,c.txt,sub" {
		t.Fatalf("翻页结果不对：%v", names)
	}
	if ents[0].Hashes["sha1"] != "abc" || ents[0].Size != int64(len("content of a.txt")) || !ents[3].IsDir {
		t.Fatalf("条目解析不对：%+v", ents)
	}
	if _, err := d.Stat(context.Background(), driver.Ref{Path: "/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应该是 ErrNotFound：%v", err)
	}
	l, err := d.Open(context.Background(), driver.Ref{Path: "/data/a.txt"}, driver.OpenOptions{})
	if err != nil || !strings.HasPrefix(l.URL, f.srv.URL+"/dl/") || l.Expires.Before(time.Now().Add(10*time.Minute)) {
		t.Fatalf("下载链接不对：%+v %v", l, err)
	}
	if _, err := d.Open(context.Background(), driver.Ref{Path: "/data/sub"}, driver.OpenOptions{}); err == nil {
		t.Fatal("目录不能取下载链接")
	}
}

func TestWrite(t *testing.T) {
	d, f, _ := setup(t)
	ctx := context.Background()
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/data"}, "sub"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("同名目录应该是 ErrExists：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/data"}, "../x"); err == nil {
		t.Fatal("名字没有校验")
	}
	e, err := d.Rename(ctx, driver.Ref{Path: "/data/a.txt"}, "a2.txt")
	if err != nil || e.Name != "a2.txt" {
		t.Fatalf("改名失败：%+v %v", e, err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/data/a2.txt"}, "b.txt"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改成已有的名字应该是 ErrExists：%v", err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/data/a2.txt"}, driver.Ref{Path: "/other"}); err != nil {
		t.Fatal(err)
	}
	if f.items["/other/a2.txt"] == nil || f.items["/data/a2.txt"] != nil {
		t.Fatal("移动没有生效")
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/data"}, driver.Ref{Path: "/data/sub"}); err == nil {
		t.Fatal("不能移动到自己里面")
	}
	ce, err := d.Copy(ctx, driver.Ref{Path: "/data/b.txt"}, driver.Ref{Path: "/other"})
	if err != nil || ce.Name != "b.txt" || f.items["/data/b.txt"] == nil {
		t.Fatalf("复制失败：%+v %v", ce, err)
	}
	if f.polls < 2 {
		t.Fatal("复制没有轮询进度")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删根目录")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/data/sub"}); err != nil || f.items["/data/sub"] != nil {
		t.Fatalf("删除失败：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/data/sub"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("再删应该是 ErrNotFound：%v", err)
	}
}

func TestPut(t *testing.T) {
	d, f, _ := setup(t)
	ctx := context.Background()
	small := []byte("small file")
	e, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "s.txt", Size: -1, Reader: bytes.NewReader(small)})
	if err != nil || e.Size != int64(len(small)) || !bytes.Equal(f.items["/data/s.txt"].data, small) {
		t.Fatalf("小文件上传失败：%+v %v", e, err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "s.txt", Size: 1, Reader: bytes.NewReader([]byte("x"))}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该是 ErrExists：%v", err)
	}
	big := make([]byte, 5<<20+123)
	rand.Read(big)
	e, err = d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "big.bin", Size: int64(len(big)), Reader: bytes.NewReader(big), ModTime: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if e.Size != int64(len(big)) || !bytes.Equal(f.items["/data/big.bin"].data, big) {
		t.Fatal("分片上传的内容不对")
	}
	if f.chunks < 6 {
		t.Fatalf("应该分成多片：%d", f.chunks)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "u.bin", Size: -1, Reader: bytes.NewReader(big)}); err == nil {
		t.Fatal("大小未知的大文件应该拒绝")
	}
	// 覆盖。
	if _, err := d.Put(ctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "s.txt", Size: 3, Reader: bytes.NewReader([]byte("new")), Overwrite: true}); err != nil || string(f.items["/data/s.txt"].data) != "new" {
		t.Fatalf("覆盖失败：%v", err)
	}
	// 取消。
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.Put(cctx, driver.Ref{Path: "/data"}, driver.Upload{Name: "c.bin", Size: int64(len(big)), Reader: bytes.NewReader(big)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应该停止：%v", err)
	}
}
