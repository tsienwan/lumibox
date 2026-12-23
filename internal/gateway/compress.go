package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/rescue"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// kindCompress 是把选中的内容压缩成 zip 存进网盘的任务：边读边压边写，不在本机落整个包。
const kindCompress = "compress"

// compressMaxEntries 是一个包里最多多少个文件和目录。不限总大小：不占内存，也不占本机磁盘。
const compressMaxEntries = 200000

type compressParams struct {
	V    int      `json:"v"`
	Src  []string `json:"src"` // 全局路径
	Dst  string   `json:"dst"`
	Name string   `json:"name"`
}

func (s *Server) handleCompress(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Paths []string `json:"paths"`
		Dst   string   `json:"dst"`
		Name  string   `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > 1000 {
		return badRequest("一次最多 1000 项")
	}
	p := compressParams{V: 1, Name: strings.TrimSpace(in.Name)}
	if !strings.EqualFold(path.Ext(p.Name), ".zip") {
		p.Name += ".zip"
	}
	if err := checkName(p.Name); err != nil || p.Name == ".zip" {
		return badRequest("名字不合法")
	}
	var err error
	if p.Dst, err = s.userPath(u, in.Dst, access.Write); err != nil {
		return err
	}
	if err := s.checkPassword(r, u, p.Dst); err != nil {
		return err
	}
	if err := s.Access.Decide(u, path.Join(p.Dst, p.Name), access.Write); err != nil {
		return err
	}
	// 和复制一样：内容会到另一个地方去，要有复制的权限，下面设了密码的目录要先解锁。
	for _, up := range in.Paths {
		g, err := s.userPath(u, up, access.Copy)
		if err != nil {
			return err
		}
		if err := s.checkTree(r, u, g); err != nil {
			return err
		}
		p.Src = append(p.Src, g)
	}
	title := path.Base(p.Src[0])
	if len(p.Src) > 1 {
		title += " 等 " + strconv.Itoa(len(p.Src)) + " 项"
	}
	note(r).Targets, note(r).Detail = p.Src, path.Join(p.Dst, p.Name)
	id, err := s.Tasks.Submit(kindCompress, u.ID, title+" → "+access.Strip(u, path.Join(p.Dst, p.Name)), p)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"task": id})
}

// runCompress 按创建的人现在的权限走一遍再写。程序重启之后从头来：写到一半的包接不上。
func (s *Server) runCompress(ctx context.Context, h *task.Handle) error {
	var p compressParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.Auth.UserByID(h.CreatorID)
	if err != nil || u.Disabled {
		return errors.New("创建任务的用户已经不存在或被停用")
	}
	if err := s.Access.Decide(u, p.Dst, access.Write); err != nil {
		return err
	}
	may := func(g string) error {
		if err := s.Access.Decide(u, g, access.Read); err != nil {
			return err
		}
		return s.Access.Decide(u, g, access.Copy)
	}
	plan, err := s.zipCollect(ctx, u, p.Src, zipRules{maxEntries: compressMaxEntries, enter: func(string) error { return nil }, read: may, skipped: h.Fail})
	if err != nil {
		if errors.Is(err, errZipTooMany) {
			return errors.New("要压缩的文件太多，一个包里最多 200000 个文件和目录")
		}
		return err
	}
	h.SetTotal(int64(plan.files), plan.size)

	name := p.Name
	for i := 1; ; i++ {
		if _, err := s.FS.Stat(ctx, path.Join(p.Dst, name)); errors.Is(err, driver.ErrNotFound) {
			break
		} else if err != nil {
			return err
		} else if i > 999 {
			return driver.ErrExists
		}
		name = transfer.Numbered(p.Name, i)
	}
	target := path.Join(p.Dst, name)
	if err := s.Access.Decide(u, target, access.Write); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	written := make(chan struct{})
	go func() {
		defer close(written)
		var err error
		defer func() { pw.CloseWithError(err) }()
		defer rescue.Catch("压缩", &err) // 任务只兜得住它自己的协程
		err = s.writeZip(ctx, pw, plan, zipHooks{
			read:   h.Bytes(),
			done:   func(zipEntry) { h.AddDone(1, 0) },
			failed: func(e zipEntry, err error) { h.Fail(e.g, err) },
		})
	}()
	_, err = s.FS.Put(ctx, p.Dst, driver.Upload{Name: name, Size: -1, ModTime: time.Now(), Reader: pr})
	pr.CloseWithError(context.Canceled) // 没写完就停了的，让压缩那边也停
	<-written
	if err != nil {
		return err
	}
	h.SetResult(name)
	s.changed(target)
	return nil
}
