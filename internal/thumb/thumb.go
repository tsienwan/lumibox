// Package thumb 生成和缓存图片缩略图。
//
// 网格视图和看图的缩略条只需要一两百像素的小图，直接加载原图又慢又费流量（手机照片一张就几 MB）。
// 这里把原图解码、按 EXIF 方向转正、缩到长边 Size 像素、编码成 JPEG，存进数据目录下的缓存，
// 以后同一个文件（路径、大小、修改时间都没变）直接读缓存。
//
// 生成很吃 CPU 和内存，所以同时生成的数量有上限，解码要占的内存也有上限（见 imgload），
// 同一个文件同时被要几次时只生成一次，生成失败的文件在一段时间内不再重试。缓存超过上限时删掉最久没用过的。
package thumb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/sync/singleflight"

	"github.com/tsienwan/lumibox/internal/imgload"
	"github.com/tsienwan/lumibox/internal/rescue"
)

const (
	// Size 是缩略图长边的像素数（网格里的格子按两倍像素密度显示也够清楚）。
	Size = 320
	// MaxSource 是能生成缩略图的原图大小上限，更大的直接显示图标。
	MaxSource = 50 << 20
	// maxPixels 是原图像素数上限：防止一张很小的文件声称自己有几亿像素，解码时把内存吃光。
	maxPixels = 40_000_000
	// version 变了，旧缓存就全部作废（换了缩放算法、尺寸或质量时加一）。
	version = 1
	quality = 82
	// failTTL 内同一个文件生成失败过就不再重试。
	failTTL = 10 * time.Minute
	// genTimeout 是生成一张缩略图（含读取原图）的最长时间。
	genTimeout = 60 * time.Second
)

// ErrUnsupported 表示这个文件不能生成缩略图（格式不认识、太大、损坏）。
var ErrUnsupported = errors.New("这个文件不能生成缩略图")

// exts 是能生成缩略图的扩展名。
var exts = map[string]bool{".jpg": true, ".jpeg": true, ".jfif": true, ".png": true, ".gif": true, ".webp": true, ".bmp": true}

// Supported 判断文件名和大小能不能生成缩略图。
func Supported(name string, size int64) bool {
	return size > 0 && size <= MaxSource && exts[strings.ToLower(filepath.Ext(name))]
}

// Source 取原图。
type Source func(ctx context.Context) (io.ReadCloser, error)

// Store 是缩略图缓存。
type Store struct {
	dir      string
	maxBytes int64
	sem      chan struct{}
	group    singleflight.Group

	mu     sync.Mutex
	failed map[string]time.Time
	// want 记着每张正在排队或生成的缩略图还有几个请求在等：都走了（比如页面快速滚过去了）就放弃，
	// 免得已经看不到的图占着名额，挡住眼前要看的。
	want   map[string]*interest
	writes int
	prune  bool
}

// New 在 dir 下建缓存，总大小超过 maxBytes 时清理。
func New(dir string, maxBytes int64) *Store {
	n := runtime.NumCPU()
	if n > 4 {
		n = 4
	}
	if n < 2 {
		n = 2
	}
	return &Store{dir: dir, maxBytes: maxBytes, sem: make(chan struct{}, n), failed: map[string]time.Time{}, want: map[string]*interest{}}
}

type interest struct {
	n      int
	ctx    context.Context
	cancel context.CancelFunc
}

// join 登记一个等待者，返回这张图的生成要跟随的 ctx 和离开时要调用的函数。
func (s *Store) join(key string) (context.Context, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.want[key]
	if in == nil {
		ctx, cancel := context.WithTimeout(context.Background(), genTimeout)
		in = &interest{ctx: ctx, cancel: cancel}
		s.want[key] = in
	}
	in.n++
	return in.ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		in.n--
		if in.n == 0 {
			in.cancel()
			if s.want[key] == in {
				delete(s.want, key)
			}
		}
	}
}

// Key 由文件的全局路径、大小和修改时间算出缓存的键：文件改了，键就变了。
func Key(path string, size int64, mtime time.Time) string {
	h := sha256.Sum256([]byte(strconv.Itoa(version) + "\n" + path + "\n" + strconv.FormatInt(size, 10) + "\n" + strconv.FormatInt(mtime.UnixNano(), 10)))
	return hex.EncodeToString(h[:])
}

func (s *Store) file(key string) string { return filepath.Join(s.dir, key[:2], key+".jpg") }

// Get 返回缩略图的 JPEG 数据：有缓存就读缓存，没有就从 src 生成。
// ctx 结束时立即返回；还有别的请求在等同一张图时，生成照常做完，否则放弃。
func (s *Store) Get(ctx context.Context, key string, src Source) ([]byte, error) {
	// 刚好碰上同一张图上一轮被放弃（等的人都走了）时，会拿到它的取消错误；自己还在等就再来一次。
	for i := 0; ; i++ {
		b, err := s.get(ctx, key, src)
		if i < 2 && ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			continue
		}
		return b, err
	}
}

