package aliyunopen

import (
	"context"
	"errors"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// 阿里云盘开放平台的转码播放：openFile/getVideoPreviewPlayInfo 返回各清晰度（LD/SD/HD/FHD/QHD）的 m3u8 地址。

type transcodeTask struct {
	TemplateID     string `json:"template_id"`
	TemplateName   string `json:"template_name"`
	TemplateHeight int    `json:"template_height"`
	Status         string `json:"status"`
	URL            string `json:"url"`
}

// 没给高度时按模板名推断。
var templateHeight = map[string]int{"LD": 360, "SD": 540, "HD": 720, "FHD": 1080, "QHD": 1440}

func (a *Aliyun) transcodes(ctx context.Context, f driver.Ref) ([]transcodeTask, error) {
	e, err := a.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能播放目录")
	}
	var resp struct {
		Info struct {
			Tasks []transcodeTask `json:"live_transcoding_task_list"`
		} `json:"video_preview_play_info"`
	}
	err = a.call(ctx, a.limLink, "/adrive/v1.0/openFile/getVideoPreviewPlayInfo", map[string]any{
		"drive_id": a.driveID, "file_id": e.ID, "category": "live_transcoding", "url_expire_sec": 14400,
	}, &resp)
	if err != nil {
		return nil, err
	}
	out := resp.Info.Tasks[:0]
	for _, t := range resp.Info.Tasks {
		if t.Status == "finished" && t.URL != "" {
			if t.TemplateHeight == 0 {
				t.TemplateHeight = templateHeight[t.TemplateID]
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// VideoStreams 列出转码完成的清晰度。
func (a *Aliyun) VideoStreams(ctx context.Context, f driver.Ref) ([]driver.VideoStream, error) {
	tasks, err := a.transcodes(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]driver.VideoStream, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, driver.VideoStream{Key: t.TemplateID, Label: cnbase.QualityLabel(t.TemplateHeight, t.TemplateID), Height: t.TemplateHeight, HLS: true})
	}
	return out, nil
}

// VideoSource 取某个清晰度的 m3u8 地址。
func (a *Aliyun) VideoSource(ctx context.Context, f driver.Ref, key string) (*driver.VideoSource, error) {
	tasks, err := a.transcodes(ctx, f)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if t.TemplateID == key {
			return &driver.VideoSource{URL: t.URL, HLS: true, Expires: time.Now().Add(4 * time.Hour)}, nil
		}
	}
	return nil, driver.ErrNotFound
}
