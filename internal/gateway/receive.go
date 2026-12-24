package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/notify"
	"github.com/tsienwan/lumibox/internal/receive"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// 收文件链接：没有账号的人往指定目录里上传（见 internal/receive）。
// 对外只说收没收下：目录在哪里、里面有什么、同名改成了什么、存储报了什么错都不告诉上传的人。

// 没有账号的人同时能有多少个没传完的文件。满了先清掉 receiveStale 没动静的。
const (
	receivePerLink = 100
	receivePerIP   = 20
	receiveStale   = 10 * time.Minute
	receiveIdle    = 2 * time.Hour // 这么久没动静的分片删掉
)

type receiveView struct {
	*receive.Link
	Valid bool `json:"valid"`
	Full  bool `json:"full"`
}

func (s *Server) viewReceive(r *http.Request, u *auth.User, l *receive.Link) receiveView {
	v := receiveView{l, l.Open() && s.receiveCreator(l) != nil, l.Full()}
	l.Path = shownPath(r, u, l.Path) // 上面要按全局路径看权限，最后才换
	return v
}

// receiveCreator 返回链接的创建者；不在了、被停用，或者对这个目录没了分享或写入权限时返回 nil。
func (s *Server) receiveCreator(l *receive.Link) *auth.User {
	u, err := s.Auth.UserByID(l.CreatorID)
	if err != nil || u.Disabled || s.Access.Decide(u, l.Path, access.Share) != nil || s.Access.Decide(u, l.Path, access.Write) != nil {
		return nil
	}
	return u
}

func (s *Server) handleReceiveLinks(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	creator := u.ID
	if viewAll(r, u) {
		creator = 0
	}
	list, err := s.Receive.List(creator)
	if err != nil {
		return err
	}
	out := []receiveView{}
	for _, l := range list {
		out = append(out, s.viewReceive(r, u, l))
	}
	return writeJSON(w, map[string]any{"items": out})
}

// receiveInput 读出并核对请求里的收文件链接；修改时 old 是原来的目录（见 linkPath）。
func (s *Server) receiveInput(r *http.Request, u *auth.User, old ...string) (receive.Input, error) {
	var in receive.Input
	if err := readJSON(r, &in); err != nil {
		return in, err
	}
	if strings.TrimSpace(in.Path) == "" {
		return in, badRequest("请选择目录")
	}
	g, err := s.linkPath(r, u, in.Path, access.Write, old...)
	if err != nil {
		return in, err
	}
	if err := s.Access.Decide(u, g, access.Share); err != nil {
		return in, err
	}
	// 上传的人不用输目录密码：创建者自己得先解锁。
	if err := s.checkPassword(r, u, g); err != nil {
		return in, err
	}
	if it, err := s.FS.Stat(r.Context(), g); err != nil {
		return in, err
	} else if !it.IsDir || it.Virtual {
		return in, badRequest("这里不能存文件，请选择存储里的目录")
	}
	in.Path = g
	return in, nil
}

func (s *Server) handleReceiveCreate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	in, err := s.receiveInput(r, u)
	if err != nil {
		return err
	}
	l, err := s.Receive.Create(u.ID, in, s.Auth.Hasher(r.Context(), u.ID))
	if err != nil {
		return err
	}
	note(r).Targets = []string{l.Path} // 编号就是链接，不记
	return writeJSON(w, s.viewReceive(r, u, l))
}

func (s *Server) ownReceive(r *http.Request, u *auth.User) (*receive.Link, error) {
	l, err := s.Receive.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if l.CreatorID != u.ID && !u.IsAdmin() {
		return nil, receive.ErrNotFound
	}
	return l, nil
}

func (s *Server) handleReceiveUpdate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	l, err := s.ownReceive(r, u)
	if err != nil {
		return err
	}
	in, err := s.receiveInput(r, u, l.Path)
	if err != nil {
		return err
	}
	if l, err = s.Receive.Update(l.ID, in, s.Auth.Hasher(r.Context(), u.ID)); err != nil {
		return err
	}
	note(r).Targets = []string{l.Path}
	return writeJSON(w, s.viewReceive(r, u, l))
}

