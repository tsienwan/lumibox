package pan115

import (
	"bytes"
	"context"
	"crypto/hmac"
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

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase/cnbasetest"
)

type node struct {
	id, parent, name string
	dir              bool
	data             []byte
}

type fake struct {
	t               *testing.T
	srv             *httptest.Server
	mu              sync.Mutex
	refresh, access string
	gen             int
	nodes           map[string]*node
	next            int
	pending         map[string]*pending // OSS 对象 → 待登记的上传
	parts           map[string]map[int][]byte
	expireOnce      bool
	stsGen          int
	ossPuts         int
	ua              string
}

type pending struct {
	parent, name string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, refresh: "rt1", nodes: map[string]*node{"0": {id: "0", dir: true}}, pending: map[string]*pending{}, parts: map[string]map[int][]byte{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(parent, name string, dir bool, data []byte) *node {
	f.next++
	n := &node{id: strconv.Itoa(1000 + f.next), parent: parent, name: name, dir: dir, data: data}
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

func ok(w http.ResponseWriter, data any, extra map[string]any) {
	m := map[string]any{"state": true, "code": 0, "message": "", "data": data}
	for k, v := range extra {
		m[k] = v
	}
	_ = json.NewEncoder(w).Encode(m)
}

func fail(w http.ResponseWriter, code int, msg string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "code": code, "message": msg, "data": []any{}})
}

func sha1hex(b []byte) string {
	s := sha1.Sum(b)
	return strings.ToUpper(hex.EncodeToString(s[:]))
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/bkt/") {
		f.oss(w, r)
		return
	}
	_ = r.ParseForm()
	fv := r.Form.Get
	if r.URL.Path == "/open/refreshToken" {
		if fv("refresh_token") != f.refresh {
			_ = json.NewEncoder(w).Encode(map[string]any{"state": 0, "code": 40140116, "message": "refresh token invalid"})
			return
		}
		f.gen++
		f.refresh, f.access = fmt.Sprintf("rt%d", f.gen+1), fmt.Sprintf("at%d", f.gen+1)
		_ = json.NewEncoder(w).Encode(map[string]any{"state": 1, "code": 0, "data": map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 7200}})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.access {
		fail(w, 40140125, "access_token 无效")
		return
	}
	switch r.URL.Path {
	case "/open/user/info":
		ok(w, map[string]any{"rt_space_info": map[string]any{"all_total": map[string]any{"size": "5000"}, "all_use": map[string]any{"size": 50}}}, nil)
	case "/open/ufile/files":
		cid := fv("cid")
		if d, found := f.nodes[cid]; !found || !d.dir {
			cid = "0" // 115 的行为：目录不存在时返回根目录
		}
		var kids []*node
		for _, n := range f.nodes {
			if n.parent == cid && n.id != "0" {
				kids = append(kids, n)
			}
		}
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		off, _ := strconv.Atoi(fv("offset"))
		lim, _ := strconv.Atoi(fv("limit"))
		end := min(off+lim, len(kids))
		data := []map[string]any{}
		for _, n := range kids[min(off, end):end] {
			fc := "1"
			if n.dir {
				fc = "0"
			}
			data = append(data, map[string]any{"fid": n.id, "pid": n.parent, "fc": fc, "fn": n.name, "fs": len(n.data), "pc": "pc" + n.id, "upt": "1700000000", "sha1": sha1hex(n.data)})
		}
		ok(w, data, map[string]any{"count": len(kids), "cid": cid})
	case "/open/ufile/downurl":
		id := strings.TrimPrefix(fv("pick_code"), "pc")
		if _, found := f.nodes[id]; !found {
			fail(w, 50028, "文件不存在")
			return
		}
		f.ua = r.Header.Get("User-Agent")
		ok(w, map[string]any{id: map[string]any{"file_name": "x", "url": map[string]string{"url": f.srv.URL + "/dl/" + id}}}, nil)
	case "/open/video/play":
		n := f.nodes[strings.TrimPrefix(fv("pick_code"), "pc")]
		if n == nil || r.Method != http.MethodGet {
			fail(w, 50028, "文件不存在")
			return
		}
		f.ua = r.Header.Get("User-Agent")
		// 数字有的是字符串；没有地址的一项（还在转码）应当跳过。
		u := f.srv.URL + "/m3u8/" + n.id
		ok(w, map[string]any{"file_name": n.name, "video_url": []map[string]any{
			{"url": u + "/4", "height": "1080", "definition": 4, "title": "超清"},
			{"url": u + "/3", "height": 720, "definition": "3", "title": "高清"},
			{"url": "", "height": 2160, "definition": 5, "title": "4K"},
		}}, nil)
	case "/open/folder/add":
		if f.child(fv("pid"), fv("file_name")) != nil {
			fail(w, 20004, "该目录名称已存在")
			return
		}
		n := f.add(fv("pid"), fv("file_name"), true, nil)
		ok(w, map[string]any{"file_name": n.name, "file_id": n.id}, nil)
	case "/open/ufile/update":
		n := f.nodes[fv("file_id")]
		if n == nil {
			fail(w, 50028, "文件不存在")
			return
		}
		n.name = fv("file_name")
		ok(w, map[string]any{"file_name": n.name}, nil)
	case "/open/ufile/move":
		n := f.nodes[fv("file_ids")]
		n.parent = fv("to_cid")
		ok(w, []any{}, nil)
	case "/open/ufile/copy":
		n := f.nodes[fv("file_id")]
		f.add(fv("pid"), n.name, n.dir, n.data)
		ok(w, []any{}, nil)
	case "/open/ufile/delete":
		if f.nodes[fv("file_ids")] == nil || f.nodes[fv("file_ids")].parent != fv("parent_id") {
			fail(w, 990002, "参数错误")
			return
		}
		delete(f.nodes, fv("file_ids"))
		ok(w, []string{}, nil)
	case "/open/upload/init":
		target := strings.TrimPrefix(fv("target"), "U_1_")
		for _, n := range f.nodes {
			if !n.dir && n.id != "0" && sha1hex(n.data) == fv("fileid") {
				if fv("sign_key") == "" {
					ok(w, map[string]any{"status": 7, "sign_key": "k", "sign_check": "1-3"}, nil)
					return
				}
				if fv("sign_val") != sha1hex(n.data[1:4]) {
					fail(w, 1, "校验失败")
					return
				}
				nn := f.add(target, fv("file_name"), false, n.data)
				ok(w, map[string]any{"status": 2, "file_id": nn.id, "pick_code": "pc" + nn.id}, nil)
				return
			}
		}
		obj := fmt.Sprintf("u/%d", len(f.pending)+1)
		f.pending[obj] = &pending{parent: target, name: fv("file_name")}
		ok(w, map[string]any{"status": 1, "bucket": "bkt", "object": obj,
			"callback": map[string]string{"callback": `{"callbackUrl":"cb"}`, "callback_var": `{"x:a":"b"}`}}, nil)
	case "/open/upload/get_token":
		f.stsGen++
		ok(w, map[string]any{"endpoint": f.srv.URL, "AccessKeyId": "ak", "AccessKeySecret": "sk", "SecurityToken": fmt.Sprintf("sts%d", f.stsGen)}, nil)
	default:
		http.NotFound(w, r)
	}
}

