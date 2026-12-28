package offline

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	firstBytes = "abc"
	allBytes   = "abcdef"
	testETag   = `"first"`
)

// 首次返回前三个字节后等待暂停，或者提前断开。后续请求由各个用例决定如何响应。
func partialDownload(t *testing.T, tag string, disconnect bool, next http.HandlerFunc) (*HTTP, string, Source, string) {
	t.Helper()
	var first atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("下载时没有要求原始字节")
		}
		if first.Swap(true) {
			next(w, r)
			return
		}
		if tag != "" {
			w.Header().Set("ETag", tag)
		}
		w.Header().Set("Content-Length", "6")
		_, _ = io.WriteString(w, firstBytes)
		w.(http.Flusher).Flush()
		if !disconnect {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	h := newTestHTTP(HTTPConfig{})
	src := Source{URL: srv.URL + "/test.bin?key=" + randomID(12)}
	id, err := h.Add(t.Context(), src, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Remove(context.Background(), id, false) })
	if disconnect {
		waitStatus(t, h, id, func(st Status) bool { return st.State == Failed })
	} else {
		waitStatus(t, h, id, func(st Status) bool { return st.Done == 3 })
		if err := h.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		st, err := h.Status(t.Context(), id)
		if err != nil || st.State != Paused || st.Done != 3 || st.Total != 6 || st.Speed != 0 || len(st.Files) != 0 || st.Error != "" || st.Dir != dir {
			t.Fatalf("暂停时的状态：%+v %v", st, err)
		}
	}
	return h, id, src, dir
}

func expectHTTPFile(t *testing.T, h *HTTP, id, dir, expected string) {
	t.Helper()
	st := waitStatus(t, h, id, func(st Status) bool { return st.State == Done || st.State == Failed })
	if st.State != Done || st.Total != int64(len(expected)) || st.Done != st.Total || len(st.Files) != 1 || st.Files[0] != (File{Path: "test.bin", Size: st.Total}) {
		t.Fatalf("续传后状态不对：%+v", st)
	}
	b, err := os.ReadFile(filepath.Join(dir, "test.bin"))
	if err != nil || string(b) != expected {
		t.Fatalf("续传后文件内容不对：%q %v", b, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("目录有多余文件：%v %v", entries, err)
	}
}

func TestHTTPResume(t *testing.T) {
	for _, mode := range []string{"pause", "restart", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			h, id, src, dir := partialDownload(t, testETag, mode == "disconnect", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") != "bytes=3-" || r.Header.Get("If-Range") != testETag {
					t.Errorf("未请求剩余部分：%v", r.Header)
				}
				calls.Add(1)
				w.Header().Set("ETag", testETag)
				w.Header().Set("Content-Range", "bytes 3-5/6")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, "def")
			})
			cp, err := os.ReadFile(filepath.Join(dir, h.task(id).checkpointName()))
			if err != nil || strings.Contains(string(cp), strings.Split(src.URL, "?")[1]) || strings.Contains(string(cp), id) {
				t.Fatalf("断点丢失或泄露来源与任务标识：%v", err)
			}
			if mode == "restart" {
				// 模拟突然断电时文件多出一截，继续前应回到可验证的进度。
				if err := os.WriteFile(filepath.Join(dir, "test.bin"), []byte("abcuncommitted"), 0600); err != nil {
					t.Fatal(err)
				}
				h = newTestHTTP(HTTPConfig{})
				defer h.Remove(context.Background(), id, false)
				if err := h.Restore(t.Context(), id, Source{URL: src.URL + "x"}, dir); !errors.Is(err, ErrNotFound) {
					t.Fatalf("不能把旧断点交给不同来源：%v", err)
				}
			}
			var wrapped atomic.Bool
			src.Wrap = func(r io.Reader) io.Reader { wrapped.Store(true); return r }
			if mode == "pause" {
				err = h.Resume(t.Context(), id)
			} else {
				err = h.Restore(t.Context(), id, src, dir)
			}
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Go(func() {
					if err := h.Resume(t.Context(), id); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			expectHTTPFile(t, h, id, dir, allBytes)
			if calls.Load() != 1 || mode != "pause" && !wrapped.Load() {
				t.Fatal("重复发出请求或未使用新的限速器")
			}
		})
	}
}

