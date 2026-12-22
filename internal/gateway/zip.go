package gateway

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 打包下载：把几个文件或整个目录边读边写成 zip 发给浏览器，不落临时文件。
//
// 分两步：先 POST 路径列表，服务器按当前权限把要打包的内容整个走一遍（核对权限、隐藏规则、目录密码和上限），
// 返回一个几分钟内有效的下载地址；浏览器再 GET 这个地址下载。GET 时用同一个身份重新走一遍、重新判定，
// 地址本身不带任何权限，只是省得把很长的路径列表放进网址里，也让超出上限、没有权限这类错误在开始下载之前就能报给页面。

const (
	zipMaxItems   = 1000            // 一次最多选多少项
	zipMaxEntries = 10000           // 包里最多多少个文件和目录
	zipMaxBytes   = 20 << 30        // 包里文件的总大小上限（压缩前）
	zipDeflateMax = 16 << 20        // 不超过这个大小、又不是已经压缩过的格式才压缩；大文件原样存入
	zipTicketTTL  = 5 * time.Minute // 下载地址的有效期
	zipTicketMax  = 1000            // 同时有效的下载地址数
	zipFailedName = "未能打包的文件.txt"   // 读取失败的文件列在包末尾的这个文件里
)

var (
	errZipTooMany = &apiError{http.StatusRequestEntityTooLarge, "too_large", "要打包的文件太多，一次最多 10000 个文件和目录"}
	errZipTooBig  = &apiError{http.StatusRequestEntityTooLarge, "too_large", "要打包的文件太大，一次最多 20 GiB"}
	errZipTicket  = &apiError{http.StatusNotFound, "not_found", "下载地址已经失效，请重新打包"}
)

// zipEntry 是包里的一项。
type zipEntry struct {
	name   string // 包里的路径
	g      string // 全局路径
	dir    bool
	size   int64
	mtime  time.Time
	hashes map[string]string
}

// zipPlan 是按当前权限走完一遍之后确定要打包的内容。
type zipPlan struct {
	name    string // 下载的文件名
	entries []zipEntry
	files   int
	size    int64
	skipped int // 看得见、但没有下载权限或者需要目录密码，没有打进包里的项
}

// zipTickets 保存还没过期的下载地址。
type zipTickets struct {
	mu sync.Mutex
	m  map[string]zipTicket
}

type zipTicket struct {
	subject string
	paths   []string
	exp     time.Time
}

func (z *zipTickets) put(subject string, paths []string) string {
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	now := time.Now()
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.m == nil {
		z.m = map[string]zipTicket{}
	}
	for k, t := range z.m {
		if now.After(t.exp) {
			delete(z.m, k)
		}
	}
	if len(z.m) >= zipTicketMax {
		for k := range z.m {
			delete(z.m, k)
			break
		}
	}
	z.m[id] = zipTicket{subject: subject, paths: paths, exp: now.Add(zipTicketTTL)}
	return id
}

func (z *zipTickets) get(id, subject string) ([]string, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	t, ok := z.m[id]
	if !ok || time.Now().After(t.exp) || t.subject != subject {
		return nil, false
	}
	return t.paths, true
}

