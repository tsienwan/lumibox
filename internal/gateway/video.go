package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/multiget"
	"github.com/tsienwan/lumibox/internal/offline"
)

// 网盘转码播放（清晰度切换）。
//
// 驱动给出各清晰度的播放来源（HLS 播放列表或视频文件，取的时候可能要带 Cookie、Referer 等请求头）。
// 浏览器不直接连网盘：播放列表由服务器取回并改写，里面每个分片、密钥、子播放列表都换成
// /api/v1/fs/video/seg 的地址，地址里带着上游地址和签名（绑定请求者、文件、清晰度、有效期），
// 服务器校验签名和权限后带上驱动要求的请求头代取。没有签名的地址一律不代取，所以它不是开放代理；
// 连接上游时还会拦截本机和内网地址。

const (
	videoSegTTL    = 6 * time.Hour
	videoSourceTTL = 5 * time.Minute
	// 长视频的低清晰度分片多、地址又长（夸克 2 个半小时的 270P 超过 2 MB），上限放宽些。
	maxVideoPlaylist = 16 << 20
)

type videoCacheEntry struct {
	src *driver.VideoSource
	exp time.Time
}

type videoCache struct {
	mu sync.Mutex
	m  map[string]videoCacheEntry

	ahead segAheadCache // 预取的分片

	proxied sync.Map // 出口代理地址 → 经这个代理代取视频的客户端
}

// videoClient 返回代取某个文件的视频用的客户端：文件所在的存储设了出口代理时也经代理去取
// （网盘给的播放地址常常绑定取地址时的出口 IP，取地址和取分片必须走同一条路）。
func (s *Server) videoClient(g string) *http.Client {
	p := s.FS.ProxyFor(g)
	if p == nil || s.Deps.VideoClient != nil { // 测试注入的客户端优先
		return s.videoHTTP
	}
	if c, ok := s.videos.proxied.Load(p.String()); ok {
		return c.(*http.Client)
	}
	c, _ := s.videos.proxied.LoadOrStore(p.String(), offline.SafeProxyClient(p, s.cfg.Dev))
	return c.(*http.Client)
}

func (c *videoCache) get(k string) *driver.VideoSource {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok && time.Now().Before(e.exp) {
		return e.src
	}
	return nil
}

func (c *videoCache) put(k string, src *driver.VideoSource) {
	exp := time.Now().Add(videoSourceTTL)
	if !src.Expires.IsZero() && src.Expires.Add(-30*time.Second).Before(exp) {
		exp = src.Expires.Add(-30 * time.Second)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]videoCacheEntry{}
	}
	now := time.Now()
	for k2, e := range c.m {
		if now.After(e.exp) {
			delete(c.m, k2)
		}
	}
	c.m[k] = videoCacheEntry{src: src, exp: exp}
}

// videoSource 取某个清晰度的播放来源（短时间缓存，分片请求不用每次都问网盘）。
func (s *Server) videoSource(r *http.Request, g, key string) (*driver.VideoSource, error) {
	ck := g + "\x00" + key
	if src := s.videos.get(ck); src != nil {
		return src, nil
	}
	src, err := s.FS.VideoSource(r.Context(), g, key)
	if err != nil {
		return nil, err
	}
	s.videos.put(ck, src)
	return src, nil
}

// videoTarget 检查请求者对这个视频的读权限和目录密码，返回全局路径。
func (s *Server) videoTarget(r *http.Request, u *auth.User) (string, error) {
	g, err := s.userPath(u, r.URL.Query().Get("path"), access.Read)
	if err != nil {
		return "", err
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return "", err
	}
	return g, nil
}

// handleVideoStreams 列出网盘转码好的清晰度。不支持的存储返回空列表，前端只显示原画。
func (s *Server) handleVideoStreams(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.videoTarget(r, u)
	if err != nil {
		return err
	}
	streams, err := s.FS.VideoStreams(r.Context(), g)
	if err != nil && !errors.Is(err, driver.ErrNotSupported) {
		s.Log.Warn("取转码清晰度失败", "path", g, "err", err)
		streams = nil
	}
	sort.SliceStable(streams, func(i, j int) bool { return streams[i].Height > streams[j].Height })
	type view struct {
		Key    string `json:"key"`
		Label  string `json:"label"`
		Height int    `json:"height"`
		HLS    bool   `json:"hls"`
		URL    string `json:"url"`
	}
	out := []view{}
	p := r.URL.Query().Get("path")
	for _, st := range streams {
		q := url.Values{"path": {p}, "key": {st.Key}}
		out = append(out, view{Key: st.Key, Label: st.Label, Height: st.Height, HLS: st.HLS, URL: "/api/v1/fs/video/play?" + q.Encode()})
	}
	return writeJSON(w, map[string]any{"streams": out})
}