// oss 模拟阿里云 OSS：校验签名，处理分片上传，完成时“回调”登记文件。
func (f *fake) oss(w http.ResponseWriter, r *http.Request) {
	object := strings.TrimPrefix(r.URL.Path, "/bkt/")
	sub := r.URL.RawQuery
	var keys []string
	for k := range r.Header {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-oss-") {
			keys = append(keys, lk)
		}
	}
	sort.Strings(keys)
	canon := ""
	for _, k := range keys {
		canon += k + ":" + r.Header.Get(k) + "\n"
	}
	res := "/bkt/" + object
	if sub != "" {
		res += "?" + sub
	}
	sts := r.Method + "\n\n" + r.Header.Get("Content-Type") + "\n" + r.Header.Get("Date") + "\n" + canon + res
	mac := hmac.New(sha1.New, []byte("sk"))
	mac.Write([]byte(sts))
	if r.Header.Get("Authorization") != "OSS ak:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte("<Error><Code>SignatureDoesNotMatch</Code></Error>"))
		return
	}
	if !strings.HasPrefix(r.Header.Get("X-Oss-Security-Token"), "sts") {
		w.WriteHeader(403)
		_, _ = w.Write([]byte("<Error><Code>InvalidSecurityToken</Code></Error>"))
		return
	}
	body, _ := io.ReadAll(r.Body)
	finish := func(data []byte) {
		cb, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-Oss-Callback"))
		if string(cb) != `{"callbackUrl":"cb"}` {
			w.WriteHeader(400)
			return
		}
		p := f.pending[object]
		n := f.add(p.parent, p.name, false, data)
		ok(w, map[string]any{"file_id": n.id, "pick_code": "pc" + n.id}, nil)
	}
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPut && sub == "":
		f.ossPuts++
		finish(body)
	case r.Method == http.MethodPost && sub == "uploads":
		f.parts[object] = map[int][]byte{}
		_, _ = w.Write([]byte("<InitiateMultipartUploadResult><UploadId>UP1</UploadId></InitiateMultipartUploadResult>"))
	case r.Method == http.MethodPut && q.Get("uploadId") == "UP1":
		if f.expireOnce {
			f.expireOnce = false
			w.WriteHeader(403)
			_, _ = w.Write([]byte("<Error><Code>SecurityTokenExpired</Code></Error>"))
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.parts[object][n] = body
		f.ossPuts++
		w.Header().Set("ETag", fmt.Sprintf(`"e%d"`, n))
	case r.Method == http.MethodPost && q.Get("uploadId") == "UP1":
		var c struct {
			Parts []completePart `xml:"Part"`
		}
		if xml.Unmarshal(body, &c) != nil {
			w.WriteHeader(400)
			return
		}
		var all []byte
		for i, p := range c.Parts {
			if p.PartNumber != i+1 || p.ETag != fmt.Sprintf(`"e%d"`, i+1) {
				w.WriteHeader(400)
				return
			}
			all = append(all, f.parts[object][i+1]...)
		}
		finish(all)
	default:
		w.WriteHeader(400)
	}
}

