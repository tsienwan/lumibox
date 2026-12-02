package cnbase

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"sync"
)

// ctxReader 在每次读取前检查 ctx，让长时间的拷贝能被取消。
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// CtxReader 包装 r，读取时响应 ctx 取消。
func CtxReader(ctx context.Context, r io.Reader) io.Reader { return ctxReader{ctx, r} }

// Spool 是落到临时文件里的上传内容，同时算好了整体和分块的哈希。
// 秒传和需要先报告哈希的网盘（百度、115、123）都要先完整读一遍数据。
type Spool struct {
	f      *os.File
	Size   int64
	MD5    string   // 小写十六进制
	SHA1   string   // 小写十六进制
	Blocks []string // 每 blockSize 字节的 MD5（blockSize 为 0 时为空）
}

// NewSpool 把 r 的内容写进临时文件。size >= 0 时校验读到的长度；blockSize > 0 时同时算分块 MD5。
func NewSpool(ctx context.Context, r io.Reader, size, blockSize int64) (*Spool, error) {
	f, err := os.CreateTemp("", "lumibox-upload-*")
	if err != nil {
		return nil, fmt.Errorf("创建临时文件失败：%w", err)
	}
	s := &Spool{f: f}
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	hm, hs := md5.New(), sha1.New()
	w := io.MultiWriter(f, hm, hs)
	src := CtxReader(ctx, r)
	if blockSize > 0 {
		for {
			bm := md5.New()
			n, err := io.CopyN(io.MultiWriter(w, bm), src, blockSize)
			if n > 0 {
				s.Blocks = append(s.Blocks, hex.EncodeToString(bm.Sum(nil)))
				s.Size += n
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, readErr(ctx, err)
			}
		}
	} else {
		n, err := io.Copy(w, src)
		s.Size = n
		if err != nil {
			return nil, readErr(ctx, err)
		}
	}
	if size >= 0 && s.Size != size {
		return nil, fmt.Errorf("上传的数据不完整：应为 %d 字节，实际 %d 字节", size, s.Size)
	}
	s.MD5 = hex.EncodeToString(hm.Sum(nil))
	s.SHA1 = hex.EncodeToString(hs.Sum(nil))
	ok = true
	return s, nil
}

func readErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Section 返回 [off, off+n) 这一段的读取器（可以重复读取，适合重试）。
func (s *Spool) Section(off, n int64) *io.SectionReader {
	if off+n > s.Size {
		n = s.Size - off
	}
	return io.NewSectionReader(s.f, off, n)
}

// HashRange 计算 [off, off+n) 这一段的哈希，返回小写十六进制。
func (s *Spool) HashRange(h hash.Hash, off, n int64) (string, error) {
	if _, err := io.Copy(h, s.Section(off, n)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadAt 读取一段原始数据。
func (s *Spool) ReadAt(p []byte, off int64) (int, error) { return s.f.ReadAt(p, off) }

// Close 关闭并删除临时文件。
func (s *Spool) Close() error {
	if s == nil || s.f == nil {
		return nil
	}
	name := s.f.Name()
	err := s.f.Close()
	_ = os.Remove(name)
	s.f = nil
	return err
}

// PartCount 返回按 partSize 切分 size 字节需要的分片数；空文件也算 1 片。
func PartCount(size, partSize int64) int {
	if size <= 0 {
		return 1
	}
	return int((size + partSize - 1) / partSize)
}

// RunParts 以不超过 conc 的并发执行 n 个分片任务。任何一个失败时取消其余任务并返回第一个错误。
func RunParts(ctx context.Context, conc, n int, fn func(ctx context.Context, i int) error) error {
	if conc < 1 {
		conc = 1
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, conc)
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	fail := func(err error) {
		once.Do(func() { first = err; cancel() })
	}
	for i := 0; i < n; i++ {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(ctx, i); err != nil {
				fail(err)
			}
		}(i)
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

// StreamParts 从 r 顺序读出各个分片（第 i 片是 [i*partSize, …)），读满一片就交给 fn 上传；
// 同时在途的分片不超过 conc 个，所以内存占用约为 conc*partSize。size 必须已知。
func StreamParts(ctx context.Context, r io.Reader, size, partSize int64, conc int, fn func(ctx context.Context, i int, data []byte) error) error {
	if conc < 1 {
		conc = 1
	}
	n := PartCount(size, partSize)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, conc)
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	fail := func(err error) {
		once.Do(func() { first = err; cancel() })
	}
	src := CtxReader(ctx, r)
	for i := 0; i < n; i++ {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		want := min(partSize, size-int64(i)*partSize)
		buf := make([]byte, want)
		if _, err := io.ReadFull(src, buf); err != nil {
			<-sem
			if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				err = errors.New("上传的数据比声明的大小短")
			}
			fail(readErr(ctx, err))
			break
		}
		wg.Add(1)
		go func(i int, buf []byte) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(ctx, i, buf); err != nil {
				fail(err)
			}
		}(i, buf)
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}
