package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/rescue"
	"github.com/tsienwan/lumibox/internal/thumb"
)

// thumbCacheBytes 是缩略图缓存的总大小上限：一张缩略图十几 KB，大约能放三万多张。
const thumbCacheBytes = 512 << 20

var errNoThumb = &apiError{http.StatusUnsupportedMediaType, "unsupported", "这个文件没有缩略图"}

func (s *Server) thumbStore() *thumb.Store {
	s.thumbOnce.Do(func() {
		dir := s.cfg.DataDir
		if dir == "" {
			dir = os.TempDir()
		}
		s.thumbs = thumb.New(filepath.Join(dir, "cache", "thumbs"), thumbCacheBytes)
	})
	return s.thumbs
}

// handleThumb 返回图片的缩略图（JPEG）。权限和下载一样：能读这个文件、目录密码已解锁，才给缩略图。
// 地址里带着文件的大小和修改时间（v 参数），内容不会变，浏览器可以放心长期缓存。
func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ru, g, signed, err := s.requester(r, u, "/"+r.PathValue("path"))
	if err != nil {
		return err
	}
	if err := s.Access.Decide(ru, g, access.Read); err != nil {
		return err
	}
	if !signed {
		if err := s.checkPassword(r, ru, path.Dir(g)); err != nil {
			return err
		}
	}
	return s.serveThumb(w, s.carry(r, ru, g), g)
}

// serveThumb 发出全局路径 g 的缩略图；调用方已经判定过能读，r 要先标上来历（见 carry）。
func (s *Server) serveThumb(w http.ResponseWriter, r *http.Request, g string) error {
	it, err := s.FS.Stat(r.Context(), g)
	if err != nil {
		return err
	}
	// 网盘自己给了缩略图的，从它那里取（又小又快）；否则从原图生成，只认常见的图片格式。
	src := func(ctx context.Context) (io.ReadCloser, error) {
		ctx = flow.Copy(ctx, r.Context()) // 几个人等同一张图时，算在先来的那个人头上
		if it.Thumb != "" {
			if rc, err := s.FS.HTTPRangeReader(g, it.Thumb, nil).ReadRange(ctx, 0, -1); err == nil && rc != nil {
				return rc, nil
			}
			// 网盘的缩略图取不到时，只有常见图片才退回原图（视频这类不能去读整个原文件）。
			if !thumb.Supported(it.Name, it.Size) {
				return nil, thumb.ErrUnsupported
			}
		}
		rr, _, done, err := s.FS.RangeReaderFor(ctx, g)
		if err != nil {
			return nil, err
		}
		rc, err := rr.ReadRange(ctx, 0, -1)
		if err != nil || rc == nil {
			done()
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		return closeBoth{rc, done}, nil
	}
	if it.IsDir || (it.Thumb == "" && !thumb.Supported(it.Name, it.Size)) {
		return errNoThumb
	}
	key := thumb.Key(g, it.Size, it.ModTime)
	etag := `"` + key[:32] + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	b, err := s.thumbStore().Get(r.Context(), key, src)
	if err != nil {
		if errors.Is(err, rescue.ErrBroken) {
			s.Log.Error("这个文件让生成缩略图的程序崩溃了", "path", g)
		}
		if errors.Is(err, thumb.ErrUnsupported) {
			return errNoThumb
		}
		if r.Context().Err() != nil {
			return nil
		}
		s.Log.Debug("生成缩略图失败", "path", g, "err", err)
		return errNoThumb
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Content-Length", strconv.Itoa(len(b)))
	h.Set("ETag", etag)
	h.Set("Cache-Control", "private, max-age="+strconv.Itoa(int((30*24*time.Hour)/time.Second)))
	h.Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		return nil
	}
	_, err = s.FS.Flow.Writer(r.Context(), w).Write(b)
	return err
}

// closeBoth 关闭读取流时顺带释放底层连接。
type closeBoth struct {
	io.ReadCloser
	done func()
}

func (c closeBoth) Close() error {
	err := c.ReadCloser.Close()
	c.done()
	return err
}