// handleVideoPlay 返回某个清晰度：HLS 时是改写过的播放列表，视频文件时跳到代取地址。
func (s *Server) handleVideoPlay(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.videoTarget(r, u)
	if err != nil {
		return err
	}
	key := r.URL.Query().Get("key")
	src, err := s.videoSource(r, g, key)
	if err != nil {
		return err
	}
	seg := s.segURLer(r.URL.Query().Get("path"), g, key, u)
	if !src.HLS {
		if !httpURL(src.URL) {
			return errors.New("网盘没有返回可以播放的地址")
		}
		http.Redirect(w, r, seg(src.URL), http.StatusFound)
		return nil
	}
	raw := src.Playlist
	base := src.URL
	if raw == nil {
		if !httpURL(src.URL) {
			return errors.New("网盘没有返回可以播放的地址")
		}
		resp, err := s.videoFetch(r, g, src, src.URL, false)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		// 网盘标成 HLS 的来源有时其实是整段视频（例如夸克低清晰度给的是 fMP4 文件）：
		// 先看开头，不是播放列表就按视频文件代取，别把几百 MB 当播放列表去读。
		br := bufio.NewReader(resp.Body)
		if !isPlaylistResp(resp) && !looksLikePlaylist(br) {
			http.Redirect(w, r, seg(src.URL), http.StatusFound)
			return nil
		}
		if raw, err = readPlaylist(br); err != nil {
			return err
		}
		base = resp.Request.URL.String()
	}
	s.videos.ahead.remember(g+"\x00"+key, mediaSegments(raw, base))
	return writePlaylist(w, rewriteM3U8(raw, base, seg))
}

// handleVideoSeg 代取播放列表里的分片、密钥或子播放列表。
func (s *Server) handleVideoSeg(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	g, err := s.videoTarget(r, u)
	if err != nil {
		return err
	}
	key, up, exp := q.Get("key"), q.Get("u"), q.Get("e")
	e, _ := strconv.ParseInt(exp, 10, 64)
	if e < time.Now().Unix() || !httpURL(up) || !s.Signer.CheckMAC(q.Get("s"), "video-seg", subjectOf(u), g, key, up, exp) {
		return &apiError{status: http.StatusForbidden, code: "forbidden", msg: "播放地址无效或已过期，请重新打开视频"}
	}
	r = s.carry(r, u, g)
	src, err := s.videoSource(r, g, key)
	if err != nil {
		return err
	}
	out := s.FS.Flow.Writer(r.Context(), w)
	ck := g + "\x00" + key
	// 顺带预取后面几个分片；这个分片已经预取（或正在预取）时等它取完直接给。
	s.videos.ahead.ahead(ck, up, s.videoSegFetcher(r.Context(), g, src))
	if r.Header.Get("Range") == "" {
		if e := s.videos.ahead.get(ck, up); e != nil {
			select {
			case <-e.done:
			case <-time.After(segWait): // 预取卡住了，自己去取
			case <-r.Context().Done():
				return nil
			}
			if isDone(e.done) && e.ok {
				h := w.Header()
				h.Set("Content-Type", safeMediaType(e.ctype))
				h.Set("Content-Length", strconv.Itoa(len(e.body)))
				h.Set("Cache-Control", "private, max-age=300")
				out.Write(e.body)
				return nil
			}
		}
	}
	// 上游连接卡死（一直没有新数据）时断开，播放器会重试，不会一直干等。
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stall := time.AfterFunc(segIdle, cancel)
	defer stall.Stop()
	resp, err := s.videoFetch(r.WithContext(ctx), g, src, up, true)
	if err != nil {
		if ctx.Err() != nil && r.Context().Err() == nil {
			return &apiError{status: http.StatusGatewayTimeout, code: "upstream", msg: "网盘的播放地址没有响应，请稍后重试"}
		}
		return err
	}
	defer resp.Body.Close()
	if isPlaylistResp(resp) {
		stall.Stop()
		raw, err := readPlaylist(resp.Body)
		if err != nil {
			return err
		}
		base := resp.Request.URL.String()
		s.videos.ahead.remember(ck, mediaSegments(raw, base))
		return writePlaylist(w, rewriteM3U8(raw, base, s.segURLer(q.Get("path"), g, key, u)))
	}
	h := w.Header()
	h.Set("Content-Type", safeMediaType(resp.Header.Get("Content-Type")))
	for _, k := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(resp.StatusCode)
	copyWatched(out, resp.Body, stall)
	return nil
}

