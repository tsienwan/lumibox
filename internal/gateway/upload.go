package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
)

// 分片上传：分片先落在数据目录的 uploads/<编号>/ 里，全部到齐后按顺序拼起来流式写进存储。
// 同一个用户、同一目录、同名同大小的未完成会话会被续上（返回已经收到的分片），断点续传。
const chunkSize = 8 << 20

type uploadSession struct {
	id       string
	uid      int64
	dir      string // 全局路径
	name     string
	size     int64
	mtime    int64
	over     bool
	chunks   int
	received map[int]bool
	created  time.Time
	mu       sync.Mutex
}

func (s *Server) uploadDir(id string) string { return filepath.Join(s.cfg.DataDir, "uploads", id) }

// cleanUploads 启动时清掉上次留下的分片（会话只在内存里）。
func (s *Server) cleanUploads() {
	if s.cfg.DataDir != "" {
		os.RemoveAll(filepath.Join(s.cfg.DataDir, "uploads"))
	}
	go func() {
		for range time.Tick(time.Hour) {
			s.upMu.Lock()
			for id, u := range s.uploads {
				if time.Since(u.created) > 24*time.Hour {
					delete(s.uploads, id)
					os.RemoveAll(s.uploadDir(id))
				}
			}
			s.upMu.Unlock()
		}
	}()
}

func (s *Server) handleUploadInit(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Dir       string `json:"dir"`
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		MTime     int64  `json:"mtime"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := checkName(in.Name); err != nil {
		return err
	}
	if in.Size < 0 {
		return badRequest("文件大小不对")
	}
	g, err := s.userPath(u, in.Dir, access.Write)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, g); err != nil {
		return err
	}
	chunks := int((in.Size + chunkSize - 1) / chunkSize)
	if chunks == 0 {
		chunks = 1
	}
	s.upMu.Lock()
	defer s.upMu.Unlock()
	for _, ses := range s.uploads {
		if ses.uid == u.ID && ses.dir == g && ses.name == in.Name && ses.size == in.Size {
			ses.over = in.Overwrite
			return writeJSON(w, map[string]any{"id": ses.id, "chunk_size": chunkSize, "received": ses.receivedList()})
		}
	}
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	if err := os.MkdirAll(s.uploadDir(id), 0o700); err != nil {
		return err
	}
	ses := &uploadSession{id: id, uid: u.ID, dir: g, name: in.Name, size: in.Size, mtime: in.MTime, over: in.Overwrite, chunks: chunks, received: map[int]bool{}, created: time.Now()}
	s.uploads[id] = ses
	return writeJSON(w, map[string]any{"id": id, "chunk_size": chunkSize, "received": []int{}})
}

func (ses *uploadSession) receivedList() []int {
	out := []int{}
	for i := range ses.received {
		out = append(out, i)
	}
	sort.Ints(out)
	return out
}

func (s *Server) session(r *http.Request, u *auth.User) (*uploadSession, error) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	ses := s.uploads[r.PathValue("id")]
	if ses == nil || ses.uid != u.ID {
		return nil, &apiError{http.StatusNotFound, "not_found", "上传会话不存在或已过期"}
	}
	return ses, nil
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ses, err := s.session(r, u)
	if err != nil {
		return err
	}
	idx, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || idx < 0 || idx >= ses.chunks {
		return badRequest("分片序号不对")
	}
	want := int64(chunkSize)
	if idx == ses.chunks-1 {
		want = ses.size - int64(idx)*chunkSize
	}
	f, err := os.CreateTemp(s.uploadDir(ses.id), "part-*")
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, want+1))
	f.Close()
	if err != nil || n != want {
		os.Remove(f.Name())
		if err == nil {
			err = badRequest(fmt.Sprintf("分片大小不对：应为 %d 字节", want))
		}
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(s.uploadDir(ses.id), strconv.Itoa(idx))); err != nil {
		return err
	}
	ses.mu.Lock()
	ses.received[idx] = true
	ses.mu.Unlock()
	return writeJSON(w, map[string]bool{"ok": true})
}

// chunkReader 按顺序读出全部分片。
type chunkReader struct {
	dir string
	n   int
	i   int
	cur *os.File
}

// Close 关掉正在读的分片文件。上传到一半失败时也要关，不然 Windows 上删不掉临时目录，文件句柄也会泄漏。
func (c *chunkReader) Close() error {
	if c.cur != nil {
		err := c.cur.Close()
		c.cur = nil
		return err
	}
	return nil
}

func (c *chunkReader) Read(p []byte) (int, error) {
	for {
		if c.cur == nil {
			if c.i >= c.n {
				return 0, io.EOF
			}
			f, err := os.Open(filepath.Join(c.dir, strconv.Itoa(c.i)))
			if err != nil {
				return 0, err
			}
			c.cur = f
		}
		n, err := c.cur.Read(p)
		if err == io.EOF {
			c.cur.Close()
			c.cur = nil
			c.i++
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ses, err := s.session(r, u)
	if err != nil {
		return err
	}
	ses.mu.Lock()
	missing := ses.chunks - len(ses.received)
	ses.mu.Unlock()
	if missing > 0 {
		return badRequest(fmt.Sprintf("还有 %d 个分片没有收到", missing))
	}
	// 权限可能在上传期间变了：再判定一次。
	if err := s.Access.Decide(u, ses.dir, access.Write); err != nil {
		return err
	}
	if ses.over {
		if _, err := s.FS.Stat(r.Context(), path.Join(ses.dir, ses.name)); err == nil {
			if err := s.Access.Decide(u, path.Join(ses.dir, ses.name), access.Delete); err != nil {
				return err
			}
		}
	}
	chunks := &chunkReader{dir: s.uploadDir(ses.id), n: ses.chunks}
	defer chunks.Close()
	up := driver.Upload{Name: ses.name, Size: ses.size, Overwrite: ses.over, Reader: chunks}
	if ses.mtime > 0 {
		up.ModTime = time.UnixMilli(ses.mtime)
	}
	it, err := s.FS.Put(r.Context(), ses.dir, up)
	chunks.Close()
	if err != nil {
		if errors.Is(err, driver.ErrExists) {
			return err
		}
		return err
	}
	s.upMu.Lock()
	delete(s.uploads, ses.id)
	s.upMu.Unlock()
	os.RemoveAll(s.uploadDir(ses.id))
	s.changed(path.Join(ses.dir, ses.name))
	return writeJSON(w, it)
}

func (s *Server) handleUploadAbort(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ses, err := s.session(r, u)
	if err != nil {
		return err
	}
	s.upMu.Lock()
	delete(s.uploads, ses.id)
	s.upMu.Unlock()
	os.RemoveAll(s.uploadDir(ses.id))
	return writeJSON(w, map[string]bool{"ok": true})
}
