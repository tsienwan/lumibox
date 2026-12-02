package pan115

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// 115 的上传走阿里云 OSS：网盘给一组临时凭据（STS），由客户端直接写进 OSS，完成时 OSS 回调网盘登记文件。
// 这里只实现用到的几个 OSS 请求，签名用 OSS 的 V1 算法（HMAC-SHA1）。

type ossCred struct {
	Endpoint string `json:"endpoint"`
	AK       string `json:"AccessKeyId"`
	SK       string `json:"AccessKeySecret"`
	Token    string `json:"SecurityToken"`
}

type ossClient struct {
	http    *http.Client
	bucket  string
	object  string
	refresh func(ctx context.Context) (ossCred, error) // 临时凭据过期时换新

	mu   sync.Mutex
	cred ossCred
}

type ossError struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

// objectURL 返回对象的地址。端点是 IP（例如测试用的本地服务）时用路径风格，否则用虚拟主机风格。
func (o *ossClient) objectURL(c ossCred, sub string) (string, error) {
	ep := c.Endpoint
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("网盘返回的上传地址不对")
	}
	segs := strings.Split(o.object, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	key := strings.Join(segs, "/")
	host := u.Hostname()
	var s string
	if net.ParseIP(host) != nil {
		s = u.Scheme + "://" + u.Host + "/" + o.bucket + "/" + key
	} else {
		s = u.Scheme + "://" + o.bucket + "." + u.Host + "/" + key
	}
	if sub != "" {
		s += "?" + sub
	}
	return s, nil
}

// do 发出一个签名过的 OSS 请求。sub 是子资源（例如 uploads、partNumber=1&uploadId=…），已按字母序排列。
// 临时凭据过期时换新后重试一次。
func (o *ossClient) do(ctx context.Context, method, sub, ctype string, hdr map[string]string, body []byte, rd func() io.Reader, length int64) (int, http.Header, []byte, error) {
	for attempt := 0; ; attempt++ {
		o.mu.Lock()
		c := o.cred
		o.mu.Unlock()
		u, err := o.objectURL(c, sub)
		if err != nil {
			return 0, nil, nil, cnbase.Permanent(err)
		}
		var r io.Reader
		switch {
		case body != nil:
			r, length = bytes.NewReader(body), int64(len(body))
		case rd != nil:
			r = rd()
		}
		req, err := http.NewRequestWithContext(ctx, method, u, r)
		if err != nil {
			return 0, nil, nil, cnbase.Permanent(err)
		}
		if r != nil {
			req.ContentLength = length
		}
		date := time.Now().UTC().Format(http.TimeFormat)
		req.Header.Set("Date", date)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		oss := map[string]string{}
		for k, v := range hdr {
			oss[strings.ToLower(k)] = v
		}
		if c.Token != "" {
			oss["x-oss-security-token"] = c.Token
		}
		keys := make([]string, 0, len(oss))
		for k, v := range oss {
			req.Header.Set(k, v)
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var canon strings.Builder
		for _, k := range keys {
			canon.WriteString(k + ":" + oss[k] + "\n")
		}
		res := "/" + o.bucket + "/" + o.object
		if sub != "" {
			res += "?" + sub
		}
		sts := method + "\n\n" + ctype + "\n" + date + "\n" + canon.String() + res
		mac := hmac.New(sha1.New, []byte(c.SK))
		mac.Write([]byte(sts))
		req.Header.Set("Authorization", "OSS "+c.AK+":"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		status, h, data, err := cnbase.Do(o.http, req)
		if err != nil {
			return 0, nil, nil, err
		}
		if status >= 200 && status < 300 {
			return status, h, data, nil
		}
		var e ossError
		_ = xml.Unmarshal(data, &e)
		if e.Code == "SecurityTokenExpired" && attempt == 0 && o.refresh != nil {
			nc, err := o.refresh(ctx)
			if err != nil {
				return 0, nil, nil, cnbase.Permanent(err)
			}
			o.mu.Lock()
			o.cred = nc
			o.mu.Unlock()
			continue
		}
		apiErr := &cnbase.APIError{Code: e.Code, Msg: e.Message}
		if apiErr.Code == "" {
			apiErr.Code = strconv.Itoa(status)
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return status, h, data, apiErr
		}
		return status, h, data, cnbase.Permanent(apiErr)
	}
}

func callbackHeaders(cb callback) map[string]string {
	return map[string]string{
		"x-oss-callback":     base64.StdEncoding.EncodeToString([]byte(cb.Callback)),
		"x-oss-callback-var": base64.StdEncoding.EncodeToString([]byte(cb.CallbackVar)),
	}
}

// putObject 一次写入整个对象，完成后 OSS 回调网盘；返回回调的响应体。
func (o *ossClient) putObject(ctx context.Context, rd func() io.Reader, size int64, cb callback) ([]byte, error) {
	var out []byte
	err := cnbase.Retry(ctx, 3, func() error {
		status, _, data, err := o.do(ctx, http.MethodPut, "", "", callbackHeaders(cb), nil, rd, size)
		if err != nil {
			return err
		}
		if status == 203 {
			return cnbase.Permanent(fmt.Errorf("网盘没有确认上传结果"))
		}
		out = data
		return nil
	})
	return out, err
}

type completePart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

// multipart 分片上传：初始化、并发上传各片、完成（带回调）。
func (o *ossClient) multipart(ctx context.Context, conc int, size, partSize int64, section func(off, n int64) io.Reader, cb callback) ([]byte, error) {
	var uploadID string
	err := cnbase.Retry(ctx, 3, func() error {
		_, _, data, err := o.do(ctx, http.MethodPost, "uploads", "", nil, []byte{}, nil, 0)
		if err != nil {
			return err
		}
		var r struct {
			UploadID string `xml:"UploadId"`
		}
		if err := xml.Unmarshal(data, &r); err != nil || r.UploadID == "" {
			return cnbase.Permanent(fmt.Errorf("初始化分片上传失败"))
		}
		uploadID = r.UploadID
		return nil
	})
	if err != nil {
		return nil, err
	}
	n := cnbase.PartCount(size, partSize)
	parts := make([]completePart, n)
	err = cnbase.RunParts(ctx, conc, n, func(ctx context.Context, i int) error {
		off := int64(i) * partSize
		ln := min(partSize, size-off)
		sub := "partNumber=" + strconv.Itoa(i+1) + "&uploadId=" + uploadID
		return cnbase.Retry(ctx, 3, func() error {
			_, h, _, err := o.do(ctx, http.MethodPut, sub, "", nil, nil, func() io.Reader { return section(off, ln) }, ln)
			if err != nil {
				return err
			}
			parts[i] = completePart{PartNumber: i + 1, ETag: h.Get("ETag")}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	body, _ := xml.Marshal(struct {
		XMLName xml.Name       `xml:"CompleteMultipartUpload"`
		Parts   []completePart `xml:"Part"`
	}{Parts: parts})
	var out []byte
	err = cnbase.Retry(ctx, 3, func() error {
		status, _, data, err := o.do(ctx, http.MethodPost, "uploadId="+uploadID, "application/xml", callbackHeaders(cb), body, nil, 0)
		if err != nil {
			return err
		}
		if status == 203 {
			return cnbase.Permanent(fmt.Errorf("网盘没有确认上传结果"))
		}
		out = data
		return nil
	})
	return out, err
}