func isDone(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// segURLer 生成带签名的代取地址。
func (s *Server) segURLer(userPath, g, key string, u *auth.User) func(string) string {
	exp := strconv.FormatInt(time.Now().Add(videoSegTTL).Unix(), 10)
	sub := subjectOf(u)
	return func(up string) string {
		q := url.Values{"path": {userPath}, "key": {key}, "u": {up}, "e": {exp},
			"s": {s.Signer.MAC("video-seg", sub, g, key, up, exp)}}
		return "/api/v1/fs/video/seg?" + q.Encode()
	}
}

// videoFetch 带着驱动要求的请求头取上游地址；passRange 时转发浏览器的 Range。g 是视频文件的全局路径。
func (s *Server) videoFetch(r *http.Request, g string, src *driver.VideoSource, up string, passRange bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, up, nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range src.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if rg := r.Header.Get("Range"); passRange && rg != "" {
		req.Header.Set("Range", rg)
	}
	client := s.videoClient(g)
	var resp *http.Response
	if passRange {
		// 代取视频内容（整段视频文件或分片）时，范围大就用几个连接同时取：服务器到网盘的单个连接常常很慢。
		resp, err = multiget.Do(client, req)
	} else {
		resp, err = client.Do(req)
	}
	if err != nil {
		return nil, errors.New("连不上网盘的播放地址")
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return nil, &apiError{status: http.StatusBadGateway, code: "upstream", msg: "网盘的播放地址返回了错误（" + strconv.Itoa(resp.StatusCode) + "），可能已经过期，请重新打开视频"}
	}
	resp.Body = s.fromVideo(r.Context(), resp.Body)
	return resp, nil
}

// fromVideo 给从播放地址收到的内容限速：它们不走存储的出站客户端。
func (s *Server) fromVideo(ctx context.Context, b io.ReadCloser) io.ReadCloser {
	return struct {
		io.Reader
		io.Closer
	}{s.FS.Flow.FromRemote(ctx, b), b}
}

func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func isPlaylistResp(resp *http.Response) bool {
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "mpegurl") {
		return true
	}
	return isPlaylist(resp.Request.URL.Path)
}

// safeMediaType 只放行音视频类型，其他一律按二进制返回，避免上游内容在本站被当成网页渲染。
func safeMediaType(ct string) string {
	mt, _, err := mime.ParseMediaType(ct)
	if err == nil && (strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "audio/")) {
		return mt
	}
	return "application/octet-stream"
}

// looksLikePlaylist 看开头是不是 #EXTM3U（允许 BOM 和空白），不消耗数据。
func looksLikePlaylist(br *bufio.Reader) bool {
	head, _ := br.Peek(64)
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	return bytes.HasPrefix(bytes.TrimLeft(head, " \t\r\n"), []byte("#EXTM3U"))
}

func readPlaylist(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxVideoPlaylist+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxVideoPlaylist {
		return nil, badRequest("播放列表太大")
	}
	return raw, nil
}

func writePlaylist(w http.ResponseWriter, b []byte) error {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, err := w.Write(b)
	return err
}

// rewriteM3U8 把播放列表里的地址（分片行和 URI="…" 属性）按 base 解析成绝对地址，再交给 to 改写。
// 不是 http(s) 的地址（data:、本地路径等）原样删掉，不让播放器去取。
func rewriteM3U8(raw []byte, base string, to func(string) string) []byte {
	b, _ := url.Parse(base)
	abs := func(ref string) (string, bool) {
		ref = strings.TrimSpace(ref)
		ru, err := url.Parse(ref)
		if err != nil {
			return "", false
		}
		if b != nil {
			ru = b.ResolveReference(ru)
		}
		s := ru.String()
		return s, httpURL(s)
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), maxVideoPlaylist)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case strings.HasPrefix(line, "#"):
			line = uriAttr.ReplaceAllStringFunc(line, func(m string) string {
				if u, ok := abs(uriAttr.FindStringSubmatch(m)[1]); ok {
					return `URI="` + to(u) + `"`
				}
				return `URI=""`
			})
		case strings.TrimSpace(line) != "":
			u, ok := abs(line)
			if !ok {
				continue
			}
			line = to(u)
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}
