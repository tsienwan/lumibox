package baidu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// 百度网盘的转码播放：xpan/file?method=streaming 直接返回 m3u8 文本。
// 非会员第一次请求会返回 133 和要等待的秒数（片头广告时长），等过之后带着 adToken 再请求一次。
// 播放列表和分片都要带“xpanvideo;…”格式的 User-Agent，所以由服务器代取；访问令牌只出现在服务器发出的请求里。

const videoUA = "xpanvideo;lumibox;1.0.0;Linux;1;ts"

// 1080P 只对会员开放，非会员选它会失败。
var streamTypes = []struct {
	key    string
	height int
}{{"M3U8_AUTO_1080", 1080}, {"M3U8_AUTO_720", 720}, {"M3U8_AUTO_480", 480}}

// maxAdWait 是愿意等广告的最长时间；更长时直接报错。
const maxAdWait = 30 * time.Second

// VideoStreams 列出可以请求的清晰度（百度不提供“有哪些清晰度”的查询，按文档固定给出）。
func (b *Baidu) VideoStreams(ctx context.Context, f driver.Ref) ([]driver.VideoStream, error) {
	e, err := b.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能播放目录")
	}
	out := make([]driver.VideoStream, 0, len(streamTypes))
	for _, t := range streamTypes {
		out = append(out, driver.VideoStream{Key: t.key, Label: cnbase.QualityLabel(t.height, t.key), Height: t.height, HLS: true})
	}
	return out, nil
}

// VideoSource 取某个清晰度的 m3u8 文本。
func (b *Baidu) VideoSource(ctx context.Context, f driver.Ref, key string) (*driver.VideoSource, error) {
	ok := false
	for _, t := range streamTypes {
		ok = ok || t.key == key
	}
	if !ok {
		return nil, driver.ErrNotFound
	}
	e, err := b.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能播放目录")
	}
	q := url.Values{"method": {"streaming"}, "path": {b.abs(f.Path)}, "type": {key}}
	raw, ad, err := b.streaming(ctx, q)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		wait := time.Duration(ad.LTime) * time.Second
		if wait > maxAdWait {
			return nil, fmt.Errorf("百度网盘要求先等 %d 秒才能播放转码视频", ad.LTime)
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		q.Set("adToken", ad.AdToken)
		if raw, _, err = b.streaming(ctx, q); err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, errors.New("百度网盘没有返回播放列表")
		}
	}
	return &driver.VideoSource{Playlist: raw, HLS: true, Header: http.Header{"User-Agent": {videoUA}}, Expires: time.Now().Add(30 * time.Minute)}, nil
}

type adInfo struct {
	Errno   int    `json:"errno"`
	Errmsg  string `json:"errmsg"`
	AdTime  int    `json:"adTime"`
	AdToken string `json:"adToken"`
	LTime   int    `json:"ltime"`
}

// streaming 请求一次播放列表。成功时返回 m3u8 文本；需要先等广告时返回 nil 和等待信息。
func (b *Baidu) streaming(ctx context.Context, q url.Values) ([]byte, adInfo, error) {
	qq := url.Values{}
	for k, v := range q {
		qq[k] = v
	}
	qq.Set("access_token", b.token())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.api+"/rest/2.0/xpan/file?"+qq.Encode(), nil)
	if err != nil {
		return nil, adInfo{}, err
	}
	req.Header.Set("User-Agent", videoUA)
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, adInfo{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, adInfo{}, err
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("#EXTM3U")) {
		return data, adInfo{}, nil
	}
	var ad adInfo
	if json.Unmarshal(data, &ad) != nil {
		return nil, adInfo{}, fmt.Errorf("百度网盘的响应格式不对（%d）", resp.StatusCode)
	}
	if ad.Errno == 133 && ad.AdToken != "" {
		return nil, ad, nil
	}
	if ad.Errno == 0 {
		return nil, adInfo{}, errors.New("百度网盘没有返回播放列表")
	}
	msg := strings.TrimSpace(ad.Errmsg)
	return nil, adInfo{}, mapErrno(ad.Errno, msg)
}