// handleZipPrepare 核对要打包的内容，返回下载地址和概况。
func (s *Server) handleZipPrepare(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Paths []string `json:"paths"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > zipMaxItems {
		return badRequest("一次最多打包 1000 项")
	}
	plan, err := s.zipPlan(r, u, in.Paths, zipMaxBytes)
	if err != nil {
		return err
	}
	id := s.zips.put(subjectOf(u), in.Paths)
	return writeJSON(w, map[string]any{
		"url":     "/api/v1/fs/zip/" + id,
		"name":    plan.name,
		"files":   plan.files,
		"size":    plan.size,
		"skipped": plan.skipped,
	})
}

// handleZipDownload 按下载地址重新判定一遍，然后边读边写 zip。
func (s *Server) handleZipDownload(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	paths, ok := s.zips.get(r.PathValue("id"), subjectOf(u))
	if !ok {
		return errZipTicket
	}
	plan, err := s.zipPlan(r, u, paths, zipMaxBytes)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(plan.name))
	h.Set("Cache-Control", "no-store")
	ctx := s.carry(r, u, "").Context()
	out := s.FS.Flow.Writer(ctx, w)
	if err := s.writeZip(ctx, out, plan, zipHooks{start: func(e zipEntry) { out.At(s.FS.Bottom(e.g)) }}); err != nil {
		// 已经开始发了，只能中断连接，让浏览器知道没下完。
		if ctx.Err() == nil {
			s.Log.Warn("打包下载中断", "err", err)
		}
		panic(http.ErrAbortHandler)
	}
	return nil
}

// zipPlan 按用户当前的权限把要打包下载的内容走一遍，maxBytes 是 0 时不限总大小。没有下载权限的文件、没有解锁的密码目录不打进包里，只计数。
func (s *Server) zipPlan(r *http.Request, u *auth.User, paths []string, maxBytes int64) (*zipPlan, error) {
	roots := make([]string, len(paths))
	for i, up := range paths {
		g, err := access.Join(u, up)
		if err != nil {
			return nil, err
		}
		roots[i] = vfs.Clean(g)
	}
	return s.zipCollect(r.Context(), u, roots, zipRules{
		maxEntries: zipMaxEntries, maxBytes: maxBytes,
		// 下面单独设了密码、还没解锁的目录不打进包里（和在列表里点进去一样要密码）。
		enter: func(g string) error { return s.checkPassword(r, u, g) },
		read:  func(g string) error { return s.Access.Decide(u, g, access.Read) },
	})
}

// zipRules 是走一遍时的限制和判定。
type zipRules struct {
	maxEntries int
	maxBytes   int64                     // 0 表示不限
	enter      func(g string) error      // 能不能进这个目录
	read       func(g string) error      // 能不能把这个文件放进去
	skipped    func(g string, err error) // 略过了看得见、但进不去或者不能放进去的一项，可以为空
}

// zipCollect 把要打包的内容走一遍，roots 是选中的各项（全局路径）。
// 选中的每一项本身必须看得见、能读（目录要能进去），所在目录和目录本身的密码要已经解锁，否则整个失败；
// 往下走时，隐藏的和看不见的项直接略过，不能放进去的也略过，只计数。
func (s *Server) zipCollect(ctx context.Context, u *auth.User, roots []string, rules zipRules) (*zipPlan, error) {
	p := &zipPlan{}
	used := map[string]bool{}
	parents := map[string]bool{}
	var walk func(g, name string) error
	add := func(e zipEntry) error {
		if len(p.entries) >= rules.maxEntries {
			return errZipTooMany
		}
		if !e.dir {
			if rules.maxBytes > 0 && p.size+e.size > rules.maxBytes {
				return errZipTooBig
			}
			p.files++
			p.size += e.size
		}
		p.entries = append(p.entries, e)
		return nil
	}
	skip := func(g string, err error) {
		p.skipped++
		if rules.skipped != nil {
			rules.skipped(g, err)
		}
	}
	walk = func(g, name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		items, err := s.FS.List(ctx, g, false)
		if err != nil {
			return err
		}
		vfs.SortItems(items)
		eff := s.Meta.Resolve(g)
		for _, it := range items {
			child := path.Join(g, it.Name)
			if (!u.IsAdmin() && eff.Hidden(it.Name)) || s.FS.IsBacking(child) {
				continue
			}
			if !s.Access.CanSee(u, child) {
				continue
			}
			cn := name + "/" + it.Name
			if it.IsDir {
				if err := rules.enter(child); err != nil {
					skip(child, err)
					continue
				}
				if err := add(zipEntry{name: cn, g: child, dir: true, mtime: it.ModTime}); err != nil {
					return err
				}
				if err := walk(child, cn); err != nil {
					return err
				}
				continue
			}
			if err := rules.read(child); err != nil {
				skip(child, err)
				continue
			}
			if err := add(zipEntry{name: cn, g: child, size: it.Size, mtime: it.ModTime, hashes: it.Hashes}); err != nil {
				return err
			}
		}
		return nil
	}
	for _, g := range roots {
		if g == "/" || !s.Access.CanSee(u, g) {
			return nil, access.ErrDenied
		}
		dir := path.Dir(g)
		if !u.IsAdmin() && s.Meta.Resolve(dir).Hidden(path.Base(g)) {
			return nil, access.ErrDenied
		}
		if err := rules.enter(dir); err != nil {
			return nil, err
		}
		it, err := s.FS.Stat(ctx, g)
		if err != nil {
			return nil, err
		}
		parents[dir] = true
		// 不同目录里同名的项放进包里时加上序号，免得互相覆盖。
		name := it.Name
		if name == "" {
			name = path.Base(g)
		}
		for i := 2; used[name]; i++ {
			ext := path.Ext(it.Name)
			if it.IsDir {
				ext = ""
			}
			name = strings.TrimSuffix(path.Base(g), ext) + " (" + strconv.Itoa(i) + ")" + ext
		}
		used[name] = true
		if !it.IsDir {
			if err := rules.read(g); err != nil {
				return nil, err
			}
			if err := add(zipEntry{name: name, g: g, size: it.Size, mtime: it.ModTime, hashes: it.Hashes}); err != nil {
				return nil, err
			}
			continue
		}
		if err := rules.enter(g); err != nil {
			return nil, err
		}
		if err := add(zipEntry{name: name, g: g, dir: true, mtime: it.ModTime}); err != nil {
			return nil, err
		}
		if err := walk(g, name); err != nil {
			return nil, err
		}
	}
	// 只选了一项时用它的名字；选了一个目录里的几项时用这个目录的名字。
	switch {
	case len(roots) == 1:
		p.name = strings.TrimSuffix(p.entries[0].name, "/")
	case len(parents) == 1:
		for d := range parents {
			p.name = path.Base(d)
		}
	}
	if p.name == "" || p.name == "/" || p.name == "." {
		p.name = "download"
	}
	p.name += ".zip"
	return p, nil
}

// zipHooks 是写包的过程里要通知的事，都可以为空。
type zipHooks struct {
	start  func(e zipEntry)            // 开始写一个文件的内容
	read   func(n int64)               // 又读了多少字节
	done   func(e zipEntry)            // 写完一个文件
	failed func(e zipEntry, err error) // 一个文件打不开，跳过了
}

// writeZip 把计划里的内容写成 zip。打开失败的文件跳过，最后在包里列出来；
// 读到一半出错就整个失败，不留下一个缺了内容的包。
func (s *Server) writeZip(ctx context.Context, w io.Writer, p *zipPlan, on zipHooks) error {
	zw := zip.NewWriter(w)
	var failed []string
	for _, e := range p.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.dir {
			if _, err := zw.CreateHeader(&zip.FileHeader{Name: e.name + "/", Modified: e.mtime, Method: zip.Store}); err != nil {
				return err
			}
			continue
		}
		rc, done, err := s.openForZip(ctx, e.g)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed = append(failed, e.name)
			if on.failed != nil {
				on.failed(e, err)
			}
			continue
		}
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Modified: e.mtime, Method: zipMethod(e.name, e.size)})
		if err == nil {
			if on.start != nil { // 开始新的一个时，上一个还压着没写的才写出去
				on.start(e)
			}
			src := io.Reader(rc)
			if on.read != nil {
				src = progress{rc, on.read}
			}
			_, err = io.Copy(fw, src)
		}
		rc.Close()
		done()
		if err != nil {
			return fmt.Errorf("%s：%w", e.name, err)
		}
		if on.done != nil {
			on.done(e)
		}
	}
	if len(failed) > 0 {
		fw, err := zw.Create(zipFailedName)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(fw, "下面这些文件读取失败，没有打进包里：\r\n\r\n"+strings.Join(failed, "\r\n")+"\r\n"); err != nil {
			return err
		}
	}
	return zw.Close()
}

func (s *Server) openForZip(ctx context.Context, g string) (io.ReadCloser, func(), error) {
	rr, _, done, err := s.FS.RangeReaderFor(ctx, g)
	if err != nil {
		return nil, nil, err
	}
	rc, err := rr.ReadRange(ctx, 0, -1)
	if err != nil {
		done()
		return nil, nil, err
	}
	if rc == nil {
		done()
		return nil, nil, io.ErrUnexpectedEOF
	}
	return rc, done, nil
}

// 这些格式本身已经压缩过，再压一遍只费时间。
var zipStored = map[string]bool{
	".zip": true, ".rar": true, ".7z": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".zst": true, ".lz4": true,
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".heic": true, ".heif": true, ".avif": true, ".jxl": true,
	".mp4": true, ".m4v": true, ".mkv": true, ".mov": true, ".webm": true, ".avi": true, ".flv": true, ".wmv": true, ".ts": true,
	".mp3": true, ".m4a": true, ".aac": true, ".ogg": true, ".opus": true, ".flac": true, ".wma": true,
	".pdf": true, ".docx": true, ".xlsx": true, ".pptx": true, ".epub": true, ".apk": true, ".jar": true, ".dmg": true, ".iso": true,
}

func zipMethod(name string, size int64) uint16 {
	if size > zipDeflateMax || zipStored[strings.ToLower(path.Ext(name))] {
		return zip.Store
	}
	return zip.Deflate
}
