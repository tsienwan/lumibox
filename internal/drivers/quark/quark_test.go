package quark

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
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
}

type task struct {
	parent, name string
	size         int64
	md5          string
	parts        map[int][]byte
	committed    []byte
	done         bool
}

// fake 是一个极简的夸克网页版接口加对象存储。
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	puus    string // 当前有效的 __puus
	rotate  bool   // 下一次响应时续期 __puus
	expired bool   // 让所有请求都按未登录处理
	nodes   map[string]*node
	tasks   map[string]*task
	next    int
	calls   map[string]int
	deny    map[string]string // 路径 → 下一次请求直接回的业务错误
}

const partSize = 4

func newFake(t *testing.T) *fake {
	f := &fake{t: t, puus: "p0", nodes: map[string]*node{"0": {id: "0", folder: true}}, tasks: map[string]*task{}, calls: map[string]int{}}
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

func ok(w http.ResponseWriter, data any, meta any) {
	writeJSON(w, 200, map[string]any{"status": 200, "code": 0, "message": "ok", "data": data, "metadata": meta})
}

func fail(w http.ResponseWriter, status, code int, msg string) {
	writeJSON(w, status, map[string]any{"status": status, "code": code, "message": msg})
}

// ossMeta 按对象存储的规则从实际请求重建待签名字符串。
func ossMeta(r *http.Request, sub string) string {
	var xs []string
	for k := range r.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-oss-") {
			xs = append(xs, lk+":"+r.Header.Get(k))
		}
	}
	sort.Strings(xs)
	return r.Method + "\n" + r.Header.Get("Content-MD5") + "\n" + r.Header.Get("Content-Type") + "\n" + r.Header.Get("x-oss-date") + "\n" +
		strings.Join(xs, "\n") + "\n" + r.URL.Path + "?" + sub
}

func authKey(meta string) string {
	sum := sha1.Sum([]byte(meta))
	return "OSS ak:" + base64.StdEncoding.EncodeToString(sum[:])
}