func (s *Server) handleReceiveDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	l, err := s.ownReceive(r, u)
	if err != nil {
		return err
	}
	note(r).Targets = []string{l.Path}
	if err := s.Receive.Delete(l.ID); err != nil {
		return err
	}
	s.upMu.Lock()
	open := s.linkUploads(l.ID)
	s.upMu.Unlock()
	for _, ses := range open {
		s.closeUpload(ses)
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 上传的人用的接口 ----

const passReceive = "receive"

var (
	errReceiveLocked = &apiError{http.StatusForbidden, "password_required", "这个链接需要密码"}
	errReceiveBusy   = &apiError{http.StatusTooManyRequests, "rate_limited", "同时上传的文件太多，请稍后再试"}
	errReceiveStore  = &apiError{http.StatusBadGateway, "upstream", "没有存成功，请稍后重试，或者告诉给你链接的人"}
)

// loadReceive 取出能用的链接。locked 为真时没输过密码也返回。
func (s *Server) loadReceive(r *http.Request, locked bool) (*receive.Link, error) {
	l, err := s.Receive.Get(r.PathValue("id"))
	if err != nil || !l.Open() || s.receiveCreator(l) == nil {
		return nil, receive.ErrNotFound
	}
	if !locked && !s.passed(r, passReceive, l.ID, l.PasswordHash()) {
		return nil, errReceiveLocked
	}
	return l, nil
}

func (s *Server) handleReceiveInfo(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	l, err := s.loadReceive(r, true)
	if err != nil {
		return err
	}
	out := map[string]any{"title": l.Title, "has_password": l.HasPassword, "unlocked": s.passed(r, passReceive, l.ID, l.PasswordHash())}
	if out["unlocked"] == true {
		out["creator"], out["expires_at"], out["max_size"], out["exts"], out["full"] = l.Creator, l.ExpiresAt, l.MaxSize, l.Exts, l.Full()
		if l.MaxFiles > 0 {
			out["left_files"] = max(l.MaxFiles-l.Files, 0)
		}
		if l.MaxTotal > 0 {
			out["left_bytes"] = max(l.MaxTotal-l.Bytes, 0)
		}
	}
	return writeJSON(w, out)
}

func (s *Server) handleReceiveUnlock(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	l, err := s.loadReceive(r, true)
	if err != nil {
		return err
	}
	return s.enterPass(w, r, passReceive, failReceive, l.ID, l.PasswordHash(), l.Path)
}

func (s *Server) handleReceiveInit(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	l, err := s.loadReceive(r, false)
	if err != nil {
		return err
	}
	var in struct {
		Name  string `json:"name"`
		Size  int64  `json:"size"`
		MTime int64  `json:"mtime"`
		// Visitor 是浏览器自己生成的随机串，只用来接着传自己没传完的：不同的人传同名同大小的文件不能拼到一起。
		Visitor string `json:"visitor"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	if err := checkName(in.Name); err != nil {
		return err
	}
	switch {
	case !receive.PlainName(in.Name):
		return badRequest("名字不合法")
	case in.Size < 0:
		return badRequest("文件大小不对")
	case !l.Accepts(in.Name):
		return &apiError{http.StatusBadRequest, "bad_type", "不收这种类型的文件"}
	case l.MaxSize > 0 && in.Size > l.MaxSize:
		return &apiError{http.StatusBadRequest, "too_large", "文件超过了单个文件的大小上限"}
	}
	if len(in.Visitor) < 16 || len(in.Visitor) > 64 {
		in.Visitor = rand.Text()
	}
	ses, received, err := s.openUpload(&uploadSession{owner: "receive " + l.ID + " " + in.Visitor, link: l.ID, ip: s.clientIP(r),
		dir: l.Path, name: in.Name, size: in.Size, mtime: in.MTime, chunks: chunksOf(in.Size)})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"id": ses.id, "chunk_size": chunkSize, "received": received})
}

// linkUploads 返回这个链接没传完的会话。调用方持有 upMu。
func (s *Server) linkUploads(id string) []*uploadSession {
	var out []*uploadSession
	for _, ses := range s.uploads {
		if ses.link == id {
			out = append(out, ses)
		}
	}
	return out
}

// admitReceive 看还能不能再开始传一个：没传完的也占名额，不然几个人一起传会超过上限、占满磁盘。调用方持有 upMu。
func (s *Server) admitReceive(want *uploadSession) error {
	for try := 0; ; try++ {
		l, err := s.Receive.Get(want.link)
		if err != nil {
			return err
		}
		open := s.linkUploads(want.link)
		var n, bytes, mine int64
		var stale *uploadSession
		for _, ses := range open {
			if !ses.counted {
				n, bytes = n+1, bytes+ses.size
			}
			if ses.ip == want.ip {
				mine++
			}
			if ses.idle(receiveStale) && (stale == nil || ses.lastActive().Before(stale.lastActive())) {
				stale = ses
			}
		}
		fits := l.Fits(want.size, n, bytes)
		if fits && len(open) < receivePerLink && mine < receivePerIP {
			return nil
		}
		if stale == nil || try > receivePerLink {
			if fits {
				return errReceiveBusy
			}
			if l.Fits(want.size, 0, 0) {
				return &apiError{http.StatusConflict, "full", "名额被正在上传的文件占着，等它们传完再试"}
			}
			if !l.Full() {
				return &apiError{http.StatusConflict, "full", "剩下的空间放不下这个文件"}
			}
			return receive.ErrFull
		}
		delete(s.uploads, stale.id)
		go s.closeUpload(stale)
	}
}

// receiveSession 取出这个链接的一个上传会话。会话编号是随机的，只有开始上传的浏览器知道。
func (s *Server) receiveSession(r *http.Request) (*uploadSession, error) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	ses := s.uploads[r.PathValue("up")]
	if ses == nil || ses.link == "" || ses.link != r.PathValue("id") {
		return nil, errUploadGone
	}
	return ses, nil
}

func (s *Server) handleReceiveChunk(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	l, err := s.loadReceive(r, false)
	if err != nil {
		return err
	}
	ses, err := s.receiveSession(r)
	if err != nil {
		return err
	}
	return s.takeChunk(w, s.carryShare(r, l.CreatorID, path.Join(ses.dir, ses.name)), ses)
}

func (s *Server) handleReceiveAbort(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	ses, err := s.receiveSession(r)
	if err != nil {
		return err
	}
	s.closeUpload(ses)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleReceiveComplete(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	l, err := s.loadReceive(r, false)
	if err != nil {
		return err
	}
	ses, err := s.receiveSession(r)
	if err != nil {
		return err
	}
	free := func() {}
	it, err := s.saveUpload(s.carryShare(r, l.CreatorID, path.Join(ses.dir, ses.name)).Context(), ses, func(bool) (string, error) {
		name, release, err := s.claimName(r.Context(), ses.dir, ses.name)
		if err != nil {
			return "", err
		}
		free = release
		return name, s.countReceive(ses)
	})
	free()
	if err != nil {
		s.uncountReceive(ses)
		var ae *apiError
		if errors.As(err, &ae) || errors.Is(err, receive.ErrFull) || r.Context().Err() != nil {
			return err
		}
		s.Log.Warn("收文件链接：没有存进去", "path", ses.dir, "err", err)
		return errReceiveStore
	}
	e := note(r)
	e.Via, e.Targets = activity.ViaShare, []string{path.Join(ses.dir, it.Name)}
	s.added(l.CreatorID, e.Targets[0], false)
	s.received.add(l, ses.size, s.notifyReceived)
	return writeJSON(w, map[string]bool{"ok": true})
}

// countReceive 占掉一个名额；写不成时由 uncountReceive 退回。
func (s *Server) countReceive(ses *uploadSession) error {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	if err := s.Receive.Add(ses.link, ses.size); err != nil {
		return err
	}
	ses.counted = true
	return nil
}

func (s *Server) uncountReceive(ses *uploadSession) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	if ses.counted {
		ses.counted = false
		if err := s.Receive.Undo(ses.link, ses.size); err != nil {
			s.Log.Error("收文件链接：退回名额失败", "err", err)
		}
	}
}

// claimName 在目录里找一个没人用的名字并占住：有同名的就改成“名字 (1).扩展名”，两个人同时传同名文件也各存各的。
// 写完（或没写成）后调用 release。
func (s *Server) claimName(ctx context.Context, dir, name string) (got string, release func(), err error) {
	for i := 0; i < 1000; i++ {
		cand := name
		if i > 0 {
			cand = transfer.Numbered(name, i)
		}
		p := path.Join(dir, cand)
		if _, busy := s.claimed.LoadOrStore(p, true); busy {
			continue
		}
		_, err := s.FS.Stat(ctx, p)
		if errors.Is(err, driver.ErrNotFound) {
			return cand, func() { s.claimed.Delete(p) }, nil
		}
		s.claimed.Delete(p)
		if err != nil {
			return "", nil, err
		}
	}
	return "", nil, driver.ErrExists
}

// ---- 通知 ----

// receivedBatches 把同一个链接接连收到的文件攒成一条通知：一分钟没有新的就发，最多攒十分钟。
type receivedBatches struct {
	mu sync.Mutex
	m  map[string]*receivedBatch
}

type receivedBatch struct {
	link  *receive.Link
	n     int
	bytes int64
	first time.Time
	timer *time.Timer
}

func (b *receivedBatches) add(l *receive.Link, size int64, send func(*receivedBatch)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	x := b.m[l.ID]
	if x == nil {
		if b.m == nil {
			b.m = map[string]*receivedBatch{}
		}
		x = &receivedBatch{first: time.Now()}
		x.timer = time.AfterFunc(receivedQuiet, func() {
			b.mu.Lock()
			mine := b.m[l.ID] == x // 定时器刚响又被推迟的话会响两次，只发第一次
			if mine {
				delete(b.m, l.ID)
			}
			b.mu.Unlock()
			if mine {
				send(x)
			}
		})
		b.m[l.ID] = x
	} else if time.Since(x.first) < 10*receivedQuiet {
		x.timer.Reset(receivedQuiet)
	}
	x.link, x.n, x.bytes = l, x.n+1, x.bytes+size
}

// sizeText 把字节数写成 1.5 GB 这样。
func sizeText(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	v, unit := float64(n), ""
	for _, unit = range []string{"KB", "MB", "GB", "TB"} {
		if v /= 1024; v < 1000 {
			break
		}
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " " + unit
}

// receivedQuiet 是多久没有新文件就把攒着的通知发出去。
var receivedQuiet = time.Minute

func (s *Server) notifyReceived(b *receivedBatch) {
	title := b.link.Title
	if title == "" {
		title = path.Base(b.link.Path)
	}
	s.Notify.Send(notify.Receive, "", 0, (&url.URL{Path: b.link.Path}).EscapedPath(), "有人用链接传来了文件", "{title}：{n} 个文件，共 {size}\n存在 {dst}",
		"title", title, "n", strconv.Itoa(b.n), "size", sizeText(b.bytes), "dst", b.link.Path)
}
