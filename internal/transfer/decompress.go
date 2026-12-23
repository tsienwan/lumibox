package transfer

import (
	"context"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/archive"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/task"
)

// KindDecompress 是解压任务。
const KindDecompress = "decompress"

// DecompressParams 是解压任务的参数（全局路径）。
type DecompressParams struct {
	V        int    `json:"v"`
	Archive  string `json:"archive"`
	Dst      string `json:"dst"`
	NewDir   bool   `json:"new_dir"`  // 解压到以压缩包命名的新目录
	Conflict string `json:"conflict"` // skip / overwrite / rename
}

// RegisterDecompress 注册解压任务。
func (s *Service) RegisterDecompress(m *task.Manager, workers int) {
	m.Register(KindDecompress, workers, s.runDecompress)
}

func archiveBase(name string) string {
	n := name
	for _, ext := range []string{".tar.gz", ".tar.bz2", ".tgz", ".tbz2", ".zip", ".7z", ".rar", ".tar", ".cbz", ".cbr"} {
		if strings.HasSuffix(strings.ToLower(n), ext) {
			return n[:len(n)-len(ext)]
		}
	}
	return n
}

func (s *Service) runDecompress(ctx context.Context, h *task.Handle) error {
	var p DecompressParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.creator(h)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Archive, access.Archive); err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Archive, access.Read); err != nil {
		return err
	}
	dst := p.Dst
	if err := s.Access.Decide(u, dst, access.Write); err != nil {
		return err
	}
	if p.NewDir {
		name := archiveBase(path.Base(p.Archive))
		if err := s.mkdirChecked(ctx, u, dst, name); err != nil {
			return err
		}
		dst = path.Join(dst, name)
	}
	if err := s.Access.Decide(u, dst, access.Write); err != nil {
		return err
	}
	rr, size, done, err := s.FS.RangeReaderFor(ctx, p.Archive)
	if err != nil {
		return err
	}
	defer done()
	skip, _ := strconv.ParseInt(h.Checkpoint(), 10, 64)
	var n int64
	made := map[string]bool{}
	mkdirs := func(dir string) error {
		rel := strings.TrimPrefix(dir, dst)
		cur := dst
		for _, seg := range strings.Split(strings.Trim(rel, "/"), "/") {
			if seg == "" {
				continue
			}
			next := path.Join(cur, seg)
			if !made[next] {
				if err := s.mkdirChecked(ctx, u, cur, seg); err != nil {
					return err
				}
				made[next] = true
			}
			cur = next
		}
		return nil
	}
	return archive.Walk(ctx, rr, size, path.Base(p.Archive), func(e archive.Entry, open func() (io.ReadCloser, error)) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n++
		if n <= skip {
			return nil
		}
		target := path.Join(dst, e.Path)
		if !strings.HasPrefix(target, dst+"/") {
			h.Fail(e.Path, errors.New("路径不合法"))
			return nil
		}
		if archive.Depth(e.Path) > archive.MaxDepth {
			h.Fail(e.Path, errors.New("目录层数太多"))
			return nil
		}
		if e.IsDir {
			if err := mkdirs(target); err != nil {
				h.Fail(e.Path, err)
			}
		} else if err := mkdirs(path.Dir(target)); err != nil {
			h.Fail(e.Path, err)
		} else {
			name := path.Base(target)
			overwrite := false
			if _, err := s.FS.Stat(ctx, target); err == nil {
				switch p.Conflict {
				case ConflictOverwrite:
					overwrite = true
				case ConflictRename:
					name = s.freeName(ctx, path.Dir(target), name)
				default:
					h.AddDone(1, e.Size)
					return nil
				}
			}
			if err := s.checkTarget(u, path.Join(path.Dir(target), name), overwrite); err != nil {
				h.Fail(e.Path, err)
				return nil
			}
			rc, err := open()
			if err != nil {
				h.Fail(e.Path, err)
				return nil
			}
			_, err = s.FS.Put(ctx, path.Dir(target), driver.Upload{Name: name, Size: e.Size, ModTime: e.ModTime, Overwrite: overwrite,
				Reader: &counter{r: rc, add: h.Bytes()}})
			rc.Close()
			if err != nil {
				h.Fail(e.Path, err)
				return nil
			}
		}
		h.AddDone(1, 0)
		if n%20 == 0 {
			h.SaveCheckpoint(strconv.FormatInt(n, 10))
		}
		return nil
	})
}
