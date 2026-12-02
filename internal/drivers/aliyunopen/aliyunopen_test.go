package aliyunopen

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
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
	id, parent, name string
	folder           bool
	data             []byte
	parts            map[int][]byte
}

// fake 是一个极简的阿里云盘开放平台。
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	refresh string // 当前有效的刷新令牌
	access  string // 当前有效的访问令牌
	gen     int
	nodes   map[string]*node
	next    int
	calls   map[string]int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, refresh: "rt1", nodes: map[string]*node{"root": {id: "root", folder: true}}, calls: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(parent, name string, folder bool, data []byte) *node {
	f.next++
	n := &node{id: "f" + strconv.Itoa(f.next), parent: parent, name: name, folder: folder, data: data}
	f.nodes[n.id] = n
	return n
}

func (f *fake) child(parent, name string) *node {
	for _, n := range f.nodes {
		if n.parent == parent && n.name == name && n.parts == nil {
			return n
		}
	}
	return nil
}

func (f *fake) fileJSON(n *node) map[string]any {
	typ := "file"
	if n.folder {
		typ = "folder"
	}
	sum := sha1.Sum(n.data)
	return map[string]any{"file_id": n.id, "name": n.name, "type": typ, "size": len(n.data),
		"content_hash": strings.ToUpper(hex.EncodeToString(sum[:])), "updated_at": "2024-01-02T03:04:05.000Z"}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[r.URL.Path]++
	if strings.HasPrefix(r.URL.Path, "/up/") {
		f.calls["/up/"]++
		parts := strings.Split(r.URL.Path, "/")
		n := f.nodes[parts[2]]
		no, _ := strconv.Atoi(parts[3])
		b, _ := io.ReadAll(r.Body)
		n.parts[no] = b
		w.WriteHeader(http.StatusOK)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	str := func(k string) string { s, _ := body[k].(string); return s }
	if r.URL.Path == "/oauth/access_token" {
		if str("client_id") != "cid" || str("client_secret") != "secret" || str("refresh_token") != f.refresh {
			writeJSON(w, 400, map[string]string{"code": "InvalidParameter.RefreshToken", "message": "bad"})
			return
		}
		f.gen++
		f.refresh, f.access = fmt.Sprintf("rt%d", f.gen+1), fmt.Sprintf("at%d", f.gen+1)
		writeJSON(w, 200, map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 7200})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access || f.access == "" {
		writeJSON(w, 401, map[string]string{"code": "AccessTokenInvalid", "message": "expired"})
		return
	}
	notFound := func() { writeJSON(w, 404, map[string]string{"code": "NotFound.File", "message": "not found"}) }
	get := func(k string) *node { return f.nodes[str(k)] }
	switch r.URL.Path {
	case "/adrive/v1.0/user/getDriveInfo":
		writeJSON(w, 200, map[string]string{"user_id": "u", "default_drive_id": "d0", "resource_drive_id": "d1"})
	case "/adrive/v1.0/user/getSpaceInfo":
		writeJSON(w, 200, map[string]any{"personal_space_info": map[string]int64{"total_size": 1000, "used_size": 10}})
	case "/adrive/v1.0/openFile/list":
		if str("drive_id") != "d1" {
			writeJSON(w, 400, map[string]string{"code": "InvalidParameter", "message": "drive"})
			return
		}
		p := get("parent_file_id")
		if p == nil {
			notFound()
			return
		}
		var kids []*node
		for _, n := range f.nodes {
			if n.parent == p.id && n.parts == nil && n.id != "root" {
				kids = append(kids, n)
			}
		}
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		start, _ := strconv.Atoi(str("marker"))
		end := min(start+2, len(kids)) // 每页两项，验证翻页
		items := []map[string]any{}
		for _, n := range kids[start:end] {
			items = append(items, f.fileJSON(n))
		}
		next := ""
		if end < len(kids) {
			next = strconv.Itoa(end)
		}
		writeJSON(w, 200, map[string]any{"items": items, "next_marker": next})
	case "/adrive/v1.0/openFile/get":
		n := get("file_id")
		if n == nil {
			notFound()
			return
		}
		writeJSON(w, 200, f.fileJSON(n))
	case "/adrive/v1.0/openFile/getDownloadUrl":
		n := get("file_id")
		if n == nil {
			notFound()
			return
		}
		writeJSON(w, 200, map[string]string{"url": f.srv.URL + "/dl/" + n.id, "expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case "/adrive/v1.0/openFile/create":
		p := get("parent_file_id")
		if p == nil {
			notFound()
			return
		}
		if ex := f.child(p.id, str("name")); ex != nil && str("check_name_mode") == "refuse" {
			writeJSON(w, 200, map[string]any{"file_id": ex.id, "exist": true})
			return
		}
		if str("type") == "folder" {
			writeJSON(w, 200, f.fileJSON(f.add(p.id, str("name"), true, nil)))
			return
		}
		if h := str("content_hash"); h != "" {
			for _, n := range f.nodes {
				sum := sha1.Sum(n.data)
				if !n.folder && n.parts == nil && strings.EqualFold(hex.EncodeToString(sum[:]), h) && str("proof_code") != "" {
					nn := f.add(p.id, str("name"), false, n.data)
					writeJSON(w, 200, map[string]any{"file_id": nn.id, "upload_id": "u-" + nn.id, "rapid_upload": true})
					return
				}
			}
		}
		n := f.add(p.id, str("name"), false, nil)
		n.parts = map[int][]byte{}
		list, _ := body["part_info_list"].([]any)
		infos := []map[string]any{}
		for i := range list {
			infos = append(infos, map[string]any{"part_number": i + 1, "upload_url": fmt.Sprintf("%s/up/%s/%d", f.srv.URL, n.id, i+1)})
		}
		writeJSON(w, 200, map[string]any{"file_id": n.id, "upload_id": "u-" + n.id, "part_info_list": infos})
	case "/adrive/v1.0/openFile/complete":
		n := get("file_id")
		if n == nil {
			notFound()
			return
		}
		if n.parts != nil {
			var all []byte
			for i := 1; i <= len(n.parts); i++ {
				all = append(all, n.parts[i]...)
			}
			n.data, n.parts = all, nil
		}
		writeJSON(w, 200, f.fileJSON(n))
	case "/adrive/v1.0/openFile/update":
		n := get("file_id")
		if n == nil {
			notFound()
			return
		}
		n.name = str("name")
		writeJSON(w, 200, f.fileJSON(n))
	case "/adrive/v1.0/openFile/move":
		n, p := get("file_id"), get("to_parent_file_id")
		if n == nil || p == nil {
			notFound()
			return
		}
		n.parent = p.id
		writeJSON(w, 200, map[string]any{"file_id": n.id})
	case "/adrive/v1.0/openFile/copy":
		n, p := get("file_id"), get("to_parent_file_id")
		if n == nil || p == nil {
			notFound()
			return
		}
		c := f.add(p.id, n.name, n.folder, n.data)
		writeJSON(w, 200, map[string]any{"file_id": c.id})
	case "/adrive/v1.0/openFile/getVideoPreviewPlayInfo":
		n := get("file_id")
		if n == nil {
			notFound()
			return
		}
		if str("category") != "live_transcoding" || str("drive_id") != "d1" {
			writeJSON(w, 400, map[string]string{"code": "InvalidParameter", "message": "category"})
			return
		}
		// 一项已完成、一项没给高度、一项还在转码、一项没有地址。
		u := f.srv.URL + "/m3u8/" + n.id
		writeJSON(w, 200, map[string]any{"video_preview_play_info": map[string]any{"live_transcoding_task_list": []map[string]any{
			{"template_id": "FHD", "template_height": 1080, "status": "finished", "url": u + "/fhd"},
			{"template_id": "HD", "status": "finished", "url": u + "/hd"},
			{"template_id": "QHD", "template_height": 1440, "status": "running", "url": ""},
			{"template_id": "SD", "template_height": 540, "status": "finished", "url": ""},
		}}})
	case "/adrive/v1.0/openFile/recyclebin/trash", "/adrive/v1.0/openFile/delete":
		n := get("file_id")
		if n == nil {
			notFound()
			return
		}
		delete(f.nodes, n.id)
		w.WriteHeader(http.StatusAccepted)
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T, rapid bool) (*fake, *Aliyun, *cnbasetest.Env) {
	f := newFake(t)
	env := cnbasetest.New(Config{ClientID: "cid", ClientSecret: "secret", RefreshToken: "rt1", RapidUpload: rapid}, f.srv.Client(), 2)
	a := &Aliyun{api: f.srv.URL, partSz: 4, limList: cnbase.NewLimiter(0), limLink: cnbase.NewLimiter(0), limOther: cnbase.NewLimiter(0)}
	if err := a.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, a, env
}

func TestTokenRefreshAndSave(t *testing.T) {
	f, a, env := setup(t, false)
	if env.Saved("refresh_token") != "rt2" || env.Saved("access_token") != "at2" {
		t.Fatalf("初始化后没有写回令牌：%q %q", env.Saved("refresh_token"), env.Saved("access_token"))
	}
	if a.driveID != "d1" {
		t.Fatalf("空间 ID 不对：%s", a.driveID)
	}
	// 服务端让访问令牌失效：下一次请求应当刷新并写回新的刷新令牌（写回失败两次后成功）。
	f.mu.Lock()
	f.access = "revoked"
	f.mu.Unlock()
	env.FailSaves(2)
	used, total, err := a.Space(context.Background())
	if err != nil || used != 10 || total != 1000 {
		t.Fatalf("容量：%d %d %v", used, total, err)
	}
	if env.Saved("refresh_token") != "rt3" {
		t.Fatalf("刷新后没有写回：%q", env.Saved("refresh_token"))
	}
}

func TestListOpenAndErrors(t *testing.T) {
	f, a, _ := setup(t, false)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("root", "docs", true, nil)
	for i := 0; i < 5; i++ {
		f.add(dir.id, fmt.Sprintf("n%d.txt", i), false, []byte("hello"))
	}
	f.mu.Unlock()
	es, err := a.List(ctx, driver.Ref{Path: "/docs"})
	if err != nil || len(es) != 5 {
		t.Fatalf("列目录（应翻三页）：%d %v", len(es), err)
	}
	if es[0].Hashes["sha1"] == "" || es[0].Size != 5 {
		t.Fatalf("条目信息不全：%+v", es[0])
	}
	l, err := a.Open(ctx, driver.Ref{Path: "/docs/n3.txt"}, driver.OpenOptions{Redirect: true})
	if err != nil || !strings.HasPrefix(l.URL, f.srv.URL+"/dl/") || time.Until(l.Expires) < 30*time.Minute {
		t.Fatalf("取链接：%+v %v", l, err)
	}
	if _, err := a.Stat(ctx, driver.Ref{Path: "/docs/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
	if _, err := a.List(ctx, driver.Ref{Path: "/missing/sub"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的目录应当是 ErrNotFound：%v", err)
	}
	if _, err := a.Mkdir(ctx, driver.Ref{Path: "/"}, "docs"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名目录应当是 ErrExists：%v", err)
	}
	if _, err := a.Mkdir(ctx, driver.Ref{Path: "/"}, "a/b"); err == nil {
		t.Fatal("非法名字应当报错")
	}
	if err := a.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删除根目录")
	}
	// 外部删除后，缓存的 ID 失效：取链接得到 ErrNotFound。
	f.mu.Lock()
	for id, n := range f.nodes {
		if n.name == "n4.txt" {
			delete(f.nodes, id)
		}
	}
	f.mu.Unlock()
	if _, err := a.Open(ctx, driver.Ref{Path: "/docs/n4.txt"}, driver.OpenOptions{}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("外部删除后应当是 ErrNotFound：%v", err)
	}
}

func TestWriteOps(t *testing.T) {
	f, a, _ := setup(t, false)
	ctx := context.Background()
	if _, err := a.Mkdir(ctx, driver.Ref{Path: "/"}, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Mkdir(ctx, driver.Ref{Path: "/"}, "b"); err != nil {
		t.Fatal(err)
	}
	// 小文件（一片）和多片文件（分片大小 4 字节）。
	small, err := a.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 3, Reader: strings.NewReader("abc")})
	if err != nil || small.Size != 3 {
		t.Fatalf("小文件上传：%+v %v", small, err)
	}
	big := []byte("0123456789abcdefghij!")
	e, err := a.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "big.bin", Size: int64(len(big)), Reader: bytes.NewReader(big)})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := append([]byte(nil), f.nodes[e.ID].data...)
	f.mu.Unlock()
	if !bytes.Equal(got, big) {
		t.Fatalf("分片拼起来不对：%q", got)
	}
	// 大小未知时先落盘。
	if _, err := a.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "u.bin", Size: -1, Reader: bytes.NewReader(big)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应当 ErrExists：%v", err)
	}
	ow, err := a.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x"), Overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	es, _ := a.List(ctx, driver.Ref{Path: "/a"})
	if len(es) != 3 {
		t.Fatalf("覆盖后应当只剩一个 s.txt：%+v", es)
	}
	f.mu.Lock()
	_, oldGone := f.nodes[small.ID]
	f.mu.Unlock()
	if oldGone || ow.ID == small.ID {
		t.Fatal("覆盖上传后旧文件应当删除")
	}
	if _, err := a.Rename(ctx, driver.Ref{Path: "/a/big.bin"}, "big2.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Rename(ctx, driver.Ref{Path: "/a/big2.bin"}, "u.bin"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改名重名应当 ErrExists：%v", err)
	}
	if _, err := a.Move(ctx, driver.Ref{Path: "/a/big2.bin"}, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Copy(ctx, driver.Ref{Path: "/b/big2.bin"}, driver.Ref{Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Stat(ctx, driver.Ref{Path: "/a/big2.bin"}); err != nil {
		t.Fatalf("复制后应当能找到：%v", err)
	}
	if err := a.Remove(ctx, driver.Ref{Path: "/b/big2.bin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Stat(ctx, driver.Ref{Path: "/b/big2.bin"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
}

func TestRapidUpload(t *testing.T) {
	f, a, _ := setup(t, true)
	ctx := context.Background()
	data := make([]byte, 64)
	_, _ = rand.Read(data)
	if _, err := a.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "one", Size: 64, Reader: bytes.NewReader(data)}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	before := f.calls["/up/"]
	f.mu.Unlock()
	if _, err := a.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "two", Size: 64, Reader: bytes.NewReader(data)}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls["/up/"] != before {
		t.Fatal("秒传命中时不应再传数据")
	}
	n := 0
	for _, x := range f.nodes {
		if bytes.Equal(x.data, data) {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("秒传后应当有两份：%d", n)
	}
}

func TestCancelUpload(t *testing.T) {
	_, a, _ := setup(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "c", Size: 10, Reader: bytes.NewReader(make([]byte, 10))})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应当返回 context.Canceled：%v", err)
	}
}

func TestVideoStreams(t *testing.T) {
	f, a, _ := setup(t, false)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("root", "v", true, nil)
	mv := f.add(dir.id, "a.mp4", false, []byte("video"))
	f.mu.Unlock()
	var _ driver.VideoStreamer = a
	ss, err := a.VideoStreams(ctx, driver.Ref{Path: "/v/a.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	// 只留转码完成且有地址的；没给高度的按模板名推断。
	want := []driver.VideoStream{{Key: "FHD", Label: "1080P", Height: 1080, HLS: true}, {Key: "HD", Label: "720P", Height: 720, HLS: true}}
	if fmt.Sprint(ss) != fmt.Sprint(want) {
		t.Fatalf("清晰度：%+v", ss)
	}
	src, err := a.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "HD")
	if err != nil || src.URL != f.srv.URL+"/m3u8/"+mv.id+"/hd" || !src.HLS || src.Playlist != nil || time.Until(src.Expires) < time.Hour {
		t.Fatalf("播放来源：%+v %v", src, err)
	}
	for _, k := range []string{"QHD", "SD", "nope"} {
		if _, err := a.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, k); !errors.Is(err, driver.ErrNotFound) {
			t.Fatalf("清晰度 %s 应当是 ErrNotFound：%v", k, err)
		}
	}
	if _, err := a.VideoStreams(ctx, driver.Ref{Path: "/v"}); err == nil {
		t.Fatal("目录不能播放")
	}
	if _, err := a.VideoSource(ctx, driver.Ref{Path: "/v"}, "FHD"); err == nil {
		t.Fatal("目录不能播放")
	}
	if _, err := a.VideoStreams(ctx, driver.Ref{Path: "/v/missing.mp4"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
}
