package baidu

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
	"net/url"
	"path"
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
	fsid  int64
	isdir bool
	data  []byte
}

type fake struct {
	srv             *httptest.Server
	mu              sync.Mutex
	refresh, access string
	gen             int
	files           map[string]*node // 绝对路径 → 节点
	next            int64
	parts           map[string]map[int][]byte
	uploads         int
	headUA          string
	adLTime         int          // 转码播放要等的广告秒数，小于 0 表示不用等
	streams         []url.Values // 收到的转码播放请求
	streamUA        string
}

func newFake(t *testing.T) *fake {
	f := &fake{refresh: "rt1", adLTime: -1, files: map[string]*node{"/": {isdir: true}}, parts: map[string]map[int][]byte{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(p string, isdir bool, data []byte) *node {
	f.next++
	n := &node{fsid: f.next, isdir: isdir, data: data}
	f.files[p] = n
	return n
}

func (f *fake) info(p string, n *node) map[string]any {
	d := 0
	if n.isdir {
		d = 1
	}
	return map[string]any{"fs_id": n.fsid, "path": p, "server_filename": path.Base(p), "size": len(n.data), "isdir": d, "server_mtime": 1700000000}
}

func reply(w http.ResponseWriter, v map[string]any) {
	if _, ok := v["errno"]; !ok {
		v["errno"] = 0
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseMultipartForm(1 << 20)
	_ = r.ParseForm()
	q := r.URL.Query()
	fv := func(k string) string { return r.Form.Get(k) }
	switch r.URL.Path {
	case "/oauth/2.0/token":
		if q.Get("client_id") != "ak" || q.Get("client_secret") != "sk" || q.Get("refresh_token") != f.refresh {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "bad"})
			return
		}
		f.gen++
		f.refresh, f.access = fmt.Sprintf("rt%d", f.gen+1), fmt.Sprintf("at%d", f.gen+1)
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": f.access, "refresh_token": f.refresh, "expires_in": 100})
		return
	case "/rest/2.0/pcs/superfile2":
		if q.Get("access_token") != f.access {
			reply(w, map[string]any{"error_code": 31045, "error_msg": "token"})
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			w.WriteHeader(400)
			return
		}
		b, _ := io.ReadAll(file)
		seq, _ := strconv.Atoi(q.Get("partseq"))
		f.parts[q.Get("uploadid")][seq] = b
		f.uploads++
		sum := md5.Sum(b)
		reply(w, map[string]any{"md5": hex.EncodeToString(sum[:])})
		return
	case "/rest/2.0/pcs/file":
		reply(w, map[string]any{"servers": []map[string]string{{"server": f.srv.URL}}})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/dlink/") {
		if q.Get("access_token") != f.access || r.Method != http.MethodHead {
			w.WriteHeader(403)
			return
		}
		f.headUA = r.Header.Get("User-Agent")
		w.Header().Set("Location", "/cdn/"+strings.TrimPrefix(r.URL.Path, "/dlink/"))
		w.WriteHeader(http.StatusFound)
		return
	}
	if q.Get("access_token") != f.access {
		reply(w, map[string]any{"errno": -6, "errmsg": "token"})
		return
	}
	switch r.URL.Path + "?" + q.Get("method") {
	case "/rest/2.0/xpan/nas?uinfo":
		reply(w, map[string]any{"vip_type": 0})
	case "/api/quota?":
		reply(w, map[string]any{"total": 2000, "used": 20})
	case "/rest/2.0/xpan/file?list":
		dir := q.Get("dir")
		if d, ok := f.files[dir]; !ok || !d.isdir {
			reply(w, map[string]any{"errno": -9})
			return
		}
		var names []string
		for p := range f.files {
			if p != "/" && path.Dir(p) == dir {
				names = append(names, p)
			}
		}
		sort.Strings(names)
		start, _ := strconv.Atoi(q.Get("start"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		end := min(start+limit, len(names))
		list := []map[string]any{}
		for _, p := range names[min(start, end):end] {
			list = append(list, f.info(p, f.files[p]))
		}
		reply(w, map[string]any{"list": list})
	case "/rest/2.0/xpan/multimedia?filemetas":
		id := strings.Trim(q.Get("fsids"), "[]")
		for _, n := range f.files {
			if strconv.FormatInt(n.fsid, 10) == id {
				reply(w, map[string]any{"list": []map[string]string{{"dlink": f.srv.URL + "/dlink/" + id + "?sign=x"}}})
				return
			}
		}
		reply(w, map[string]any{"errno": 42213})
	case "/rest/2.0/xpan/file?streaming":
		f.streams = append(f.streams, q)
		f.streamUA = r.Header.Get("User-Agent")
		n, ok := f.files[q.Get("path")]
		if !ok || n.isdir {
			reply(w, map[string]any{"errno": 31066, "errmsg": "file does not exist"})
			return
		}
		if q.Get("type") == "M3U8_AUTO_1080" {
			reply(w, map[string]any{"errno": 31346, "errmsg": "need vip"})
			return
		}
		if f.adLTime >= 0 && q.Get("adToken") != "adt-1" {
			reply(w, map[string]any{"errno": 133, "adTime": 15, "adToken": "adt-1", "ltime": f.adLTime})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10,\n/seg/0.ts?type=" + q.Get("type") + "\n#EXT-X-ENDLIST\n"))
	case "/rest/2.0/xpan/file?create":
		p := fv("path")
		if _, ok := f.files[p]; ok && fv("rtype") != "3" {
			reply(w, map[string]any{"errno": -8})
			return
		}
		if fv("isdir") == "1" {
			n := f.add(p, true, nil)
			reply(w, f.info(p, n))
			return
		}
		var blocks []string
		_ = json.Unmarshal([]byte(fv("block_list")), &blocks)
		parts := f.parts[fv("uploadid")]
		var all []byte
		for i := range blocks {
			all = append(all, parts[i]...)
		}
		n := f.add(p, false, all)
		reply(w, f.info(p, n))
	case "/rest/2.0/xpan/file?precreate":
		p := fv("path")
		if _, ok := f.files[p]; ok && fv("rtype") != "3" {
			reply(w, map[string]any{"errno": -8})
			return
		}
		for _, n := range f.files {
			sum := md5.Sum(n.data)
			if !n.isdir && hex.EncodeToString(sum[:]) == fv("content-md5") {
				nn := f.add(p, false, n.data)
				reply(w, map[string]any{"return_type": 2, "info": f.info(p, nn)})
				return
			}
		}
		var blocks []string
		_ = json.Unmarshal([]byte(fv("block_list")), &blocks)
		id := fmt.Sprintf("up%d", len(f.parts)+1)
		f.parts[id] = map[int][]byte{}
		seqs := []int{}
		for i := range blocks {
			seqs = append(seqs, i)
		}
		reply(w, map[string]any{"return_type": 1, "uploadid": id, "block_list": seqs})
	case "/rest/2.0/xpan/file?filemanager":
		var list []json.RawMessage
		_ = json.Unmarshal([]byte(fv("filelist")), &list)
		for _, raw := range list {
			var it struct{ Path, Dest, Newname string }
			if json.Unmarshal(raw, &it) != nil {
				_ = json.Unmarshal(raw, &it.Path)
			}
			n, ok := f.files[it.Path]
			if !ok {
				reply(w, map[string]any{"errno": 12, "info": []map[string]int{{"errno": -9}}})
				return
			}
			var dst string
			switch q.Get("opera") {
			case "rename":
				dst = path.Join(path.Dir(it.Path), it.Newname)
			case "move", "copy":
				dst = path.Join(it.Dest, it.Newname)
			case "delete":
				for p := range f.files {
					if p == it.Path || strings.HasPrefix(p, it.Path+"/") {
						delete(f.files, p)
					}
				}
				continue
			}
			if _, ok := f.files[dst]; ok {
				reply(w, map[string]any{"errno": 12, "info": []map[string]int{{"errno": -8}}})
				return
			}
			if q.Get("opera") == "copy" {
				f.add(dst, n.isdir, n.data)
			} else {
				delete(f.files, it.Path)
				f.files[dst] = n
			}
		}
		reply(w, map[string]any{})
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T) (*fake, *Baidu, *cnbasetest.Env) {
	f := newFake(t)
	f.add("/root", true, nil)
	env := cnbasetest.New(Config{ClientID: "ak", ClientSecret: "sk", RefreshToken: "rt1", RootPath: "/root"}, f.srv.Client(), 3)
	b := &Baidu{api: f.srv.URL, oauth: f.srv.URL, pcs: f.srv.URL, sliceSz: 4, lim: cnbase.NewLimiter(0)}
	if err := b.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, b, env
}

func TestTokenRefresh(t *testing.T) {
	f, b, env := setup(t)
	if env.Saved("refresh_token") != "rt2" || env.Saved("access_token") != "at2" {
		t.Fatalf("初始化后应写回令牌：%q", env.Saved("refresh_token"))
	}
	f.mu.Lock()
	f.access = "gone"
	f.mu.Unlock()
	used, total, err := b.Space(context.Background())
	if err != nil || used != 20 || total != 2000 {
		t.Fatalf("容量：%d %d %v", used, total, err)
	}
	if env.Saved("refresh_token") != "rt3" {
		t.Fatalf("刷新后应写回：%q", env.Saved("refresh_token"))
	}
}

func TestListPagingAndOpen(t *testing.T) {
	f, b, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.add("/root/many", true, nil)
	for i := 0; i < 1001; i++ {
		f.add(fmt.Sprintf("/root/many/f%04d", i), false, []byte("x"))
	}
	f.mu.Unlock()
	es, err := b.List(ctx, driver.Ref{Path: "/many"})
	if err != nil || len(es) != 1001 {
		t.Fatalf("翻页：%d %v", len(es), err)
	}
	l, err := b.Open(ctx, driver.Ref{Path: "/many/f0007"}, driver.OpenOptions{Redirect: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.URL, f.srv.URL+"/cdn/") || l.Header.Get("User-Agent") != "pan.baidu.com" || strings.Contains(l.URL, "access_token") {
		t.Fatalf("链接不对：%+v", l)
	}
	f.mu.Lock()
	ua := f.headUA
	f.mu.Unlock()
	if ua != "pan.baidu.com" {
		t.Fatalf("解析跳转时应带 UA：%q", ua)
	}
	if _, err := b.List(ctx, driver.Ref{Path: "/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应当 ErrNotFound：%v", err)
	}
}

func TestWriteOps(t *testing.T) {
	f, b, _ := setup(t)
	ctx := context.Background()
	if _, err := b.Mkdir(ctx, driver.Ref{Path: "/"}, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Mkdir(ctx, driver.Ref{Path: "/"}, "a"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名应当 ErrExists：%v", err)
	}
	if _, err := b.Mkdir(ctx, driver.Ref{Path: "/"}, "b"); err != nil {
		t.Fatal(err)
	}
	data := []byte("hello baidu netdisk!!")
	e, err := b.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "f.bin", Size: int64(len(data)), Reader: bytes.NewReader(data)})
	if err != nil || e.Size != int64(len(data)) {
		t.Fatalf("分片上传：%+v %v", e, err)
	}
	f.mu.Lock()
	got, ups := f.files["/root/a/f.bin"].data, f.uploads
	f.mu.Unlock()
	if !bytes.Equal(got, data) || ups != 6 {
		t.Fatalf("内容或分片数不对：%q %d", got, ups)
	}
	// 同样内容秒传，不再上传分片。
	if _, err := b.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "same.bin", Size: -1, Reader: bytes.NewReader(data)}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "small", Size: 2, Reader: strings.NewReader("hi")}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	ups2 := f.uploads
	f.mu.Unlock()
	if ups2 != 7 {
		t.Fatalf("秒传不应上传分片，小文件一片：%d", ups2)
	}
	if _, err := b.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "f.bin", Size: 1, Reader: strings.NewReader("z")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖应当 ErrExists：%v", err)
	}
	if _, err := b.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "empty", Size: 0, Reader: strings.NewReader("")}); err == nil {
		t.Fatal("空文件应当报错")
	}
	if _, err := b.Rename(ctx, driver.Ref{Path: "/a/f.bin"}, "g.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Move(ctx, driver.Ref{Path: "/a/g.bin"}, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Copy(ctx, driver.Ref{Path: "/b/g.bin"}, driver.Ref{Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(ctx, driver.Ref{Path: "/a/g.bin"}, driver.OpenOptions{}); err != nil {
		t.Fatalf("复制出来的文件应当能下载：%v", err)
	}
	if _, err := b.Move(ctx, driver.Ref{Path: "/a/g.bin"}, driver.Ref{Path: "/b"}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("目标重名应当 ErrExists：%v", err)
	}
	if err := b.Remove(ctx, driver.Ref{Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Stat(ctx, driver.Ref{Path: "/b/g.bin"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
	if err := b.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删除根目录")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for p := range f.files {
		if strings.HasPrefix(p, "/root/b") {
			t.Fatalf("远端还留着 %s", p)
		}
	}
}

func TestVideoStreams(t *testing.T) {
	f, b, _ := setup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.add("/root/v", true, nil)
	f.add("/root/v/a.mp4", false, []byte("video"))
	f.mu.Unlock()
	var _ driver.VideoStreamer = b
	ss, err := b.VideoStreams(ctx, driver.Ref{Path: "/v/a.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	want := []driver.VideoStream{{Key: "M3U8_AUTO_1080", Label: "1080P", Height: 1080, HLS: true},
		{Key: "M3U8_AUTO_720", Label: "720P", Height: 720, HLS: true}, {Key: "M3U8_AUTO_480", Label: "480P", Height: 480, HLS: true}}
	if fmt.Sprint(ss) != fmt.Sprint(want) {
		t.Fatalf("清晰度：%+v", ss)
	}
	tok := b.token()
	check := func(src *driver.VideoSource, key string) {
		t.Helper()
		if !src.HLS || !bytes.HasPrefix(src.Playlist, []byte("#EXTM3U")) || !bytes.Contains(src.Playlist, []byte("type="+key)) {
			t.Fatalf("播放列表：%+v %q", src, src.Playlist)
		}
		if !strings.HasPrefix(src.Header.Get("User-Agent"), "xpanvideo") {
			t.Fatalf("播放要带 xpanvideo 的 UA：%v", src.Header)
		}
		if bytes.Contains(src.Playlist, []byte(tok)) || strings.Contains(src.URL, tok) || strings.Contains(src.URL, "access_token") {
			t.Fatalf("访问令牌不应出现在播放来源里：%+v", src)
		}
	}
	// 不用等广告：一次请求拿到 m3u8。
	src, err := b.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "M3U8_AUTO_720")
	if err != nil {
		t.Fatal(err)
	}
	check(src, "M3U8_AUTO_720")
	f.mu.Lock()
	if len(f.streams) != 1 || f.streams[0].Get("path") != "/root/v/a.mp4" || f.streams[0].Get("type") != "M3U8_AUTO_720" || !strings.HasPrefix(f.streamUA, "xpanvideo") {
		t.Fatalf("播放请求不对：%v UA=%q", f.streams, f.streamUA)
	}
	// 要等广告（0 秒）：第二次请求带上 adToken。
	f.streams, f.adLTime = nil, 0
	f.mu.Unlock()
	src, err = b.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "M3U8_AUTO_480")
	if err != nil {
		t.Fatal(err)
	}
	check(src, "M3U8_AUTO_480")
	f.mu.Lock()
	if len(f.streams) != 2 || f.streams[0].Get("adToken") != "" || f.streams[1].Get("adToken") != "adt-1" {
		t.Fatalf("等广告后应当带 adToken 再请求一次：%v", f.streams)
	}
	// 要等的时间超过上限：直接报错，不等也不再请求。
	f.streams, f.adLTime = nil, 3600
	f.mu.Unlock()
	start := time.Now()
	if _, err := b.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "M3U8_AUTO_480"); err == nil {
		t.Fatal("广告太长应当报错")
	}
	f.mu.Lock()
	n := len(f.streams)
	f.adLTime = -1
	f.mu.Unlock()
	if time.Since(start) > 5*time.Second || n != 1 {
		t.Fatalf("广告太长时不应等待或重试：%v %d", time.Since(start), n)
	}
	// 其他错误码照常报错（非会员选 1080P）。
	if _, err := b.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "M3U8_AUTO_1080"); err == nil {
		t.Fatal("非会员选 1080P 应当报错")
	}
	if _, err := b.VideoSource(ctx, driver.Ref{Path: "/v/a.mp4"}, "nope"); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不认识的清晰度应当是 ErrNotFound：%v", err)
	}
	if _, err := b.VideoSource(ctx, driver.Ref{Path: "/v/missing.mp4"}, "M3U8_AUTO_720"); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
	f.mu.Lock()
	before := len(f.streams)
	f.mu.Unlock()
	if _, err := b.VideoStreams(ctx, driver.Ref{Path: "/v"}); err == nil {
		t.Fatal("目录不能播放")
	}
	if _, err := b.VideoSource(ctx, driver.Ref{Path: "/v"}, "M3U8_AUTO_720"); err == nil {
		t.Fatal("目录不能播放")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.streams) != before {
		t.Fatal("目录不应请求播放接口")
	}
}