func (f *fake) serveOSS(w http.ResponseWriter, r *http.Request) {
	tk := f.tasks[strings.TrimPrefix(r.URL.Path, "/bkt/obj/")]
	q := r.URL.Query()
	if tk == nil || q.Get("uploadId") != "up-1" {
		w.WriteHeader(404)
		return
	}
	if r.Method == http.MethodPut {
		f.calls["oss-part"]++
		sub := "partNumber=" + q.Get("partNumber") + "&uploadId=" + q.Get("uploadId")
		if r.Header.Get("Authorization") != authKey(ossMeta(r, sub)) {
			w.WriteHeader(403)
			_, _ = w.Write([]byte("<Error><Code>SignatureDoesNotMatch</Code></Error>"))
			return
		}
		no, _ := strconv.Atoi(q.Get("partNumber"))
		b, _ := io.ReadAll(r.Body)
		tk.parts[no] = b
		w.Header().Set("ETag", fmt.Sprintf(`"E%d"`, no))
		return
	}
	body, _ := io.ReadAll(r.Body)
	sum := md5.Sum(body)
	if r.Header.Get("Authorization") != authKey(ossMeta(r, "uploadId=up-1")) || r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]) {
		w.WriteHeader(403)
		return
	}
	cb, _ := base64.StdEncoding.DecodeString(r.Header.Get("x-oss-callback"))
	if !strings.Contains(string(cb), "callbackUrl") {
		w.WriteHeader(400)
		return
	}
	var c struct {
		Parts []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &c); err != nil {
		w.WriteHeader(400)
		return
	}
	var all []byte
	for i, p := range c.Parts {
		if p.PartNumber != i+1 || p.ETag != fmt.Sprintf(`"E%d"`, i+1) {
			w.WriteHeader(400)
			return
		}
		all = append(all, tk.parts[i+1]...)
	}
	tk.committed = all
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[r.URL.Path]++
	if strings.HasPrefix(r.URL.Path, "/bkt/") {
		f.serveOSS(w, r)
		return
	}
	if r.URL.Query().Get("pr") != "ucpro" || r.Header.Get("Referer") != referer {
		fail(w, 400, 1, "bad request")
		return
	}
	if f.expired || !strings.Contains(r.Header.Get("Cookie"), "__puus="+f.puus) || !strings.Contains(r.Header.Get("Cookie"), "__pus=s0") {
		fail(w, 401, 31001, "require login [guest]")
		return
	}
	if f.rotate {
		f.rotate = false
		f.puus = "p1"
		http.SetCookie(w, &http.Cookie{Name: "__puus", Value: "p1", Path: "/", Domain: "quark.cn"})
		http.SetCookie(w, &http.Cookie{Name: "gone", Value: "x", MaxAge: -1})
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	str := func(k string) string { s, _ := body[k].(string); return s }
	notFound := func() { fail(w, 404, 41006, "file not exist") }
	if msg := f.deny[r.URL.Path]; msg != "" {
		delete(f.deny, r.URL.Path)
		fail(w, 400, 40001, msg)
		return
	}
	q := r.URL.Query()
	switch r.URL.Path {
	case "/config":
		ok(w, map[string]any{}, nil)
	case "/member":
		ok(w, map[string]any{"total_capacity": 1000, "use_capacity": 10}, nil)
	case "/file/sort":
		p := f.nodes[q.Get("pdir_fid")]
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
		page, _ := strconv.Atoi(q.Get("_page"))
		size, _ := strconv.Atoi(q.Get("_size"))
		start := min((page-1)*size, len(kids))
		end := min(start+size, len(kids))
		list := []map[string]any{}
		for _, n := range kids[start:end] {
			// 网页接口返回的名字里有 HTML 转义。
			list = append(list, map[string]any{"fid": n.id, "file_name": strings.ReplaceAll(n.name, "&", "&amp;"), "size": len(n.data), "file": !n.folder, "updated_at": 1700000000000})
		}
		ok(w, map[string]any{"list": list}, map[string]any{"_total": len(kids), "_page": page, "_size": size})
	case "/file/download":
		if r.Header.Get("User-Agent") != userAgent {
			fail(w, 400, 2, "bad ua")
			return
		}
		fids, _ := body["fids"].([]any)
		if len(fids) != 1 || f.nodes[fids[0].(string)] == nil {
			notFound()
			return
		}
		ok(w, []map[string]any{{"fid": fids[0], "download_url": f.srv.URL + "/dl/" + fids[0].(string)}}, nil)
	case "/file":
		p := f.nodes[str("pdir_fid")]
		if p == nil {
			notFound()
			return
		}
		if f.child(p.id, str("file_name")) != nil {
			fail(w, 400, 23008, "file is doloading[同名冲突]")
			return
		}
		ok(w, map[string]any{"finish": true, "fid": f.add(p.id, str("file_name"), true, nil).id}, nil)
	case "/file/rename":
		n := f.nodes[str("fid")]
		if n == nil {
			notFound()
			return
		}
		n.name = str("file_name")
		ok(w, map[string]any{}, nil)
	case "/file/move", "/file/delete":
		dst := f.nodes[str("to_pdir_fid")]
		if r.URL.Path == "/file/move" && dst == nil {
			notFound()
			return
		}
		for _, id := range body["filelist"].([]any) {
			if r.URL.Path == "/file/delete" {
				delete(f.nodes, id.(string))
			} else if n := f.nodes[id.(string)]; n != nil {
				n.parent = dst.id
			}
		}
		ok(w, map[string]any{"task_id": "task-x", "finish": false}, nil)
	case "/task":
		// 第二次查询时才完成，验证轮询。
		st := 1
		if q.Get("retry_index") != "0" {
			st = 2
		}
		ok(w, map[string]any{"task_id": q.Get("task_id"), "status": st}, nil)
	case "/file/v2/play":
		n := f.nodes[str("fid")]
		if n == nil {
			notFound()
			return
		}
		if n.folder {
			fail(w, 400, 5, "not a video")
			return
		}
		// 一项完整的、一项没给高度、一项没有地址（还没转码）、一项整段 mp4。
		u := f.srv.URL + "/play/" + n.id
		info := func(url string, h int, format string) map[string]any {
			return map[string]any{"url": url, "height": h, "width": h * 16 / 9, "format": format}
		}
		ok(w, map[string]any{"video_list": []map[string]any{
			{"resolution": "super", "video_info": info(u+"/super.m3u8", 1080, "m3u8")},
			{"resolution": "high", "video_info": info(u+"/high.m3u8", 0, "m3u8")},
			{"resolution": "4k", "video_info": info("", 2160, "m3u8")},
			{"resolution": "normal", "video_info": info(u+"/normal.mp4", 480, "mp4")},
		}}, nil)
	case "/file/upload/pre":
		p := f.nodes[str("pdir_fid")]
		if p == nil {
			notFound()
			return
		}
		f.next++
		id := "t" + strconv.Itoa(f.next)
		f.tasks[id] = &task{parent: p.id, name: str("file_name"), size: int64(body["size"].(float64)), parts: map[int][]byte{}}
		ok(w, map[string]any{"task_id": id, "finish": false, "upload_id": "up-1", "obj_key": "obj/" + id, "bucket": "bkt",
			"upload_url": "http://" + strings.TrimPrefix(f.srv.URL, "http://"), "auth_info": "ai-" + id,
			"callback": map[string]string{"callbackUrl": "https://cb.example.com", "callbackBody": "x"}}, map[string]any{"part_size": partSize})
	case "/file/update/hash":
		tk := f.tasks[str("task_id")]
		if tk == nil {
			notFound()
			return
		}
		tk.md5 = str("md5")
		for _, n := range f.nodes {
			sum := md5.Sum(n.data)
			if !n.folder && hex.EncodeToString(sum[:]) == tk.md5 {
				nn := f.add(tk.parent, tk.name, false, n.data)
				ok(w, map[string]any{"finish": true, "fid": nn.id}, nil)
				return
			}
		}
		ok(w, map[string]any{"finish": false}, nil)
	case "/file/upload/auth":
		tk := f.tasks[str("task_id")]
		if tk == nil || str("auth_info") != "ai-"+str("task_id") {
			notFound()
			return
		}
		ok(w, map[string]any{"auth_key": authKey(str("auth_meta"))}, nil)
	case "/file/upload/finish":
		id := str("task_id")
		tk := f.tasks[id]
		if tk == nil || tk.committed == nil || str("obj_key") != "obj/"+id {
			fail(w, 400, 3, "not committed")
			return
		}
		sum := md5.Sum(tk.committed)
		if int64(len(tk.committed)) != tk.size || hex.EncodeToString(sum[:]) != tk.md5 {
			fail(w, 400, 4, "hash mismatch")
			return
		}
		delete(f.tasks, id)
		ok(w, map[string]any{"fid": f.add(tk.parent, tk.name, false, tk.committed).id}, nil)
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T) (*fake, *Quark, *cnbasetest.Env) {
	f := newFake(t)
	env := cnbasetest.New(Config{Cookie: "a=1; __puus=p0; __pus=s0"}, f.srv.Client(), 2)
	d := &Quark{api: f.srv.URL, lim: cnbase.NewLimiter(0), poll: time.Millisecond, page: 2}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, d, env
}

func TestMergeCookie(t *testing.T) {
	got, changed := mergeCookie("a=1; __puus=old; b=2", []*http.Cookie{{Name: "__puus", Value: "new"}, {Name: "c", Value: "3"}, {Name: "b", Value: "", MaxAge: -1}})
	if !changed || got != "a=1; __puus=new; b=2; c=3" {
		t.Fatalf("合并 Cookie：%q %v", got, changed)
	}
	if _, changed := mergeCookie("a=1", []*http.Cookie{{Name: "a", Value: "1"}}); changed {
		t.Fatal("值没变时不应当写回")
	}
}

func TestCookieRenewAndExpire(t *testing.T) {
	f, d, env := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.rotate = true
	f.mu.Unlock()
	env.FailSaves(1)
	used, total, err := d.Space(ctx)
	if err != nil || used != 10 || total != 1000 {
		t.Fatalf("容量：%d %d %v", used, total, err)
	}
	if env.Saved("cookie") != "a=1; __puus=p1; __pus=s0" {
		t.Fatalf("续期的 Cookie 应当合并后写回：%q", env.Saved("cookie"))
	}
	// 之后的请求要带新的 __puus（服务端只认新的）。
	if _, err := d.List(ctx, driver.Ref{Path: "/"}); err != nil {
		t.Fatal(err)
	}
	// 登录失效：给出明确的错误，不反复重试。
	f.mu.Lock()
	f.expired = true
	before := f.calls["/member"]
	f.mu.Unlock()
	if _, _, err := d.Space(ctx); !errors.Is(err, errExpired) {
		t.Fatalf("Cookie 失效时应当报 errExpired：%v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls["/member"] != before+1 {
		t.Fatal("Cookie 失效时不应重试")
	}
}

func TestListOpenAndErrors(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("0", "docs", true, nil)
	for i := 0; i < 5; i++ {
		f.add(dir.id, fmt.Sprintf("n%d&.txt", i), false, []byte("hello"))
	}
	f.mu.Unlock()
	es, err := d.List(ctx, driver.Ref{Path: "/docs"})
	if err != nil || len(es) != 5 || es[0].Name != "n0&.txt" || es[0].Size != 5 || es[0].IsDir {
		t.Fatalf("列目录（应翻三页、名字反转义）：%+v %v", es, err)
	}
	if f.calls["/file/sort"] < 3 {
		t.Fatalf("应当翻页：%d", f.calls["/file/sort"])
	}
	l, err := d.Open(ctx, driver.Ref{Path: "/docs/n3&.txt"}, driver.OpenOptions{})
	if err != nil || !strings.HasPrefix(l.URL, f.srv.URL+"/dl/") {
		t.Fatalf("取链接：%+v %v", l, err)
	}
	if l.Header.Get("User-Agent") != userAgent || !strings.Contains(l.Header.Get("Cookie"), "__puus=p0") || l.Header.Get("Referer") == "" {
		t.Fatalf("下载要带 Cookie、Referer 和 UA：%v", l.Header)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/docs/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "docs"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名目录应当是 ErrExists：%v", err)
	}
	if err := d.call(ctx, http.MethodPost, "/file", nil, map[string]any{"file_name": "docs", "pdir_fid": "0"}, nil); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("服务端的同名冲突应当是 ErrExists：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, ".."); err == nil {
		t.Fatal("非法名字应当报错")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删除根目录")
	}
	f.mu.Lock()
	for id, n := range f.nodes {
		if n.name == "n4&.txt" {
			delete(f.nodes, id)
		}
	}
	f.mu.Unlock()
	if _, err := d.Open(ctx, driver.Ref{Path: "/docs/n4&.txt"}, driver.OpenOptions{}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("外部删除后应当是 ErrNotFound：%v", err)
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
	parts := f.calls["oss-part"]
	f.mu.Unlock()
	if !bytes.Equal(got, big) || parts != 1+6 {
		t.Fatalf("分片拼起来不对：%q（分片请求 %d）", got, parts)
	}
	// 同样内容：提交哈希后秒传。
	if _, err := d.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "copy.bin", Size: -1, Reader: bytes.NewReader(big)}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.calls["oss-part"] != parts {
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
	if _, err := d.Move(ctx, driver.Ref{Path: "/a/big2.bin"}, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/b/big2.bin"}, driver.Ref{Path: "/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("移动到不存在的目录应当 ErrNotFound：%v", err)
	}
	d.tree.Drop("/")
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b/big2.bin"}); err != nil {
		t.Fatalf("移动后应当能找到：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/b/big2.bin"}); err != nil {
		t.Fatal(err)
	}
	d.tree.Drop("/")
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b/big2.bin"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
	if f.calls["/task"] == 0 {
		t.Fatal("移动、删除应当等异步任务完成")
	}
}

// 覆盖到一半出错：新旧两份至少留下一份；旧的可能已经没了的，错误里写着新的叫什么。
func TestOverwriteFails(t *testing.T) {
	for _, c := range []struct {
		name, deny string
		want       string // 目录里留下的内容，按名字排；临时名字写成 tmp
		left       bool   // 错误里要写明临时名字
	}{
		{"网盘不让删旧文件", "/file/delete", "s.txt=old", false},
		{"交了删除，没查到结果", "/task", "s.txt=new", false},
		{"删了旧文件，改名失败", "/file/rename", "tmp=new", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, d, _ := setup(t)
			f.add("0", "s.txt", false, []byte("old"))
			f.deny = map[string]string{c.deny: "系统繁忙"}
			_, err := d.Put(context.Background(), driver.Ref{Path: "/"}, driver.Upload{Name: "s.txt", Size: 3, Reader: strings.NewReader("new"), Overwrite: true})
			f.mu.Lock()
			defer f.mu.Unlock()
			var got []string
			tmp := ""
			for _, n := range f.nodes {
				if n.id == "0" {
					continue
				}
				name := n.name
				if name != "s.txt" {
					name, tmp = "tmp", n.name
				}
				got = append(got, name+"="+string(n.data))
			}
			sort.Strings(got)
			if s := strings.Join(got, " "); s != c.want {
				t.Fatalf("目录里应该是 %q，得到 %q（%v）", c.want, s, err)
			}
			if done := c.want == "s.txt=new"; done != (err == nil) {
				t.Fatalf("得到的错误不对：%v", err)
			}
			if c.left != (tmp != "" && err != nil && strings.Contains(err.Error(), tmp)) {
				t.Fatalf("错误里该不该写临时名字 %q：%v", tmp, err)
			}
		})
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

func TestVideoStreams(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("0", "v", true, nil)
	mv := f.add(dir.id, "a.mp4", false, []byte("video"))
	f.mu.Unlock()
	var _ driver.VideoStreamer = d
	ss, err := d.VideoStreams(ctx, driver.Ref{Path: "/v/a.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	// 没有地址的跳过；没给高度的按清晰度名推断；整段 mp4 不是播放列表。
	want := []driver.VideoStream{{Key: "super", Label: "1080P", Height: 1080, HLS: true}, {Key: "high", Label: "720P", Height: 720, HLS: true}, {Key: "normal", Label: "480P", Height: 480, HLS: false}}
	if fmt.Sprint(ss) != fmt.Sprint(want) {
		t.Fatalf("清晰度：%+v", ss)
	}
	src, err := d.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "super")
	if err != nil || src.URL != f.srv.URL+"/play/"+mv.id+"/super.m3u8" || !src.HLS || src.Playlist != nil {
		t.Fatalf("播放来源：%+v %v", src, err)
	}
	if src.Header.Get("User-Agent") != userAgent || src.Header.Get("Referer") != referer || !strings.Contains(src.Header.Get("Cookie"), "__puus=p0") {
		t.Fatalf("播放要带 Cookie、Referer 和 UA：%v", src.Header)
	}
	if src, err := d.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "normal"); err != nil || src.HLS || src.URL != f.srv.URL+"/play/"+mv.id+"/normal.mp4" {
		t.Fatalf("mp4 不是播放列表：%+v %v", src, err)
	}
	for _, k := range []string{"4k", "nope"} {
		if _, err := d.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, k); !errors.Is(err, driver.ErrNotFound) {
			t.Fatalf("清晰度 %s 应当是 ErrNotFound：%v", k, err)
		}
	}
	f.mu.Lock()
	before := f.calls["/file/v2/play"]
	f.mu.Unlock()
	if _, err := d.VideoStreams(ctx, driver.Ref{Path: "/v"}); err == nil {
		t.Fatal("目录不能播放")
	}
	if _, err := d.VideoSource(ctx, driver.Ref{Path: "/v"}, "super"); err == nil {
		t.Fatal("目录不能播放")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls["/file/v2/play"] != before {
		t.Fatal("目录不应请求播放接口")
	}
}

// 后台保活：没有任何操作时也定时访问夸克，续期后的 Cookie 会写回；关闭存储后停止。
func TestKeepAlive(t *testing.T) {
	f := newFake(t)
	env := cnbasetest.New(Config{Cookie: "a=1; __puus=p0; __pus=s0"}, f.srv.Client(), 2)
	d := &Quark{api: f.srv.URL, lim: cnbase.NewLimiter(0), poll: time.Millisecond, page: 2, alive: 20 * time.Millisecond}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.rotate = true
	f.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(env.Saved("cookie"), "__puus=p1") {
		if time.Now().After(deadline) {
			t.Fatalf("保活没有把续期后的 Cookie 写回：%q", env.Saved("cookie"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.Close()
	d.Close() // 关两次也没事
	time.Sleep(30 * time.Millisecond)
	f.mu.Lock()
	n := f.calls["/config"]
	f.mu.Unlock()
	time.Sleep(80 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls["/config"] != n {
		t.Fatalf("关闭后不应该再访问：%d → %d", n, f.calls["/config"])
	}
}

// Cookie 失效后存储报告出错，Cookie 恢复可用后自动变回正常。
func TestHealth(t *testing.T) {
	f, d, _ := setup(t)
	if err := d.Health(); err != nil {
		t.Fatalf("刚加载时应该正常：%v", err)
	}
	f.mu.Lock()
	f.expired = true
	f.mu.Unlock()
	if _, _, err := d.Space(context.Background()); !errors.Is(err, errExpired) {
		t.Fatalf("应该报 Cookie 失效：%v", err)
	}
	if err := d.Health(); !errors.Is(err, errExpired) {
		t.Fatalf("Cookie 失效后应该报告出错：%v", err)
	}
	f.mu.Lock()
	f.expired = false
	f.mu.Unlock()
	if _, _, err := d.Space(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Health(); err != nil {
		t.Fatalf("恢复后应该正常：%v", err)
	}
}
