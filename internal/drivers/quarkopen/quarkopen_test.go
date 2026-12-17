package quarkopen

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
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

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase/cnbasetest"
)

type node struct {
	id, parent, name string
	folder           bool
	data             []byte
}

type task struct {
	parent, name string
	size         int64
	parts        map[int][]byte
}

// fake 是一个极简的夸克开放平台。
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	key     string
	refresh string
	access  string
	gen     int
	nodes   map[string]*node
	tasks   map[string]*task
	next    int
	calls   map[string]int
	device  string // 不为空时模拟用 App 授权的令牌：要带设备 ID，用另一个接口轮换
	agreed  bool   // 用户已经在 App 里点了同意
}

const partSize = 4

func newFake(t *testing.T) *fake {
	f := &fake{t: t, key: "skey", refresh: "rt1", nodes: map[string]*node{"0": {id: "0", folder: true}}, tasks: map[string]*task{}, calls: map[string]int{}}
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
		if n.parent == parent && n.name == name && n.id != "0" {
			return n
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, data any) {
	writeJSON(w, 200, map[string]any{"status": 200, "errno": 0, "data": data})
}

func fail(w http.ResponseWriter, code, errno int, msg string) {
	writeJSON(w, code, map[string]any{"status": -1, "errno": errno, "error_info": msg})
}

func (f *fake) fileJSON(n *node) map[string]any {
	ft := "1"
	if n.folder {
		ft = "0"
	}
	return map[string]any{"fid": n.id, "filename": n.name, "size": len(n.data), "file_type": ft, "updated_at": 1700000000000}
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[r.URL.Path]++
	if strings.HasPrefix(r.URL.Path, "/dl/") {
		if r.Header.Get("Cookie") != "x_pan_client_id=app; x_pan_access_token="+f.access {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write(f.nodes[strings.TrimPrefix(r.URL.Path, "/dl/")].data)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/up/") {
		f.calls["/up/"]++
		parts := strings.Split(r.URL.Path, "/")
		tk := f.tasks[parts[2]]
		no, _ := strconv.Atoi(parts[3])
		if tk == nil || r.Header.Get("Authorization") != "sig-"+parts[3] || r.Header.Get("X-Oss-Date") == "" {
			w.WriteHeader(403)
			return
		}
		b, _ := io.ReadAll(r.Body)
		tk.parts[no] = b
		w.Header().Set("ETag", fmt.Sprintf(`"etag-%d"`, no))
		w.WriteHeader(200)
		return
	}
	// 签名校验。
	sum := sha256.Sum256([]byte(r.Method + "&" + r.URL.Path + "&" + r.Header.Get("x-pan-tm") + "&" + f.key))
	if r.Header.Get("x-pan-token") != hex.EncodeToString(sum[:]) || r.Header.Get("x-pan-client-id") != "app" || r.URL.Query().Get("req_id") == "" {
		fail(w, 400, 10002, "bad sign")
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	str := func(k string) string { s, _ := body[k].(string); return s }
	switch r.URL.Path {
	case authPagePath:
		if str("client_id") != "app" || str("agent_id") == "" || str("client_device_id") == "" {
			fail(w, 400, 10001, "bad params")
			return
		}
		ok(w, map[string]any{"authorize_page_url": f.srv.URL + "/authorize?from=quark", "page_code": "pc1", "device_id": "dev1"})
		return
	case authPollPath:
		if r.URL.Query().Get("page_code") != "pc1" {
			fail(w, 400, 10001, "bad page")
			return
		}
		if !f.agreed {
			ok(w, map[string]any{"status": "pending"})
			return
		}
		ok(w, map[string]any{"status": "success", "agent_auth_code": "aac1"})
		return
	case authCodePath:
		if r.URL.Query().Get("agent_auth_code") != "aac1" {
			fail(w, 400, 10001, "bad code")
			return
		}
		f.device, f.refresh, f.access = "dev1", "art1", "aat1"
		ok(w, map[string]any{"status": "success", "access_token": f.access, "refresh_token": f.refresh, "device_id": f.device, "user_id": "u42"})
		return
	case rotatePath:
		if f.device == "" || str("device_id") != f.device || str("refresh_token") != f.refresh {
			fail(w, 400, 14002, "invalid refresh_token")
			return
		}
		f.gen++
		f.refresh, f.access = fmt.Sprintf("art%d", f.gen+1), fmt.Sprintf("aat%d", f.gen+1)
		ok(w, map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 7200})
		return
	}
	if f.device != "" && r.URL.Path != "/oauth/token" && r.URL.Query().Get("device_id") != f.device {
		fail(w, 401, 11001, "access_token expired")
		return
	}
	if r.URL.Path == "/oauth/token" {
		if str("client_id") != "app" || str("refresh_token") != f.refresh || str("grant_type") != "refresh_token" {
			fail(w, 400, 14002, "invalid refresh_token")
			return
		}
		f.gen++
		f.refresh, f.access = fmt.Sprintf("rt%d", f.gen+1), fmt.Sprintf("at%d", f.gen+1)
		ok(w, map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 7200})
		return
	}
	if f.access == "" || r.URL.Query().Get("access_token") != f.access {
		fail(w, 401, 11001, "access_token expired")
		return
	}
	notFound := func() { fail(w, 404, 23001, "file not exist") }
	get := func(k string) *node { return f.nodes[str(k)] }
	switch r.URL.Path {
	case "/open/v1/user/info":
		ok(w, map[string]any{"user_id": "u42"})
	case "/open/v1/file/list":
		p := get("parent_fid")
		if p == nil {
			notFound()
			return
		}
		var kids []*node
		for _, n := range f.nodes {
			if n.parent == p.id && n.id != "0" {
				kids = append(kids, n)
			}
		}
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		start := 0
		if c, okc := body["query_cursor"].(map[string]any); okc {
			start, _ = strconv.Atoi(c["token"].(string))
		}
		end := min(start+2, len(kids)) // 每页两项，验证翻页
		items := []map[string]any{}
		for _, n := range kids[start:end] {
			items = append(items, f.fileJSON(n))
		}
		ok(w, map[string]any{"file_list": items, "last_page": end >= len(kids), "next_query_cursor": map[string]string{"version": "v1", "token": strconv.Itoa(end)}})
	case "/open/v1/file/get_download_url":
		n := get("fid")
		if n == nil {
			notFound()
			return
		}
		ok(w, map[string]any{"fid": n.id, "download_url": f.srv.URL + "/dl/" + n.id})
	case "/open/v1/dir":
		p := get("pdir_fid")
		if p == nil {
			notFound()
			return
		}
		if f.child(p.id, str("dir_path")) != nil {
			fail(w, 400, 23008, "file already exists")
			return
		}
		ok(w, map[string]any{"fid": f.add(p.id, str("dir_path"), true, nil).id})
	case "/open/v1/file/rename":
		n := get("fid")
		if n == nil {
			notFound()
			return
		}
		n.name = str("file_name")
		ok(w, map[string]any{})
	case "/open/v1/file/move":
		p := get("to_pdir_fid")
		if p == nil {
			notFound()
			return
		}
		for _, id := range body["fid_list"].([]any) {
			if n := f.nodes[id.(string)]; n != nil {
				n.parent = p.id
			}
		}
		ok(w, map[string]any{})
	case "/open/v1/file/delete":
		for _, id := range body["fid_list"].([]any) {
			delete(f.nodes, id.(string))
		}
		ok(w, map[string]any{})
	case "/open/v1/file/upload_pre":
		p := get("pdir_fid")
		if p == nil {
			notFound()
			return
		}
		// proof 校验：seed1 = md5(user_id + x-pan-token)。
		s1 := md5.Sum([]byte("u42" + r.Header.Get("x-pan-token")))
		if str("proof_seed1") != hex.EncodeToString(s1[:]) || str("proof_version") != "v1" {
			fail(w, 400, 30001, "bad proof")
			return
		}
		size := int64(body["size"].(float64))
		for _, n := range f.nodes {
			sum := md5.Sum(n.data)
			if !n.folder && hex.EncodeToString(sum[:]) == str("md5") && int64(len(n.data)) == size {
				if !checkProof(n.data, str("proof_seed1"), str("proof_code1")) {
					fail(w, 400, 30001, "bad proof code")
					return
				}
				nn := f.add(p.id, str("file_name"), false, n.data)
				ok(w, map[string]any{"finish": true, "fid": nn.id})
				return
			}
		}
		f.next++
		id := "t" + strconv.Itoa(f.next)
		f.tasks[id] = &task{parent: p.id, name: str("file_name"), size: size, parts: map[int][]byte{}}
		ok(w, map[string]any{"finish": false, "task_id": id, "part_size": partSize})
	case "/open/v1/file/get_upload_urls":
		id := str("task_id")
		if f.tasks[id] == nil {
			notFound()
			return
		}
		urls := []map[string]any{}
		for i := range body["part_info_list"].([]any) {
			urls = append(urls, map[string]any{"part_number": i + 1, "upload_url": fmt.Sprintf("%s/up/%s/%d", f.srv.URL, id, i+1),
				"signature_info": map[string]string{"auth_type": "x", "signature": fmt.Sprintf("sig-%d", i+1)}})
		}
		ok(w, map[string]any{"upload_urls": urls, "common_headers": map[string]string{"X-Oss-Date": "20240101T000000Z", "X-Oss-Content-Sha256": "UNSIGNED-PAYLOAD"}, "upload_id": "u"})
	case "/open/v1/file/upload_finish":
		id := str("task_id")
		tk := f.tasks[id]
		if tk == nil {
			notFound()
			return
		}
		var all []byte
		for i, p := range body["part_info_list"].([]any) {
			pm := p.(map[string]any)
			if pm["etag"] != fmt.Sprintf(`"etag-%d"`, i+1) {
				fail(w, 400, 30002, "bad etag")
				return
			}
			all = append(all, tk.parts[i+1]...)
		}
		if int64(len(all)) != tk.size {
			fail(w, 400, 30003, "size mismatch")
			return
		}
		delete(f.tasks, id)
		n := f.add(tk.parent, tk.name, false, all)
		ok(w, map[string]any{"finish": true, "fid": n.id, "task_id": id})
	default:
		http.NotFound(w, r)
	}
}

func checkProof(data []byte, seed, code string) bool {
	if len(data) == 0 {
		return code == ""
	}
	sum := md5.Sum([]byte(seed))
	n, _ := strconv.ParseUint(hex.EncodeToString(sum[:])[:16], 16, 64)
	start := int64(n % uint64(len(data)))
	end := min(start+8, int64(len(data)))
	return base64.StdEncoding.EncodeToString(data[start:end]) == code
}

func setup(t *testing.T) (*fake, *Quark, *cnbasetest.Env) {
	f := newFake(t)
	env := cnbasetest.New(Config{AppID: "app", SignKey: "skey", RefreshToken: "rt1"}, f.srv.Client(), 2)
	d := &Quark{api: f.srv.URL, lim: cnbase.NewLimiter(0)}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, d, env
}

func TestTokenRefreshAndSave(t *testing.T) {
	f, d, env := setup(t)
	if env.Saved("refresh_token") != "rt2" || env.Saved("access_token") != "at2" || d.userID != "u42" {
		t.Fatalf("初始化后没有写回令牌：%q %q %q", env.Saved("refresh_token"), env.Saved("access_token"), d.userID)
	}
	f.mu.Lock()
	f.access = "revoked"
	f.mu.Unlock()
	env.FailSaves(2)
	if _, err := d.List(context.Background(), driver.Ref{Path: "/"}); err != nil {
		t.Fatal(err)
	}
	if env.Saved("refresh_token") != "rt3" || env.Saved("access_token") != "at3" {
		t.Fatalf("刷新后没有写回：%q", env.Saved("refresh_token"))
	}
	// 刷新令牌也失效时报错，不无限重试。
	f.mu.Lock()
	f.access, f.refresh = "revoked", "other"
	f.mu.Unlock()
	if _, err := d.List(context.Background(), driver.Ref{Path: "/"}); err == nil {
		t.Fatal("刷新令牌失效时应当报错")
	}
}

func TestListOpenAndErrors(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("0", "docs", true, nil)
	for i := 0; i < 5; i++ {
		f.add(dir.id, fmt.Sprintf("n%d.txt", i), false, []byte("hello"))
	}
	f.mu.Unlock()
	es, err := d.List(ctx, driver.Ref{Path: "/docs"})
	if err != nil || len(es) != 5 || es[0].Size != 5 || es[0].IsDir || es[0].ModTime.IsZero() {
		t.Fatalf("列目录（应翻三页）：%+v %v", es, err)
	}
	l, err := d.Open(ctx, driver.Ref{Path: "/docs/n3.txt"}, driver.OpenOptions{})
	if err != nil || !strings.HasPrefix(l.URL, f.srv.URL+"/dl/") {
		t.Fatalf("取链接：%+v %v", l, err)
	}
	req, _ := http.NewRequest(http.MethodGet, l.URL, nil)
	req.Header = l.Header
	resp, err := f.srv.Client().Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("带上 Link.Header 应当能下载：%v %v", resp, err)
	}
	resp.Body.Close()
	if _, err := d.Stat(ctx, driver.Ref{Path: "/docs/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "docs"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名目录应当是 ErrExists：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "a/b"); err == nil {
		t.Fatal("非法名字应当报错")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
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
	if _, err := d.Open(ctx, driver.Ref{Path: "/docs/n4.txt"}, driver.OpenOptions{}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("外部删除后应当是 ErrNotFound：%v", err)
	}
	// 服务端报“已存在”时映射成 ErrExists。
	if err := d.call(ctx, http.MethodPost, "/open/v1/dir", map[string]any{"dir_path": "docs", "pdir_fid": "0"}, nil); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("服务端的重名错误应当是 ErrExists：%v", err)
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
	small, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 3, Reader: strings.NewReader("abc")})
	if err != nil || small.Size != 3 {
		t.Fatalf("小文件上传：%+v %v", small, err)
	}
	big := []byte("0123456789abcdefghij!")
	e, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "big.bin", Size: int64(len(big)), Reader: bytes.NewReader(big)})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := append([]byte(nil), f.nodes[e.ID].data...)
	ups := f.calls["/up/"]
	f.mu.Unlock()
	if !bytes.Equal(got, big) || ups != 1+6 {
		t.Fatalf("分片拼起来不对：%q（分片请求 %d）", got, ups)
	}
	// 同样内容再传一次：秒传，不再上传分片。
	if _, err := d.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "copy.bin", Size: -1, Reader: bytes.NewReader(big)}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.calls["/up/"] != ups {
		t.Fatal("秒传命中时不应再传数据")
	}
	f.mu.Unlock()
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应当 ErrExists：%v", err)
	}
	ow, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x"), Overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	es, _ := d.List(ctx, driver.Ref{Path: "/a"})
	if len(es) != 2 {
		t.Fatalf("覆盖后应当只剩一个 s.txt：%+v", es)
	}
	f.mu.Lock()
	_, oldLeft := f.nodes[small.ID]
	nn := f.nodes[ow.ID]
	f.mu.Unlock()
	if oldLeft || nn == nil || nn.name != "s.txt" || string(nn.data) != "x" {
		t.Fatalf("覆盖上传后旧文件应当删除、新文件改回原名：%+v", nn)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a/big.bin"}, "big2.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a/big2.bin"}, "s.txt"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改名重名应当 ErrExists：%v", err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/"}, "x"); err == nil {
		t.Fatal("不能改根目录的名字")
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/a/big2.bin"}, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b/big2.bin"}); err != nil {
		t.Fatalf("移动后应当能找到：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/b/big2.bin"}); err != nil {
		t.Fatal(err)
	}
	d.tree.Drop("/b")
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b/big2.bin"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
	// 空文件。
	if _, err := d.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "empty", Size: 0, Reader: bytes.NewReader(nil)}); err != nil {
		t.Fatalf("空文件：%v", err)
	}
}