func TestHTTPResumeFallback(t *testing.T) {
	for _, mode := range []string{"ignored", "invalid-range", "wrong-total", "changed", "rejected", "tampered", "weak", "missing"} {
		t.Run(mode, func(t *testing.T) {
			tag := testETag
			switch mode {
			case "weak":
				tag = "W/" + testETag
			case "missing":
				tag = ""
			}
			h, id, _, dir := partialDownload(t, tag, false, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") != "" {
					w.Header().Set("ETag", testETag)
					w.Header().Set("Content-Range", "bytes 3-5/6")
					switch mode {
					case "ignored":
						w.Header().Del("Content-Range")
						_, _ = io.WriteString(w, "newfile")
						return
					case "invalid-range":
						w.Header().Set("Content-Range", "bytes 2-4/6")
					case "wrong-total":
						w.Header().Set("Content-Range", "bytes 3-5/9")
					case "changed":
						w.Header().Set("ETag", `"second"`)
					case "rejected":
						w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
						return
					default:
						t.Error("不应发出范围请求")
					}
					w.WriteHeader(http.StatusPartialContent)
					_, _ = io.WriteString(w, "bad")
					return
				}
				_, _ = io.WriteString(w, "newfile")
			})
			if mode == "tampered" {
				if err := os.WriteFile(filepath.Join(dir, "test.bin"), []byte("bad"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.Resume(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			expectHTTPFile(t, h, id, dir, "newfile")
		})
	}
}

func TestHTTPResumeSafety(t *testing.T) {
	for _, mode := range []string{"cancel", "size", "hardlink", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			h, id, src, dir := partialDownload(t, testETag, false, func(w http.ResponseWriter, r *http.Request) {
				t.Error("不应重新请求")
			})
			ctx := t.Context()
			switch mode {
			case "cancel":
				if err := h.Remove(ctx, id, false); err != nil {
					t.Fatal(err)
				}
				if ents, err := os.ReadDir(dir); err != nil || len(ents) > 0 {
					t.Fatalf("没有清理断点：%v %v", ents, err)
				}
				if !errors.Is(h.Resume(ctx, id), ErrNotFound) {
					t.Fatal("误恢复已取消任务")
				}
				return
			case "size":
				h = newTestHTTP(HTTPConfig{MaxSize: 5})
				defer h.Remove(context.Background(), id, true)
				if err := h.Restore(ctx, id, src, dir); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				other := filepath.Join(t.TempDir(), "other")
				if err := os.Link(filepath.Join(dir, "test.bin"), other); err != nil {
					t.Skip(err)
				}
				if err := h.Resume(ctx, id); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(filepath.Join(dir, h.task(id).checkpointName()), []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := newTestHTTP(HTTPConfig{}).Restore(ctx, id, src, dir); !errors.Is(err, ErrNotFound) {
					t.Fatalf("没有拒绝损坏的断点：%v", err)
				}
				return
			}
			st := waitStatus(t, h, id, func(s Status) bool { return s.State == Failed || s.State == Done })
			if st.State != Failed || len(st.Files) > 0 || mode == "size" && st.Error != errTooLarge.Error() {
				t.Fatalf("绕过文件检查：%+v", st)
			}
		})
	}
}

// 首次响应没有长度，只能在续传时得知总长度。用 Last-Modified 恢复时也必须检查实际字节数和新的大小上限。
func TestHTTPResumeUnknownSize(t *testing.T) {
	for _, mode := range []string{"valid", "short", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			since := time.Now().UTC().Add(-time.Hour).Format(http.TimeFormat)
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Last-Modified", since)
				if count.Add(1) == 1 {
					w.(http.Flusher).Flush()
					_, _ = io.WriteString(w, firstBytes)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					return
				}
				if r.Header.Get("If-Range") != since || r.Header.Get("Range") != "bytes=3-" {
					t.Error("未按照修改时间请求范围")
				}
				w.Header().Set("Content-Range", "bytes 3-5/6")
				w.WriteHeader(http.StatusPartialContent)
				w.(http.Flusher).Flush()
				if mode == "short" {
					_, _ = io.WriteString(w, "d")
				} else {
					_, _ = io.WriteString(w, "def")
				}
			}))
			defer srv.Close()
			dir := t.TempDir()
			cfg := HTTPConfig{}
			if mode == "oversize" {
				cfg.MaxSize = 5
			}
			h := newTestHTTP(cfg)
			id, err := h.Add(t.Context(), Source{URL: srv.URL + "/test.bin"}, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Remove(context.Background(), id, true)
			waitStatus(t, h, id, func(st Status) bool { return st.Done == 3 })
			if err := h.Pause(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if err := h.Resume(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if mode == "valid" {
				expectHTTPFile(t, h, id, dir, allBytes)
				return
			}
			st := waitStatus(t, h, id, func(st Status) bool { return st.State == Done || st.State == Failed })
			if st.State != Failed || len(st.Files) != 0 || mode == "oversize" && st.Error != errTooLarge.Error() {
				t.Fatalf("错误地接受了响应：%+v", st)
			}
		})
	}
}
