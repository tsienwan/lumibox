package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/photo"
	"github.com/tsienwan/lumibox/internal/rescue"
	"github.com/tsienwan/lumibox/internal/share"
)

const (
	peekHead  = 128 << 10 // 开头一次读这么多，JPEG 和多数 PNG、HEIC 这样就够了
	peekBlock = 16 << 10  // 跳到别处时每次至少读这么多
	peekReads = 16        // 一个文件最多读几次
)

var errPeek = errors.New("要读的地方太多")

// peek 把按范围读取变成 io.ReaderAt，给读拍摄信息用：开头一段留着，别处的留最近一段，读的次数有上限。
type peek struct {
	ctx  context.Context
	rr   driver.RangeReader
	size int64
	head []byte
	near []byte
	at   int64 // near 从哪里开始
	left int
}

func (p *peek) fetch(off, n int64) ([]byte, error) {
	if p.left--; p.left < 0 {
		return nil, errPeek
	}
	n = min(n, p.size-off)
	rc, err := p.rr.ReadRange(p.ctx, off, n)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b := make([]byte, n)
	k, err := io.ReadFull(rc, b)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return b[:k], nil
}

func (p *peek) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 || off >= p.size {
		return 0, io.EOF
	}
	if p.head == nil {
		h, err := p.fetch(0, peekHead)
		if err != nil {
			return 0, err
		}
		p.head = h
	}
	want := int64(len(b))
	src, base := p.head, int64(0)
	if off+want > int64(len(p.head)) && off+want <= p.size || off >= int64(len(p.head)) {
		if off < p.at || off+want > p.at+int64(len(p.near)) || p.near == nil {
			near, err := p.fetch(off, max(want, peekBlock))
			if err != nil {
				return 0, err
			}
			p.near, p.at = near, off
		}
		src, base = p.near, p.at
	}
	n := copy(b, src[min(off-base, int64(len(src))):])
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

// readPhoto 读一个文件的拍摄信息。不认识的格式返回 photo.ErrFormat。
// 照片视图在自己开的协程里一批一批地读，一个坏文件让解析崩溃时要在这里兜住，不然整个程序都会退出；
// 也当作认不出，免得每次打开照片视图都再读它，或者连着碰到几个就把别的照片也停了。
func (s *Server) readPhoto(ctx context.Context, g string, size int64) (in *photo.Info, err error) {
	defer func() {
		if errors.Is(err, rescue.ErrBroken) {
			err = photo.ErrFormat
		}
	}()
	defer rescue.Catch("读拍摄信息", &err, "path", g)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rr, _, done, err := s.FS.RangeReaderFor(ctx, g)
	if err != nil {
		return nil, err
	}
	defer done()
	return photo.Read(&peek{ctx: ctx, rr: rr, size: size, left: peekReads}, size)
}

// sendPhoto 回复一个文件的拍摄信息；认不出格式时是空的。gps 为假时不给坐标。
func (s *Server) sendPhoto(w http.ResponseWriter, r *http.Request, g string, gps bool) error {
	it, err := s.FS.Stat(r.Context(), g)
	if err != nil {
		return err
	}
	in := &photo.Info{}
	if !it.IsDir && it.Size > 0 {
		if in, err = s.readPhoto(r.Context(), g, it.Size); errors.Is(err, photo.ErrFormat) {
			in, err = &photo.Info{}, nil
		}
		if err != nil {
			return err
		}
	}
	if !gps {
		in.GPS = nil
	}
	return writeJSON(w, in)
}

// handlePhoto 返回一张照片或一段视频的拍摄信息，权限和下载一样。没登录的访客看不到坐标。
func (s *Server) handlePhoto(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.userPath(u, r.URL.Query().Get("path"), access.Read)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return err
	}
	return s.sendPhoto(w, r, g, !u.IsGuest())
}

// handleSharePhoto 返回分享里一张照片的拍摄信息，从不带坐标：分享的人多半没想到照片里记着在哪里拍的。
func (s *Server) handleSharePhoto(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	sh, err := s.loadShare(r)
	if err != nil {
		return err
	}
	if !s.shareUnlocked(r, sh) {
		return errShareLocked
	}
	if !sh.AllowPreview && !sh.AllowDownload {
		return &apiError{http.StatusForbidden, "forbidden", "这个分享不允许下载"}
	}
	g, err := s.shareResolve(sh, r.URL.Query().Get("path"))
	if err != nil || g == "" {
		return share.ErrNotFound
	}
	return s.sendPhoto(w, r, g, false)
}
