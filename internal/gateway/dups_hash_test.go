package gateway

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/store"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// memDrive 是测试用的存储：文件在内存里，打开时报告的大小可以和实际的不一样。
type memDrive struct{}

type memFile struct {
	data []byte
	says int64 // 打开时报告的大小，-1 表示不知道
}

var memFiles = map[string]memFile{}

func init() {
	driver.Register(driver.Info{Slug: "test-mem", Name: "测试存储", Config: struct{}{}, New: func() driver.Driver { return memDrive{} }})
}

func (memDrive) Init(context.Context, driver.Env) error { return nil }
func (memDrive) Close() error                           { return nil }
func (memDrive) List(context.Context, driver.Ref) (out []driver.Entry, err error) {
	for n, f := range memFiles {
		out = append(out, driver.Entry{Name: n, Size: int64(len(f.data))})
	}
	return out, nil
}
func (memDrive) Open(_ context.Context, r driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	f, ok := memFiles[path.Base(r.Path)]
	if !ok {
		return nil, driver.ErrNotFound
	}
	return &driver.Link{Size: f.says, Reader: driver.RangeReaderFunc(func(_ context.Context, off, n int64) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(f.data[off:])), nil
	})}, nil
}

func newMemServer(t testing.TB) *Server {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, p, auto, err := secrets.LoadOrCreateKey("", dir)
	if err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.New(db, key, p, auto)
	if err != nil {
		t.Fatal(err)
	}
	fs := vfs.New(db, sec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if v, err := fs.CreateStorage(t.Context(), vfs.StorageInput{MountPath: "/内存", Driver: "test-mem", Config: map[string]any{}}); err != nil || v.Status != vfs.StatusOK {
		t.Fatalf("添加存储失败：%v %s", err, v.Error)
	}
	return &Server{Deps: Deps{FS: fs}}
}

// 各种大小（包括存储说不出大小的）算出来的校验值都要对。
func TestHashFileSizes(t *testing.T) {
	big := make([]byte, 3<<20+5)
	for i := range big {
		big[i] = byte(i * 31 >> 3)
	}
	clear(memFiles)
	for name, f := range map[string]memFile{
		"空": {nil, 0}, "十字节": {big[:10], 10}, "比 1 MB 少一": {big[:1<<20-1], 1<<20 - 1}, "正好 1 MB": {big[:1<<20], 1 << 20}, "几 MB": {big, int64(len(big))},
		"不知道大小": {big, -1}, "不知道大小的空文件": {nil, -1},
	} {
		memFiles[name] = f
	}
	s := newMemServer(t)
	for name, f := range memFiles {
		var read int64
		hs, err := s.hashFile(t.Context(), "/内存/"+name, []string{"md5", "sha256"}, func(n int64) { read += n })
		if err != nil {
			t.Errorf("%s：%v", name, err)
			continue
		}
		m, x := md5.Sum(f.data), sha256.Sum256(f.data)
		if hs["md5"] != hex.EncodeToString(m[:]) || hs["sha256"] != hex.EncodeToString(x[:]) || read != int64(len(f.data)) {
			t.Errorf("%s：校验值或读到的长度不对：%v，读了 %d", name, hs, read)
		}
	}
	// 实际内容和报告的大小对不上时照旧要出错，不能拿半截内容去比。
	for _, says := range []int64{3, 100} {
		memFiles["不准"] = memFile{big[:10], says}
		if hs, err := s.hashFile(t.Context(), "/内存/不准", []string{"md5"}, func(int64) {}); err == nil {
			t.Errorf("报告的大小是 %d，实际 10，应该出错：%v", says, hs)
		}
	}
}

// 小文件不要每个都分配 1 MB：查重要读几万个小文件时，时间都花在分配和回收上。
func TestHashFileBuffer(t *testing.T) {
	clear(memFiles)
	memFiles["小"] = memFile{make([]byte, 4000), 4000}
	s := newMemServer(t)
	const n = 200
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	for range n {
		if _, err := s.hashFile(t.Context(), "/内存/小", []string{"md5"}, func(int64) {}); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&b)
	if per := (b.TotalAlloc - a.TotalAlloc) / n; per > 64<<10 {
		t.Errorf("读一个 4000 字节的文件分配了 %d 字节内存", per)
	}
}

func BenchmarkHashFile(b *testing.B) {
	clear(memFiles)
	memFiles["小"] = memFile{make([]byte, 20000), 20000}
	s := newMemServer(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.hashFile(b.Context(), "/内存/小", []string{"md5", "sha1", "sha256"}, func(int64) {}); err != nil {
			b.Fatal(err)
		}
	}
}
