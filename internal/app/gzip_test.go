package app

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"
)

// 列目录、照片视图、搜索、分享里的列表，内容多的时候要压缩：手机网络上几千项的列表能省下七八成的等待。
// 登录、令牌这类回复不压，免得从压缩后的长度猜出内容。
func TestListRepliesCompressed(t *testing.T) {
	g := newGW(t)
	for i := range 120 {
		g.put("/甲", fmt.Sprintf("IMG_%04d.jpg", i), "x")
		g.idx.Upsert(fmt.Sprintf("/甲/IMG_%04d.jpg", i), false, 1, time.Unix(1700000000, 0))
	}
	g.put("/乙", "一个.txt", "x")
	c := g.login("admin")
	c.c.Transport = &http.Transport{DisableCompression: true} // 不让 Go 自己加 Accept-Encoding、自己解开
	get := func(p string, h map[string]string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("GET", g.ts.URL+p, nil)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := c.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s：%d %v %.200s", p, resp.StatusCode, err, b)
		}
		return resp, b
	}
	code, sh := c.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲"}, "allow_download": true, "allow_preview": true})
	if code != 200 {
		t.Fatalf("建分享失败：%d %v", code, sh)
	}
	g.photos(c, "/甲", "")
	dir := url.QueryEscape("/甲")
	// 签名里带着到秒的有效期，两次请求可能差一秒，比较时去掉。
	parse := func(b []byte) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("不是 JSON：%v %.100q", err, b)
		}
		for _, k := range []string{"items", "hits"} {
			l, _ := out[k].([]any)
			for _, x := range l {
				if m, ok := x.(map[string]any); ok {
					delete(m, "sign")
				}
			}
		}
		return out
	}
	for name, p := range map[string]string{
		"列目录": "/api/v1/fs/list?path=" + dir, "照片视图": "/api/v1/fs/photos?path=" + dir,
		"搜索": "/api/v1/fs/search?scope=/&q=IMG_0", "分享": "/api/v1/s/" + sh["id"].(string) + "/list?path=" + dir,
	} {
		plain, want := get(p, nil)
		if e := plain.Header.Get("Content-Encoding"); e != "" || plain.Header.Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s：没说支持压缩时应该给原文：%q，Vary %q", name, e, plain.Header.Get("Vary"))
		}
		resp, z := get(p, map[string]string{"Accept-Encoding": "gzip, deflate, br", "Sec-Fetch-Site": "same-origin"})
		h := resp.Header
		if h.Get("Content-Encoding") != "gzip" {
			t.Errorf("%s：%d 字节没有压缩", name, len(want))
			continue
		}
		if h.Get("Vary") != "Accept-Encoding" || h.Get("Cache-Control") != "no-store" || h.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Errorf("%s：响应头不对：%v", name, h)
		}
		zr, err := gzip.NewReader(bytes.NewReader(z))
		if err != nil {
			t.Fatal(name, err)
		}
		got, err := io.ReadAll(zr)
		if err != nil || !reflect.DeepEqual(parse(got), parse(want)) {
			t.Errorf("%s：解开之后和不压缩的不一样：%v", name, err)
		}
		if len(z) > len(want)/2 {
			t.Errorf("%s：%d 字节只压到 %d", name, len(want), len(z))
		}
		// 别的网站把人带到这个地址上时带着登录身份，这时不压：压缩后的长度可能被用来猜列表里的签名。
		if resp, _ := get(p, map[string]string{"Accept-Encoding": "gzip", "Sec-Fetch-Site": "cross-site"}); resp.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s：别的网站发起的请求不该压缩", name)
		}
	}
	for name, p := range map[string]string{"内容少的目录": "/api/v1/fs/list?path=" + url.QueryEscape("/乙"), "自己的账号": "/api/v1/me", "令牌列表": "/api/v1/me/mcp-tokens", "启动信息": "/api/v1/boot"} {
		if resp, _ := get(p, map[string]string{"Accept-Encoding": "gzip"}); resp.Header.Get("Content-Encoding") != "" {
			t.Errorf("%s 不该压缩", name)
		}
	}
}
