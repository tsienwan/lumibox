package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 分片上传：分片先落在数据目录的 uploads/<编号>/ 里，全部到齐后按顺序拼起来流式写进存储。
// 同一个人、同一目录、同名同大小的未完成会话会被续上（返回已经收到的分片），断点续传。
const chunkSize = 8 << 20

type uploadSession struct {
	id     string
	owner  string // 谁在传，见 userOwner；收文件链接是链接编号加浏览器的随机串
	link   string // 收文件链接的编号，不是从链接传的为空
	ip     string // 收文件链接用：按地址限制同时传几个
	dir    string // 全局路径
	name   string
	size   int64
	mtime  int64
	chunks int

	counted bool // 收文件链接：名额已经记进数据库（在 upMu 里读写）

	// 同一个文件可能有几个请求同时在碰这个会话：几个分片并行传、刷新页面后续传、两个标签页、取消。下面这些都在 mu 里读写。
	mu       sync.Mutex
	over     bool
	received map[int]bool
	active   time.Time          // 最近一次收到分片或续传的时间
	saving   context.CancelFunc // 正在写进存储；不为空时不再收分片，也不能再提交一次
	closed   bool               // 已经写完或取消，临时文件归最后一个用它的人删
}

var (
	errUploadGone   = &apiError{http.StatusNotFound, "not_found", "上传会话不存在或已过期"}
	errUploadSaving = &apiError{http.StatusConflict, "upload_saving", "这个文件正在写进存储，请稍等"}
)

func userOwner(u *auth.User) string { return "user " + strconv.FormatInt(u.ID, 10) }

// idle 报告是不是有 d 这么久没有动静了；正在写进存储的不算。
func (ses *uploadSession) idle(d time.Duration) bool {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	return ses.saving == nil && time.Since(ses.active) > d
}

func (ses *uploadSession) lastActive() time.Time {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	return ses.active
}

// chunksOf 返回这么大的文件分几片；空文件也有一片。
func chunksOf(size int64) int { return max(1, int((size+chunkSize-1)/chunkSize)) }

func (s *Server) uploadDir(id string) string { return filepath.Join(s.cfg.DataDir, "uploads", id) }

// cleanUploads 启动时清掉上次留下的分片（会话只在内存里），和做到一半的备份。
func (s *Server) cleanUploads() {
	if s.cfg.DataDir != "" {
		os.RemoveAll(filepath.Join(s.cfg.DataDir, "uploads"))
		os.RemoveAll(s.backupTmp())
	}
	go func() {
		for range time.Tick(time.Hour) {
			s.upMu.Lock()
			var idle []*uploadSession
			for _, u := range s.uploads {
				limit := 24 * time.Hour
				if u.link != "" {
					limit = receiveIdle
				}
				if u.idle(limit) {
					idle = append(idle, u)
				}
			}
			s.upMu.Unlock()
			for _, u := range idle {
				s.closeUpload(u)
			}
		}
	}()
}

// closeUpload 结束一个上传会话并删掉它的分片。正在写进存储的先叫停，由写的那一边收尾删文件（它还开着分片）。
func (s *Server) closeUpload(ses *uploadSession) {
	s.upMu.Lock()
	if s.uploads[ses.id] == ses {
		delete(s.uploads, ses.id)
	}
	s.upMu.Unlock()
	ses.mu.Lock()
	ses.closed = true
	saving := ses.saving
	ses.mu.Unlock()
	if saving != nil {
		saving()
		return
	}
	os.RemoveAll(s.uploadDir(ses.id))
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
	ses, received, err := s.openUpload(&uploadSession{owner: userOwner(u), dir: g, name: in.Name, size: in.Size, mtime: in.MTime, over: in.Overwrite, chunks: chunksOf(in.Size)})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"id": ses.id, "chunk_size": chunkSize, "received": received})
}

// openUpload 找到同一个人、同一目录、同名同大小的未完成会话接着传，没有就新建。返回已经收到的分片。
func (s *Server) openUpload(want *uploadSession) (*uploadSession, []int, error) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	for _, ses := range s.uploads {
		if ses.owner == want.owner && ses.dir == want.dir && ses.name == want.name && ses.size == want.size {
			if received, ok := ses.resume(want.over); ok {
				return ses, received, nil
			}
		}
	}
	if want.link != "" {
		if err := s.admitReceive(want); err != nil {
			return nil, nil, err
		}
	}
	b := make([]byte, 16)
	rand.Read(b)
	want.id = hex.EncodeToString(b)
	if err := os.MkdirAll(s.uploadDir(want.id), 0o700); err != nil {
		return nil, nil, err
	}
	want.received, want.active = map[int]bool{}, time.Now()
	s.uploads[want.id] = want
	return want, []int{}, nil
}

// resume 接着传：更新“要不要覆盖”，返回已经收到的分片。会话刚被取消或写完时返回 false。
func (ses *uploadSession) resume(over bool) ([]int, bool) {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	if ses.closed {
		return nil, false
	}
	if ses.saving == nil {
		ses.over = over
	}
	ses.active = time.Now()
	out := []int{}
	for i := range ses.received {
		out = append(out, i)
	}
	sort.Ints(out)
	return out, true
}