func (s *Store) get(ctx context.Context, key string, src Source) ([]byte, error) {
	if b, err := s.read(key); err == nil {
		return b, nil
	}
	s.mu.Lock()
	if t, ok := s.failed[key]; ok && time.Since(t) < failTTL {
		s.mu.Unlock()
		return nil, ErrUnsupported
	}
	s.mu.Unlock()
	gctx, leave := s.join(key)
	defer leave()
	ch := s.group.DoChan(key, func() (any, error) {
		// 不跟着某一个请求的 ctx 走：一个请求取消了，别的请求可能还在等同一张图；所有等待者都走了才放弃。
		select {
		case s.sem <- struct{}{}:
		case <-gctx.Done():
			return nil, gctx.Err()
		}
		defer func() { <-s.sem }()
		if gctx.Err() != nil {
			return nil, gctx.Err()
		}
		b, err := s.generate(gctx, src)
		if errors.Is(err, rescue.ErrBroken) {
			err = fmt.Errorf("%w：%w", ErrUnsupported, err)
		}
		if err != nil {
			if errors.Is(err, ErrUnsupported) {
				s.mu.Lock()
				s.failed[key] = time.Now()
				if len(s.failed) > 10000 {
					for k, t := range s.failed {
						if time.Since(t) >= failTTL {
							delete(s.failed, k)
						}
					}
				}
				s.mu.Unlock()
			}
			return nil, err
		}
		s.write(key, b)
		return b, nil
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.([]byte), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Store) read(key string) ([]byte, error) {
	f := s.file(key)
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, err
	}
	// 记下最近用过的时间，清理时先删最久没用的；一天最多改一次，免得每次读都写磁盘。
	if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > 24*time.Hour {
		now := time.Now()
		os.Chtimes(f, now, now)
	}
	return b, nil
}

func (s *Store) write(key string, b []byte) {
	f := s.file(key)
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(f), ".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), f) != nil {
		os.Remove(tmp.Name())
		return
	}
	s.mu.Lock()
	s.writes++
	run := s.writes%200 == 0 && !s.prune
	if run {
		s.prune = true
	}
	s.mu.Unlock()
	if run {
		go func() {
			s.Prune()
			s.mu.Lock()
			s.prune = false
			s.mu.Unlock()
		}()
	}
}

// Prune 在缓存超过上限时删掉最久没用过的缩略图，删到上限的八成。
func (s *Store) Prune() {
	type ent struct {
		path string
		size int64
		t    time.Time
	}
	var all []ent
	var total int64
	filepath.WalkDir(s.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		// 中途退出留下的临时文件，放了一小时以上就删掉。
		if strings.HasPrefix(d.Name(), ".tmp-") {
			if time.Since(info.ModTime()) > time.Hour {
				os.Remove(p)
			}
			return nil
		}
		all = append(all, ent{p, info.Size(), info.ModTime()})
		total += info.Size()
		return nil
	})
	if total <= s.maxBytes {
		return
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
	target := s.maxBytes * 8 / 10
	for _, e := range all {
		if total <= target {
			break
		}
		if os.Remove(e.path) == nil {
			total -= e.size
		}
	}
}

// generate 读原图、转正、缩小、编码。它在 singleflight 自己开的协程里运行，崩溃要在这里兜住，不然整个程序都会退出。
func (s *Store) generate(ctx context.Context, src Source) (b []byte, err error) {
	defer rescue.Catch("生成缩略图", &err)
	rc, err := src(ctx)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, MaxSource+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSource {
		return nil, ErrUnsupported
	}
	return Make(ctx, raw)
}

// Make 把一张图的原始字节做成缩略图。排队等内存时 ctx 结束的，返回它的错误，不算这个文件不能生成。
func Make(ctx context.Context, raw []byte) ([]byte, error) {
	img, done, err := imgload.Decode(ctx, raw, maxPixels, 0)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, rescue.ErrBroken) {
			return nil, err
		}
		return nil, ErrUnsupported
	}
	defer done()
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	tw, th := w, h
	if w > Size || h > Size {
		if w >= h {
			tw, th = Size, max(1, h*Size/w)
		} else {
			tw, th = max(1, w*Size/h), Size
		}
	}
	// 比目标大两倍以上时，先块平均缩到目标的两倍左右，再精细缩放。
	var base image.Image = img
	if f := min(w/(2*tw), h/(2*th)); f >= 2 {
		base = shrink(img, f)
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	// 透明的地方铺白底（JPEG 没有透明通道，不铺的话会变成黑色）。
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), base, base.Bounds(), draw.Over, nil)
	out := orient(dst, jpegOrientation(raw))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
