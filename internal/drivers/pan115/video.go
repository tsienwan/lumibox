package pan115

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// 115 开放平台的转码播放：/open/video/play 返回各清晰度的 m3u8 地址。

type playURL struct {
	URL        string     `json:"url"`
	Height     cnbase.Num `json:"height"`
	Definition cnbase.Num `json:"definition"`
	Title      string     `json:"title"`
}

func (d *Pan115) playURLs(ctx context.Context, f driver.Ref) ([]playURL, error) {
	e, pc, err := d.pickCode(ctx, f)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能播放目录")
	}
	var resp struct {
		List []playURL `json:"video_url"`
	}
	if _, err := d.call(ctx, http.MethodGet, "/open/video/play", url.Values{"pick_code": {pc}}, nil, serverUA, &resp); err != nil {
		return nil, err
	}
	out := resp.List[:0]
	for _, p := range resp.List {
		if p.URL != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

func (p playURL) key() string { return strconv.FormatInt(int64(p.Definition), 10) }

// VideoStreams 列出转码好的清晰度。
func (d *Pan115) VideoStreams(ctx context.Context, f driver.Ref) ([]driver.VideoStream, error) {
	list, err := d.playURLs(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]driver.VideoStream, 0, len(list))
	for _, p := range list {
		out = append(out, driver.VideoStream{Key: p.key(), Label: cnbase.QualityLabel(int(p.Height), p.Title), Height: int(p.Height), HLS: true})
	}
	return out, nil
}

// VideoSource 取某个清晰度的 m3u8 地址；取分片时也带服务器的 User-Agent。
func (d *Pan115) VideoSource(ctx context.Context, f driver.Ref, key string) (*driver.VideoSource, error) {
	list, err := d.playURLs(ctx, f)
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.key() == key {
			return &driver.VideoSource{URL: p.URL, HLS: true, Header: http.Header{"User-Agent": {serverUA}}, Expires: time.Now().Add(15 * time.Minute)}, nil
		}
	}
	return nil, driver.ErrNotFound
}