func TestCancelUpload(t *testing.T) {
	_, d, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "c", Size: 10, Reader: bytes.NewReader(make([]byte, 10))})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应当返回 context.Canceled：%v", err)
	}
}

// 用夸克 App 授权：发起、等用户同意、换令牌；之后令牌绑定设备，用设备接口轮换。
func TestAppAuthorize(t *testing.T) {
	f := newFake(t)
	a := appAuth{api: f.srv.URL}
	ctx := context.Background()
	if _, _, err := a.AuthBegin(ctx, f.srv.Client(), map[string]string{"app_id": "app"}); err == nil {
		t.Fatal("没填签名密钥时应该报错")
	}
	cfg := map[string]string{"app_id": "app", "sign_key": "skey"}
	u, state, err := a.AuthBegin(ctx, f.srv.Client(), cfg)
	if err != nil || state != "pc1" || !strings.Contains(u, "device_id=dev1") || !strings.Contains(u, "client_id=app") {
		t.Fatalf("发起授权：%q %q %v", u, state, err)
	}
	if _, done, err := a.AuthPoll(ctx, f.srv.Client(), cfg, state); done || err != nil {
		t.Fatalf("用户还没同意时不应该完成：%v %v", done, err)
	}
	f.mu.Lock()
	f.agreed = true
	f.mu.Unlock()
	got, done, err := a.AuthPoll(ctx, f.srv.Client(), cfg, state)
	if err != nil || !done || got["refresh_token"] != "art1" || got["access_token"] != "aat1" || got["device_id"] != "dev1" {
		t.Fatalf("授权完成后应该拿到令牌：%v %v %v", got, done, err)
	}

	// 用拿到的令牌挂载，令牌失效后用设备接口轮换并写回。
	env := cnbasetest.New(Config{AppID: "app", SignKey: "skey", RefreshToken: got["refresh_token"], AccessToken: got["access_token"], DeviceID: got["device_id"]}, f.srv.Client(), 2)
	d := &Quark{api: f.srv.URL, lim: cnbase.NewLimiter(0)}
	if err := d.Init(ctx, env); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.access = "revoked"
	f.mu.Unlock()
	if _, err := d.List(ctx, driver.Ref{Path: "/"}); err != nil {
		t.Fatal(err)
	}
	if env.Saved("refresh_token") != "art2" || env.Saved("access_token") != "aat2" || f.calls[rotatePath] != 1 || f.calls["/oauth/token"] != 0 {
		t.Fatalf("应该用设备接口轮换并写回：%q %q %v", env.Saved("refresh_token"), env.Saved("access_token"), f.calls)
	}
}
