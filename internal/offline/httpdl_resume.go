package offline

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// httpCheckpoint 的文件名和签名均绑定数据库中的随机任务标识。临时目录可能由其他下载工具共享，
// 不信任其中的文件名、进度或版本标识。原始链接（可能带密钥）不写进断点。
type httpCheckpoint struct {
	V         int      `json:"v"`
	Name      string   `json:"name"`
	URL       [32]byte `json:"url_hash"`
	Validator string   `json:"validator"`
	Total     int64    `json:"total"`
	Done      int64    `json:"done"`
	Digest    []byte   `json:"digest"`
}

func (t *httpTask) checkpointName() string {
	return fmt.Sprintf(".http-%x", sha256.Sum256([]byte(t.id)))
}

func (t *httpTask) sign(data []byte) []byte {
	m := hmac.New(sha256.New, []byte(t.id))
	_, _ = m.Write([]byte(t.src.URL))
	_, _ = m.Write([]byte{0})
	_, _ = m.Write(data)
	return m.Sum(nil)
}

// 断点落盘失败不影响本次传输，下次启动时最多退回上个可验证的断点。
func (t *httpTask) saveCheckpoint(done int64, digest hash.Hash) {
	t.cp.Done, t.cp.Digest = done, digest.Sum(nil)
	data, err := json.Marshal(t.cp)
	if err != nil {
		return
	}
	tmp := ".tmp-" + randomID(12)
	f, err := t.dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, err = f.Write(append(t.sign(data), data...))
	if cerr := f.Close(); err != nil || cerr != nil || t.dir.Rename(tmp, t.checkpointName()) != nil {
		_ = t.dir.Remove(tmp)
	}
}

func (t *httpTask) loadCheckpoint() bool {
	f, err := t.openRegular(t.checkpointName(), os.O_RDONLY)
	if err != nil {
		return false
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil || len(buf) <= sha256.Size || !hmac.Equal(buf[:sha256.Size], t.sign(buf[sha256.Size:])) {
		return false
	}
	c := &t.cp
	if json.Unmarshal(buf[sha256.Size:], c) != nil || c.V != 1 || c.Validator == "" ||
		!filepath.IsLocal(c.Name) || filepath.Base(c.Name) != c.Name ||
		c.Done <= 0 || c.Total >= 0 && c.Done >= c.Total || len(c.Digest) != sha256.Size {
		return false
	}
	t.file, t.st.Total, t.st.Done = c.Name, max(c.Total, 0), c.Done
	if t.st.Name == "" {
		t.st.Name = c.Name
	}
	return true
}

func (t *httpTask) discard() error {
	for _, name := range []string{t.file, t.checkpointName()} {
		if name == "" {
			continue
		}
		if err := t.dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	t.file, t.cp = "", httpCheckpoint{}
	return nil
}

// 禁止经链接、管道或其他非普通文件恢复；打开后再核对一次，不能只检查路径。
func (t *httpTask) openRegular(name string, flags int) (*os.File, error) {
	before, err := t.dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errTaskDir
	}
	f, err := t.dir.OpenFile(name, flags, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !singleLink(f, after) {
		f.Close()
		return nil, errTaskDir
	}
	return f, nil
}

// openPartial 只续传已校验的前缀。进程异常中断会多留一截未记入断点的数据，校验后再丢掉它。
func (t *httpTask) openPartial(ctx context.Context) (*os.File, hash.Hash, error) {
	f, err := t.openRegular(t.file, os.O_RDWR)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	digest := sha256.New()
	buf := make([]byte, 128<<10)
	for left := t.cp.Done; left > 0; {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, nil, err
		}
		n, err := f.Read(buf[:min(left, int64(len(buf)))])
		if err != nil {
			f.Close()
			if err == io.EOF {
				return nil, nil, nil
			}
			return nil, nil, err
		}
		_, _ = digest.Write(buf[:n])
		left -= int64(n)
	}
	if !hmac.Equal(digest.Sum(nil), t.cp.Digest) {
		f.Close()
		return nil, nil, nil
	}
	if err := f.Truncate(t.cp.Done); err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, digest, nil
}

// 只用强实体标签或足够早的 Last-Modified。弱标签和同一秒内可能变化的时间都不能用于拼接。
func validator(resp *http.Response) string {
	h := resp.Header
	if enc := h.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return ""
	}
	if tag := h.Get("ETag"); tag != "" {
		if len(tag) < 2 || len(tag) > 1024 || tag[0] != '"' || tag[len(tag)-1] != '"' {
			return ""
		}
		for i := 1; i < len(tag)-1; i++ {
			if tag[i] < 0x21 || tag[i] > 0x7e || tag[i] == '"' {
				return ""
			}
		}
		return tag
	}
	modified, err := http.ParseTime(h.Get("Last-Modified"))
	date, dateErr := http.ParseTime(h.Get("Date"))
	if err == nil && dateErr == nil && date.Sub(modified) >= time.Minute {
		return modified.UTC().Format(http.TimeFormat)
	}
	return ""
}

func (c *httpCheckpoint) matches(resp *http.Response) bool {
	if validator(resp) != c.Validator || sha256.Sum256([]byte(resp.Request.URL.String())) != c.URL {
		return false
	}
	if len(resp.Header.Values("Content-Range")) != 1 {
		return false
	}
	r, ok := strings.CutPrefix(resp.Header.Get("Content-Range"), "bytes ")
	bounds, total, hasTotal := strings.Cut(r, "/")
	size, err := strconv.ParseInt(total, 10, 64)
	if !ok || !hasTotal || err != nil || size <= c.Done || c.Total >= 0 && size != c.Total ||
		bounds != fmt.Sprintf("%d-%d", c.Done, size-1) || resp.ContentLength >= 0 && resp.ContentLength != size-c.Done {
		return false
	}
	c.Total = size
	return true
}

// 对方忽略 Range 或版本改变时可能直接给完整的 200。错误的 206 和无法满足的范围只允许重发一次普通请求。
func (h *HTTP) request(ctx context.Context, t *httpTask, offset int64) (*http.Response, error) {
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.src.URL, nil)
		if err != nil {
			return nil, errHTTPOnly
		}
		req.Header.Set("Accept-Encoding", "identity")
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			req.Header.Set("If-Range", t.cp.Validator)
		}
		resp, err := h.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK && resp.Header.Get("Content-Range") == "" {
			return resp, nil
		}
		if offset > 0 && resp.StatusCode == http.StatusPartialContent && t.cp.matches(resp) {
			return resp, nil
		}
		resp.Body.Close()
		if offset > 0 && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) {
			offset = 0
			continue
		}
		return nil, fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}
}
