package cloud

import (
	"bufio"
	"context"
	"errors"
	"io"
	"path"
	"strings"
)

// Chunk 是分片上传里的一块。Data 可以重放，单块失败时 Client 会按退避重试它。
type Chunk struct {
	Data   []byte
	Offset int64
	// Total 是文件总大小；大小未知时，只有最后一块的 Total 有值，之前都是 -1。
	Total int64
	Last  bool
}

// ChunkOptions 是分片上传的参数。
type ChunkOptions struct {
	ChunkSize int64
	Size      int64 // 文件大小，未知时 -1
	// Send 上传一块。分片按顺序一块一块地发：几家网盘的上传会话都要求按偏移顺序写入，
	// 因此并发固定为 1，不会超过 Env.Limits().UploadConcurrency。
	Send func(ctx context.Context, c Chunk) error
	// Progress 在每块成功后报告已上传的字节数（可以为空）。
	Progress func(done int64)
}

// ErrShortUpload 表示上传的数据比声明的大小短。
var ErrShortUpload = errors.New("上传的数据比声明的大小短，可能是连接中断了")

// UploadChunks 从 r 按块读取并依次调用 Send，返回上传的总字节数。r 至少会被读到 Size 字节（大小已知时）或读到结束。
func UploadChunks(ctx context.Context, r io.Reader, o ChunkOptions) (int64, error) {
	if o.ChunkSize <= 0 {
		return 0, errors.New("分片大小不合法")
	}
	br := bufio.NewReaderSize(ContextReader(ctx, r), 64<<10)
	buf := make([]byte, o.ChunkSize)
	var off int64
	for {
		want := o.ChunkSize
		if o.Size >= 0 && o.Size-off < want {
			want = o.Size - off
		}
		n, err := io.ReadFull(br, buf[:want])
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return off, err
		}
		if ctx.Err() != nil {
			return off, ctx.Err()
		}
		c := Chunk{Data: buf[:n], Offset: off, Total: -1}
		if o.Size >= 0 {
			if int64(n) < want {
				return off, ErrShortUpload
			}
			c.Total = o.Size
			c.Last = off+int64(n) >= o.Size
		} else {
			// 大小未知：再看一个字节，读不到就是最后一块。
			if int64(n) < want {
				c.Last = true
			} else if _, perr := br.Peek(1); perr == io.EOF {
				c.Last = true
			} else if perr != nil {
				return off, perr
			}
			if c.Last {
				c.Total = off + int64(n)
			}
		}
		if err := o.Send(ctx, c); err != nil {
			return off, err
		}
		off += int64(n)
		if o.Progress != nil {
			o.Progress(off)
		}
		if c.Last {
			return off, nil
		}
	}
}

// ReadSmall 读取最多 limit 字节。整个文件不超过 limit 时返回 (数据, true)；否则返回已读的前缀和 false，
// 调用方可以用 io.MultiReader(bytes.NewReader(前缀), r) 接着读。
func ReadSmall(ctx context.Context, r io.Reader, size, limit int64) ([]byte, bool, error) {
	if size > limit {
		return nil, false, nil
	}
	want := limit + 1
	if size >= 0 {
		want = size
	}
	buf := make([]byte, want)
	n, err := io.ReadFull(ContextReader(ctx, r), buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, false, err
	}
	if size >= 0 {
		if int64(n) < size {
			return nil, false, ErrShortUpload
		}
		return buf[:n], true, nil
	}
	if int64(n) <= limit {
		return buf[:n], true, nil
	}
	return buf[:n], false, nil
}

// ContextReader 在每次读之前检查取消；读到结尾时再看一次，这时已经取消了的，读到的可能只是半截内容，不能当成读完了：
// 一个请求就传完的（见 Request.Stream），发出去就盖掉旧文件了。
func ContextReader(ctx context.Context, r io.Reader) io.Reader {
	return ctxReader{ctx, r}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	if err == io.EOF && c.ctx.Err() != nil {
		err = c.ctx.Err()
	}
	return n, err
}

// ---- 名字和路径 ----

// ValidName 校验文件名：不能为空、不能是 . 或 ..、不能含路径分隔符和控制字符。
func ValidName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) {
		return errors.New("名字不合法")
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return errors.New("名字不合法")
		}
	}
	return nil
}

// CleanPath 把任意路径规范成以 / 开头、不含 .. 的形式；.. 最多回到 /。
func CleanPath(p string) string {
	return path.Clean("/" + strings.ReplaceAll(p, `\`, "/"))
}

// Join 把存储内路径拼到根路径下。root 和结果都以 / 开头。
func Join(root, p string) string {
	return path.Join(CleanPath(root), CleanPath(p))
}

// 不能对存储的根目录做的操作。
var (
	ErrRemoveRoot = errors.New("不能删除存储的根目录")
	ErrMoveRoot   = errors.New("不能移动存储的根目录")
	ErrRenameRoot = errors.New("不能重命名存储的根目录")
)