// accept 把传完的分片文件 tmp 放到位并记下来。
func (ses *uploadSession) accept(idx int, tmp, dst string) error {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	switch {
	case ses.closed:
		return errUploadGone
	case ses.saving != nil:
		return errUploadSaving
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	ses.received[idx], ses.active = true, time.Now()
	return nil
}

// beginSave 在分片收齐时占住会话，开始写进存储；同一时间只有一个请求能写。over 是这一次要不要覆盖。
func (ses *uploadSession) beginSave(cancel context.CancelFunc) (over bool, err error) {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	switch {
	case ses.closed:
		return false, errUploadGone
	case ses.saving != nil:
		return false, errUploadSaving
	}
	if missing := ses.chunks - len(ses.received); missing > 0 {
		return false, badRequest(fmt.Sprintf("还有 %d 个分片没有收到", missing))
	}
	ses.saving = cancel
	return ses.over, nil
}

// endSave 放开会话。没写成的留着分片，可以再提交一次；期间被取消的报告出去，由调用方删文件。
func (ses *uploadSession) endSave() (closed bool) {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	ses.saving, ses.active = nil, time.Now()
	return ses.closed
}

func (s *Server) session(r *http.Request, u *auth.User) (*uploadSession, error) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	ses := s.uploads[r.PathValue("id")]
	if ses == nil || ses.owner != userOwner(u) {
		return nil, errUploadGone
	}
	return ses, nil
}

func (ses *uploadSession) isClosed() bool {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	return ses.closed
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ses, err := s.session(r, u)
	if err != nil {
		return err
	}
	return s.takeChunk(w, s.carry(r, u, path.Join(ses.dir, ses.name)), ses)
}

// takeChunk 收下路径里 index 指的那一片。r 要先标上来历（见 carry）。
func (s *Server) takeChunk(w http.ResponseWriter, r *http.Request, ses *uploadSession) error {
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
		if ses.isClosed() {
			return errUploadGone
		}
		return err
	}
	n, err := io.Copy(f, io.LimitReader(s.FS.Flow.FromClient(r.Context(), r.Body), want+1))
	f.Close()
	if err != nil || n != want {
		os.Remove(f.Name())
		if err == nil {
			err = badRequest(fmt.Sprintf("分片大小不对：应为 %d 字节", want))
		}
		return err
	}
	if err := ses.accept(idx, f.Name(), filepath.Join(s.uploadDir(ses.id), strconv.Itoa(idx))); err != nil {
		os.Remove(f.Name())
		return err
	}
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
	it, err := s.saveUpload(s.carry(r, u, path.Join(ses.dir, ses.name)).Context(), ses, func(over bool) (string, error) {
		// 权限可能在上传期间变了：再判定一次。
		if err := s.Access.Decide(u, ses.dir, access.Write); err != nil {
			return "", err
		}
		if over {
			if _, err := s.FS.Stat(r.Context(), path.Join(ses.dir, ses.name)); err == nil {
				return ses.name, s.Access.Decide(u, path.Join(ses.dir, ses.name), access.Delete)
			}
		}
		return ses.name, nil
	})
	if err != nil {
		return err
	}
	note(r).Targets = []string{path.Join(ses.dir, ses.name)}
	return writeJSON(w, it)
}

// saveUpload 把收齐的分片按顺序写进存储。check 在占住会话之后、动手之前再核对一次权限，返回存成什么名字。
// 写成了就结束会话；没写成的留着分片，可以再提交一次。
func (s *Server) saveUpload(ctx context.Context, ses *uploadSession, check func(over bool) (name string, err error)) (vfs.Item, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	over, err := ses.beginSave(cancel)
	if err != nil {
		return vfs.Item{}, err
	}
	name := ""
	it, err := func() (_ vfs.Item, err error) {
		if name, err = check(over); err != nil {
			return vfs.Item{}, err
		}
		chunks := &chunkReader{dir: s.uploadDir(ses.id), n: ses.chunks}
		defer chunks.Close()
		up := driver.Upload{Name: name, Size: ses.size, Overwrite: over, Reader: chunks}
		if ses.mtime > 0 {
			up.ModTime = time.UnixMilli(ses.mtime)
		}
		return s.FS.Put(ctx, ses.dir, up)
	}()
	closed := ses.endSave()
	if err != nil {
		if closed { // 写到一半被取消
			os.RemoveAll(s.uploadDir(ses.id))
			return it, errUploadGone
		}
		return it, err
	}
	s.closeUpload(ses)
	s.changed(path.Join(ses.dir, name))
	it.Name = name
	return it, nil
}

func (s *Server) handleUploadAbort(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ses, err := s.session(r, u)
	if err != nil {
		return err
	}
	s.closeUpload(ses)
	return writeJSON(w, map[string]bool{"ok": true})
}
