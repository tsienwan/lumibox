package gateway

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 校验值和命令行下载。
//
// 存储已经给了的校验值直接用；没给的把文件读一遍算出 SHA-256 和 MD5：小文件当场算，大的走后台任务，能取消。
// 算过的记在 hashBook 里，文件的大小和修改时间没变就不用再算。

const (
	kindHash   = "hash"
	hashV      = 1
	hashKeep   = 500      // 每个人最多记多少个文件
	hashDirect = 64 << 20 // 在服务器磁盘上、不超过这个大小的当场算
	hashRemote = 8 << 20  // 要从别处读来的，当场算的上限
	linksKnown = 100      // 一次要的链接不超过这么多时，顺带给出自己算过的校验值
)

var wantHashes = []string{"sha256", "md5"}

// hashBook 是一个人算过的校验值，新的在前。只记路径的摘要。
type hashBook struct {
	V     int         `json:"v"`
	Files []hashedOne `json:"files"`
}

type hashedOne struct {
	Key string `json:"p"`
	At  int64  `json:"at"`
	knownHash
}

type hashParams struct {
	V     int    `json:"v"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

func hashOK(b *hashBook) bool { return b.V == hashV }

// hashMu 保证改 hashBook 时不会互相盖掉。
var hashMu sync.Mutex

// ownHashes 返回这个人给 g 算过的校验值，没有或者文件变过时为空。结果是共用的，不能改。
func (s *Server) ownHashes(u *auth.User, g string, size, mtime int64) map[string]string {
	b := loadReport(s, reportKey(kindHash, u.ID, ""), hashOK)
	if b == nil {
		return nil
	}
	key := reportKey("", 0, g)
	i := slices.IndexFunc(b.Files, func(f hashedOne) bool { return f.Key == key })
	if i < 0 || b.Files[i].Size != size || b.Files[i].MTime != mtime {
		return nil
	}
	// 存储不给修改时间的，改没改看不出来，只在一小时里算数。
	if mtime <= 0 && time.Since(time.Unix(b.Files[i].At, 0)) > time.Hour {
		return nil
	}
	return b.Files[i].Hashes
}

func (s *Server) keepHashes(u *auth.User, g string, size, mtime int64, hs map[string]string) error {
	hashMu.Lock()
	defer hashMu.Unlock()
	one := hashedOne{reportKey("", 0, g), time.Now().Unix(), knownHash{size, mtime, hs}}
	b := &hashBook{V: hashV, Files: []hashedOne{one}}
	key := reportKey(kindHash, u.ID, "")
	if old := loadReport(s, key, hashOK); old != nil {
		for _, f := range old.Files {
			if f.Key != one.Key && len(b.Files) < hashKeep {
				b.Files = append(b.Files, f)
			}
		}
	}
	return s.saveReport(key, b)
}

// hashTarget 核对能不能读这个文件，返回它现在的样子。
func (s *Server) hashTarget(r *http.Request, u *auth.User, p string) (string, vfs.Item, error) {
	g, err := s.userPath(u, p, access.Read)
	if err != nil {
		return "", vfs.Item{}, err
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return "", vfs.Item{}, err
	}
	it, err := s.FS.Stat(r.Context(), g)
	if err == nil && it.IsDir {
		err = badRequest("只能算文件的校验值")
	}
	return g, it, err
}

func (s *Server) writeHashes(w http.ResponseWriter, u *auth.User, g string, it vfs.Item, own map[string]string) error {
	hs := maps.Clone(own)
	if hs == nil {
		hs = map[string]string{}
	}
	maps.Copy(hs, it.Hashes)
	return writeJSON(w, map[string]any{"hashes": hs, "task": s.runningOn(u, kindHash, g)})
}

// handleHashes 返回一个文件已经知道的校验值，和正在算的任务。
func (s *Server) handleHashes(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, it, err := s.hashTarget(r, u, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	return s.writeHashes(w, u, g, it, s.ownHashes(u, g, it.Size, it.ModTime.Unix()))
}

// handleHashStart 算一个文件的校验值：小的算完就返回，大的提交任务。
func (s *Server) handleHashStart(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, it, err := s.hashTarget(r, u, in.Path)
	if err != nil {
		return err
	}
	mtime := it.ModTime.Unix()
	own := s.ownHashes(u, g, it.Size, mtime)
	if own == nil && s.runningOn(u, kindHash, g) == 0 {
		limit := int64(hashRemote)
		if s.FS.OnDisk(g) {
			limit = hashDirect
		}
		if it.Size >= 0 && it.Size <= limit {
			if own, err = s.hashFile(r.Context(), g, wantHashes, func(int64) {}); err != nil {
				return err
			}
			if err := s.keepHashes(u, g, it.Size, mtime, own); err != nil {
				return err
			}
		} else if _, err := s.Tasks.Submit(kindHash, u.ID, access.Strip(u, g), hashParams{hashV, g, it.Size, mtime}); err != nil {
			return err
		}
	}
	return s.writeHashes(w, u, g, it, own)
}

func (s *Server) runHash(ctx context.Context, h *task.Handle) error {
	var p hashParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.taskUser(h)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Path, access.Read); err != nil {
		return err
	}
	h.SetTotal(1, max(p.Size, 0))
	hs, err := s.hashFile(ctx, p.Path, wantHashes, func(n int64) { h.AddDone(0, n) })
	if err != nil {
		return err
	}
	h.AddDone(1, 0)
	return s.keepHashes(u, p.Path, p.Size, p.MTime, hs)
}

// linkFile 是一个可以在命令行里下载的文件。
type linkFile struct {
	Name   string            `json:"name"` // 相对路径；选了文件夹时带着里面的目录
	URL    string            `json:"url"`
	Size   int64             `json:"size"`
	Hashes map[string]string `json:"hashes,omitempty"`
}

// handleLinks 给选中的文件和文件夹里的每个文件签一个有期限的下载地址，核对的规则和打包下载一样。
func (s *Server) handleLinks(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Paths []string `json:"paths"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > zipMaxItems {
		return badRequest("一次最多选 1000 项")
	}
	plan, err := s.zipPlan(r, u, in.Paths, 0)
	if errors.Is(err, errZipTooMany) {
		return &apiError{http.StatusRequestEntityTooLarge, "too_large", "文件太多，一次最多 10000 个文件和目录"}
	}
	if err != nil {
		return err
	}
	ttl := s.linkTTL()
	expires := time.Now().Add(ttl).Unix()
	files := make([]linkFile, 0, plan.files)
	for _, e := range plan.entries {
		if e.dir {
			continue
		}
		f := linkFile{Name: e.name, Size: e.size, Hashes: e.hashes, URL: "/d" + (&url.URL{Path: access.Strip(u, e.g)}).EscapedPath() + "?" + s.Signer.Query(e.g, subjectOf(u), ttl) + "&download=1"}
		if plan.files <= linksKnown && !u.IsGuest() {
			if own := s.ownHashes(u, e.g, e.size, e.mtime.Unix()); own != nil {
				f.Hashes = maps.Clone(own)
				maps.Copy(f.Hashes, e.hashes)
			}
		}
		files = append(files, f)
	}
	return writeJSON(w, map[string]any{"files": files, "expires_at": expires, "skipped": plan.skipped, "name": strings.TrimSuffix(plan.name, ".zip")})
}
