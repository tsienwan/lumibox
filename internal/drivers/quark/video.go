package quark

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// 夸克网盘的转码播放：file/v2/play 返回各清晰度（low/normal/high/super/2k/4k）的播放地址。
// 播放地址和分片都要带 Cookie、Referer 和 User-Agent，所以由服务器代取。

type playVideo struct {
	Resolution string `json:"resolution"`
	Info       struct {
		URL    string `json:"url"`
		Height int    `json:"height"`
		Width  int    `json:"width"`
		Format string `json:"format"`
	} `json:"video_info"`
}

// 网页版的叫法；没给高度时用它推断。
var resolutionHeight = map[string]int{"low": 360, "normal": 480, "high": 720, "super": 1080, "2k": 1440, "4k": 2160}

func (d *Quark) plays(ctx context.Context, f driver.Ref) ([]playVideo, error) {
	e, err := d.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能播放目录")
	}
	var resp struct {
		Data struct {
			List []playVideo `json:"video_list"`
		} `json:"data"`
	}
	err = d.call(ctx, http.MethodPost, "/file/v2/play", nil, map[string]any{
		"fid": e.ID, "resolutions": "low,normal,high,super,2k,4k", "supports": "fmp4,m3u8",
	}, &resp)
	if err != nil {
		return nil, err
	}
	out := resp.Data.List[:0]
	for _, v := range resp.Data.List {
		if v.Info.URL != "" {
			if v.Info.Height == 0 {
				v.Info.Height = resolutionHeight[v.Resolution]
			}
			out = append(out, v)
		}
	}
	return out, nil
}

// VideoStreams 列出转码好的清晰度。
func (d *Quark) VideoStreams(ctx context.Context, f driver.Ref) ([]driver.VideoStream, error) {
	list, err := d.plays(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]driver.VideoStream, 0, len(list))
	for _, v := range list {
		out = append(out, driver.VideoStream{Key: v.Resolution, Label: cnbase.QualityLabel(v.Info.Height, v.Resolution), Height: v.Info.Height, HLS: v.Info.Format != "mp4"})
	}
	return out, nil
}

// VideoSource 取某个清晰度的播放地址和必须带的请求头。
func (d *Quark) VideoSource(ctx context.Context, f driver.Ref, key string) (*driver.VideoSource, error) {
	list, err := d.plays(ctx, f)
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		if v.Resolution == key {
			h := http.Header{}
			h.Set("Cookie", d.getCookie())
			h.Set("Referer", referer)
			h.Set("User-Agent", userAgent)
			// 返回的多是 m3u8；个别是整段 mp4。
			hls := v.Info.Format != "mp4"
			return &driver.VideoSource{URL: v.Info.URL, Header: h, HLS: hls, Expires: time.Now().Add(10 * time.Minute)}, nil
		}
	}
	return nil, driver.ErrNotFound
}