func setup(t *testing.T) (*fake, *Pan115, *cnbasetest.Env) {
	f := newFake(t)
	env := cnbasetest.New(Config{RefreshToken: "rt1"}, f.srv.Client(), 2)
	d := &Pan115{api: f.srv.URL, passport: f.srv.URL, partSz: 5, lim: cnbase.NewLimiter(0)}
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, d, env
}

func TestTokenRefresh(t *testing.T) {
	f, d, env := setup(t)
	if env.Saved("refresh_token") != "rt2" || env.Saved("access_token") != "at2" {
		t.Fatalf("初始化后应写回：%q", env.Saved("refresh_token"))
	}
	f.mu.Lock()
	f.access = "x"
	f.mu.Unlock()
	used, total, err := d.Space(context.Background())
	if err != nil || used != 50 || total != 5000 {
		t.Fatalf("容量：%d %d %v", used, total, err)
	}
	if env.Saved("refresh_token") != "rt3" {
		t.Fatalf("刷新后应写回：%q", env.Saved("refresh_token"))
	}
}

func TestListAndOpen(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("0", "many", true, nil)
	for i := 0; i < 201; i++ {
		f.add(dir.id, fmt.Sprintf("f%03d", i), false, []byte("data"))
	}
	f.mu.Unlock()
	es, err := d.List(ctx, driver.Ref{Path: "/many"})
	if err != nil || len(es) != 201 || es[0].ModTime.Unix() != 1700000000 || es[0].Size != 4 {
		t.Fatalf("翻页：%d %v %+v", len(es), err, es)
	}
	l, err := d.Open(ctx, driver.Ref{Path: "/many/f010"}, driver.OpenOptions{Redirect: true, UserAgent: "TestBrowser/1"})
	if err != nil || !strings.Contains(l.URL, "/dl/") || l.Header.Get("User-Agent") != "TestBrowser/1" {
		t.Fatalf("跳转用的链接应绑定客户端 UA：%+v %v", l, err)
	}
	l, err = d.Open(ctx, driver.Ref{Path: "/many/f010"}, driver.OpenOptions{UserAgent: "TestBrowser/1"})
	if err != nil || l.Header.Get("User-Agent") != serverUA {
		t.Fatalf("代理用的链接应使用服务器 UA：%+v %v", l, err)
	}
	// 目录被外部删除：115 返回根目录内容，驱动应识别为不存在。
	f.mu.Lock()
	delete(f.nodes, dir.id)
	f.mu.Unlock()
	if _, err := d.List(ctx, driver.Ref{Path: "/many"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应当 ErrNotFound：%v", err)
	}
}

func TestWriteOps(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "a"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名应当 ErrExists：%v", err)
	}
	// 小文件：一次 PutObject。
	s, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 3, Reader: strings.NewReader("abc")})
	if err != nil || s.ID == "" {
		t.Fatalf("小文件：%+v %v", s, err)
	}
	// 分片：5 字节一片，中途临时凭据过期一次。
	f.mu.Lock()
	f.expireOnce = true
	f.mu.Unlock()
	big := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	e, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "big", Size: int64(len(big)), Reader: bytes.NewReader(big)})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := f.nodes[e.ID].data
	puts := f.ossPuts
	f.mu.Unlock()
	if !bytes.Equal(got, big) {
		t.Fatalf("分片拼接不对：%q", got)
	}
	// 秒传（含二次校验）：不再写 OSS。
	if _, err := d.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "copy", Size: -1, Reader: bytes.NewReader(big)}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.ossPuts != puts {
		t.Fatal("秒传不应写 OSS")
	}
	f.mu.Unlock()
	if l, err := d.Open(ctx, driver.Ref{Path: "/b/copy"}, driver.OpenOptions{}); err != nil || l.URL == "" {
		t.Fatalf("新上传的文件应能下载：%v", err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖应当 ErrExists：%v", err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s.txt", Size: 1, Reader: strings.NewReader("x"), Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	_, stillOld := f.nodes[s.ID]
	f.mu.Unlock()
	if stillOld {
		t.Fatal("覆盖后旧文件应删除")
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a/big"}, "big2"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/a/big2"}, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Copy(ctx, driver.Ref{Path: "/b/big2"}, driver.Ref{Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/a/big2"}); err != nil {
		t.Fatalf("复制后应能找到：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/b/big2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b/big2"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删除根目录")
	}
}

func TestVideoStreams(t *testing.T) {
	f, d, _ := setup(t)
	ctx := context.Background()
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "v"); err != nil {
		t.Fatal(err)
	}
	e, err := d.Put(ctx, driver.Ref{Path: "/v"}, driver.Upload{Name: "a.mp4", Size: 5, Reader: strings.NewReader("video")})
	if err != nil {
		t.Fatal(err)
	}
	var _ driver.VideoStreamer = d
	ss, err := d.VideoStreams(ctx, driver.Ref{Path: "/v/a.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	want := []driver.VideoStream{{Key: "4", Label: "1080P", Height: 1080, HLS: true}, {Key: "3", Label: "720P", Height: 720, HLS: true}}
	if fmt.Sprint(ss) != fmt.Sprint(want) {
		t.Fatalf("清晰度：%+v", ss)
	}
	f.mu.Lock()
	f.ua = ""
	f.mu.Unlock()
	src, err := d.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "3")
	if err != nil || src.URL != f.srv.URL+"/m3u8/"+e.ID+"/3" || !src.HLS || src.Header.Get("User-Agent") != serverUA {
		t.Fatalf("播放来源：%+v %v", src, err)
	}
	f.mu.Lock()
	ua := f.ua
	f.mu.Unlock()
	if ua != serverUA {
		t.Fatalf("请求播放地址应当用服务器 UA：%q", ua)
	}
	for _, k := range []string{"5", "nope"} {
		if _, err := d.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, k); !errors.Is(err, driver.ErrNotFound) {
			t.Fatalf("清晰度 %s 应当是 ErrNotFound：%v", k, err)
		}
	}
	if _, err := d.VideoStreams(ctx, driver.Ref{Path: "/v"}); err == nil {
		t.Fatal("目录不能播放")
	}
	if _, err := d.VideoSource(ctx, driver.Ref{Path: "/v"}, "3"); err == nil {
		t.Fatal("目录不能播放")
	}
	if _, err := d.VideoStreams(ctx, driver.Ref{Path: "/v/missing.mp4"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
}
