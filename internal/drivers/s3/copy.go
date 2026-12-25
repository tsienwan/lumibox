package s3

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"golang.org/x/sync/errgroup"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 对象存储没有改名：改名、移动、复制都是让服务端把对象复制到新的键，改名、移动再删掉旧的。内容不经过本机。
//
// 顺序是全部复制好、核对过大小，才开始删旧的：
//   - 复制到一半失败或被取消：把已经复制过去的删掉，回到没动过的样子，可以直接再来一次；
//   - 删旧的时候失败：新的已经齐了，不再往回撤，在错误里说明旧的还剩一些；
//   - 程序被强行结束：两边都可能有一部分，上层记着是自己做到一半的，下次带上 resume 接着做。

// 单次复制（CopyObject）最大 5 GiB，而且有的服务要全部复制完才回话，太大了会等到超时。
// 超过 copyOnce 的改成分段复制，每段 copyPart 字节。测试里调小。
var (
	copyOnce int64 = 1 << 30
	copyPart int64 = 256 << 20
)

// maxParts 是一次分段上传最多几段。
const maxParts = 10000

var (
	errChanged = errors.New("复制的时候源文件被改过，请再试一次")
	errBadCopy = errors.New("存储服务说复制好了，但新位置上的内容不完整，旧的没有删")
	errInUse   = errors.New("无法确认新位置上的同名文件是之前的副本，两份都已保留。请核对后重试")
	errAdded   = errors.New("已经全部搬过去，但这期间旧文件夹里又有存进来或改过的文件，它们还留在旧文件夹里")
)

// relocation 说明一次复制怎么做。
type relocation struct {
	move   bool              // 复制好之后删掉旧的
	inside map[string]string // 目录里面跟着改的名字：相对路径 → 新名字
	resume bool              // 接着做上次被强行打断的：新位置上已有的是那时复制过去的
}

// name 返回目录里的 rel 在新位置上的相对路径。
func (o relocation) name(rel string) string {
	if len(o.inside) == 0 {
		return rel
	}
	seg, old := strings.Split(rel, "/"), ""
	for i, n := range seg {
		old = path.Join(old, n)
		if to, ok := o.inside[old]; ok && n != "" {
			seg[i] = to
		}
	}
	return strings.Join(seg, "/")
}

// detached 返回不跟着 ctx 取消的 ctx，收尾用：取消时也要收拾干净，删旧的删到一半也不能停。
func detached(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// relocate 把文件或目录 src 整个复制成 dst（存储内路径）。
func (s *S3) relocate(ctx context.Context, src, dst string, o relocation) (driver.Entry, error) {
	src, dst = path.Clean("/"+src), path.Clean("/"+dst)
	if dst != src && strings.HasPrefix(dst+"/", strings.TrimSuffix(src, "/")+"/") {
		return driver.Entry{}, errors.New("不能复制或移动到它自己里面")
	}
	there, err := s.Stat(ctx, driver.Ref{Path: dst})
	if err == nil && (!o.resume || dst == src) {
		return driver.Entry{}, driver.ErrExists
	}
	if err != nil && !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err // 不知道那里有没有东西时不能往上写
	}
	placed := err == nil
	if placed && len(o.inside) > 0 && !there.IsDir {
		return driver.Entry{}, errInUse // 要改里面的名字，目标却被同名文件占着
	}
	e, err := s.Stat(ctx, driver.Ref{Path: src})
	if errors.Is(err, driver.ErrNotFound) && placed {
		return there, nil // 上次其实已经做完了
	}
	if err != nil {
		return driver.Entry{}, err
	}
	if (placed && e.IsDir != there.IsDir) || (len(o.inside) > 0 && !e.IsDir) {
		return driver.Entry{}, errInUse
	}
	if e.IsDir {
		e.ModTime = time.Now()
		err = s.relocateDir(ctx, s.dirKey(src), s.dirKey(dst), s.hasMarker(ctx, src), o)
	} else {
		err = s.relocateFile(ctx, s.key(src), s.key(dst), o)
	}
	if err != nil {
		return driver.Entry{}, err
	}
	e.Name = path.Base(dst)
	return e, nil
}

func (s *S3) relocateFile(ctx context.Context, from, to string, o relocation) error {
	src, err := s.head(ctx, from)
	if err != nil {
		return mapErr(err)
	}
	had := false
	if o.resume {
		if had, err = s.resumable(ctx, src, to); err != nil {
			return err
		}
	}
	if !had {
		if err := s.copyKey(ctx, src, to); err != nil {
			return err
		}
	}
	if !o.move {
		return nil
	}
	ctx, cancel := detached(ctx, 5*time.Minute)
	defer cancel()
	if got, err := s.head(ctx, to); err != nil || got.Size != src.Size {
		return driver.Partial(errBadCopy)
	} else if had && !sameCopy(src, got) {
		return driver.Partial(errInUse) // 重启前的副本被替换，不能再删源文件
	}
	switch now, err := s.head(ctx, from); {
	case errors.Is(mapErr(err), driver.ErrNotFound):
		return nil // 这期间被别人删了
	case err != nil:
		return driver.Partial(mapErr(err)) // 不知道旧的还在不在，两边都不动
	case now.ETag != src.ETag:
		if had {
			return driver.Partial(errChanged) // 旧内容可能只剩重启前那份副本，不能撤掉
		}
		return s.takeBack(ctx, to, errChanged)
	}
	if err := s.client.RemoveObject(ctx, s.cfg.Bucket, from, minio.RemoveObjectOptions{}); err != nil {
		// 也可能是删掉了、回话时才断的：旧的确实还在，才能把新的撤掉。
		_, still := s.head(ctx, from)
		if errors.Is(mapErr(still), driver.ErrNotFound) {
			return nil
		}
		if still != nil || had { // 只能撤掉本次复制出来的对象
			return driver.Partial(mapErr(err))
		}
		return s.takeBack(ctx, to, mapErr(err))
	}
	return nil
}

// sameCopy 判断重启后遇到的同名对象能不能当作之前的副本。只看大小可能误删同样大小的另一份内容。
// 分段复制、服务端加密都可能让相同内容的 ETag 不同。无法确认时两份都保留。
func sameCopy(src, dst minio.ObjectInfo) bool {
	return src.Size == dst.Size && src.ETag != "" && src.ETag == dst.ETag
}

// resumable 报告上次被打断之前 src 是不是已经复制成 to 了；没有时清掉那时没做完的分段上传。
func (s *S3) resumable(ctx context.Context, src minio.ObjectInfo, to string) (bool, error) {
	got, err := s.head(ctx, to)
	switch {
	case err == nil && sameCopy(src, got):
		return true, nil
	case err == nil:
		return false, errInUse
	case !errors.Is(mapErr(err), driver.ErrNotFound):
		return false, mapErr(err)
	}
	if src.Size > copyOnce {
		if err := s.client.RemoveIncompleteUpload(ctx, s.cfg.Bucket, to); err != nil {
			s.log.Warn("没能清掉上次没做完的分段上传", "err", minioMsg(err))
		}
	}
	return false, nil
}

func (s *S3) relocateDir(ctx context.Context, from, to string, marker bool, o relocation) error {
	objs, err := s.list(ctx, from)
	if err != nil {
		return err
	}
	want := make(map[string]int64, len(objs)) // 新位置上应该有的 → 大小
	for _, ob := range objs {
		want[to+o.name(strings.TrimPrefix(ob.Key, from))] = ob.Size
	}
	if len(want) != len(objs) {
		return driver.ErrExists // 两个文件改成了同一个名字
	}
	have := map[string]minio.ObjectInfo{}
	keep := false // 新位置上有旧位置没有的：上次已经删到一半，不能再撤回去
	if o.resume {
		there, err := s.list(ctx, to)
		if err != nil {
			return err
		}
		for _, ob := range there {
			have[ob.Key] = ob
			if _, ok := want[ob.Key]; !ok && !strings.HasSuffix(ob.Key, "/") {
				keep = true
			}
		}
	}
	var made []string
	undo := func(err error) error {
		if keep {
			return driver.Partial(err)
		}
		if len(made) == 0 {
			return err
		}
		ctx, cancel := detached(ctx, 10*time.Minute)
		defer cancel()
		if e := s.removeKeys(ctx, made); e != nil {
			s.log.Warn("没能删掉复制到一半的内容", "err", e)
			return driver.Partial(fmt.Errorf("没有做完，旧的都还在，但新位置上复制了一半的没能清掉，请先删掉它再试：%w", err))
		}
		return err
	}
	for _, ob := range objs {
		key := to + o.name(strings.TrimPrefix(ob.Key, from))
		existing, had := have[key]
		switch {
		case had && strings.HasSuffix(ob.Key, "/"):
			continue
		case strings.HasSuffix(ob.Key, "/"):
			// 目录标记不复制（有的服务把它当真目录，复制会失败），在新位置重新写一个。
			made = append(made, key)
			err = s.mark(ctx, key)
		case had && !sameCopy(ob, existing):
			err = errInUse
		case had:
			continue // 重启前已有的文件不能算进这一次的回滚清单
		default:
			done := false
			if o.resume {
				done, err = s.resumable(ctx, ob, key)
				if done {
					have[key] = ob // 列表没有、单独查到的副本也要在删旧前再核对
				}
			}
			if err == nil && !done {
				err = s.copyKey(ctx, ob, key)
				if err == nil {
					made = append(made, key)
				}
			}
		}
		if err != nil {
			return undo(err)
		}
	}
	if _, exists := have[to]; marker && !exists {
		// 有的服务在递归列表里不返回目录标记，单独补一个。
		made = append(made, to)
		if err := s.mark(ctx, to); err != nil {
			return undo(err)
		}
	}
	if !o.move {
		return nil
	}
	there, err := s.list(ctx, to)
	if err != nil {
		return undo(err)
	}
	got := make(map[string]int64, len(there))
	for _, ob := range there {
		if previous, ok := have[ob.Key]; ok && !strings.HasSuffix(ob.Key, "/") {
			if _, moving := want[ob.Key]; moving && !sameCopy(previous, ob) {
				return driver.Partial(errInUse)
			}
		}
		got[ob.Key] = ob.Size
	}
	for key, size := range want {
		if n, ok := got[key]; !strings.HasSuffix(key, "/") && (!ok || n != size) {
			return undo(errBadCopy)
		}
	}
	if err := ctx.Err(); err != nil {
		return undo(err)
	}
	return s.removeMoved(ctx, from, objs)
}

// removeMoved 删掉已经搬走的 objs。只删列出来还和搬的时候一样的：这期间存进来、改过的没有搬过去，删了就没了。
func (s *S3) removeMoved(ctx context.Context, from string, objs []minio.ObjectInfo) error {
	ctx, cancel := detached(ctx, 30*time.Minute)
	defer cancel()
	was := make(map[string]string, len(objs))
	for _, ob := range objs {
		was[ob.Key] = ob.ETag
	}
	var failed error
	for range 3 {
		now, err := s.list(ctx, from)
		if err != nil {
			failed = err
			continue
		}
		var gone []string
		added := false
		for _, ob := range now {
			if tag, ok := was[ob.Key]; strings.HasSuffix(ob.Key, "/") || ok && tag == ob.ETag {
				gone = append(gone, ob.Key)
			} else {
				added = true
			}
		}
		if added {
			gone = dropMarkers(gone)
		} else {
			gone = append(gone, from) // 目录标记可能不在列表里；没有也不算错
		}
		if failed = s.removeKeys(ctx, gone); failed == nil {
			if added {
				return driver.Partial(errAdded)
			}
			return nil
		}
	}
	return driver.Partial(fmt.Errorf("已经全部复制过去，但旧的没有删干净。新的是完整的，旧的可以删掉：%w", failed))
}

// dropMarkers 去掉目录标记，只留文件。
func dropMarkers(keys []string) []string {
	out := keys[:0]
	for _, k := range keys {
		if !strings.HasSuffix(k, "/") {
			out = append(out, k)
		}
	}
	return out
}

// copyKey 在服务端把 src 复制成 to。失败时 to 那里什么都不留。
func (s *S3) copyKey(ctx context.Context, src minio.ObjectInfo, to string) error {
	if src.Size > copyOnce {
		return s.copyParts(ctx, src.Key, to)
	}
	_, err := s.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: s.cfg.Bucket, Object: to},
		minio.CopySrcOptions{Bucket: s.cfg.Bucket, Object: src.Key})
	if err == nil {
		return nil
	}
	if er := (minio.ErrorResponse{}); !errors.As(err, &er) {
		// 连接断了或者被取消：服务端可能已经复制好了。
		ctx, cancel := detached(ctx, time.Minute)
		defer cancel()
		if got, e := s.head(ctx, to); e == nil && sameCopy(src, got) {
			return s.takeBack(ctx, to, mapErr(err))
		}
	}
	return mapErr(err)
}

// copyParts 用分段上传在服务端复制一个大对象。没做成时放弃这次上传，已经复制的段由服务端清掉。
//
// 不用 minio-go 的 ComposeObject：它丢掉内容类型、最后一步失败时不放弃上传、每段大小可能差一个字节（R2 不接受），
// 中途源文件换了内容也不会发现。
func (s *S3) copyParts(ctx context.Context, from, to string) error {
	bucket, core := s.cfg.Bucket, minio.Core{Client: s.client}
	src, err := s.head(ctx, from)
	if err != nil {
		return mapErr(err)
	}
	opt := minio.PutObjectOptions{
		ContentType: src.ContentType, ContentEncoding: src.Metadata.Get("Content-Encoding"),
		ContentDisposition: src.Metadata.Get("Content-Disposition"), ContentLanguage: src.Metadata.Get("Content-Language"),
		CacheControl: src.Metadata.Get("Cache-Control"), Expires: src.Expires, UserMetadata: src.UserMetadata,
	}
	if src.UserTagCount > 0 {
		tags, err := s.client.GetObjectTagging(ctx, bucket, from, minio.GetObjectTaggingOptions{})
		if err != nil {
			return mapErr(err)
		}
		opt.UserTags = tags.ToMap()
	}
	id, err := core.NewMultipartUpload(ctx, bucket, to, opt)
	if err != nil {
		return mapErr(err)
	}
	abort := func() error {
		ctx, cancel := detached(ctx, time.Minute)
		defer cancel()
		err := core.AbortMultipartUpload(ctx, bucket, to, id)
		if err != nil && minio.ToErrorResponse(err).Code != "NoSuchUpload" {
			s.log.Warn("没能放弃分段上传，存储桶里可能留下没用的分段", "err", minioMsg(err))
		}
		return err
	}
	size := max(copyPart, (src.Size+maxParts-1)/maxParts) // 除最后一段外都一样大
	parts := make([]minio.CompletePart, (src.Size+size-1)/size)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(s.conc)
	for i := range parts {
		off := int64(i) * size
		g.Go(func() error {
			p, err := core.CopyObjectPart(gctx, bucket, from, bucket, to, id, i+1, off, min(size, src.Size-off), nil)
			if err == nil && p.ETag == "" {
				err = errors.New("存储服务没有复制成功") // 有的服务回 200，正文里却是错误
			}
			parts[i] = p
			return err
		})
	}
	if err := g.Wait(); err != nil {
		abort()
		return mapErr(err)
	}
	if now, err := s.head(ctx, from); err != nil || now.ETag != src.ETag {
		abort()
		if err != nil {
			return mapErr(err)
		}
		return errChanged
	}
	if _, err := core.CompleteMultipartUpload(ctx, bucket, to, id, parts, minio.PutObjectOptions{}); err != nil {
		if minio.ToErrorResponse(abort()).Code == "NoSuchUpload" {
			// 这次上传已经没了：合并其实做成了，回话时才断的。
			ctx, cancel := detached(ctx, time.Minute)
			defer cancel()
			if got, e := s.head(ctx, to); e == nil && got.Size == src.Size {
				return nil
			}
		}
		return mapErr(err)
	}
	return nil
}

func (s *S3) head(ctx context.Context, key string) (minio.ObjectInfo, error) {
	return s.client.StatObject(ctx, s.cfg.Bucket, key, minio.StatObjectOptions{})
}

// mark 写一个目录标记。
func (s *S3) mark(ctx context.Context, key string) error {
	_, err := s.client.PutObject(ctx, s.cfg.Bucket, key, strings.NewReader(""), 0, minio.PutObjectOptions{})
	return mapErr(err)
}

// takeBack 撤掉刚复制过去的一个对象，返回 err。
func (s *S3) takeBack(ctx context.Context, key string, err error) error {
	if e := s.client.RemoveObject(ctx, s.cfg.Bucket, key, minio.RemoveObjectOptions{}); e != nil {
		s.log.Warn("没能删掉复制到一半的内容", "err", minioMsg(e))
		return driver.Partial(err)
	}
	return err
}

// list 列出前缀下的全部对象。
func (s *S3) list(ctx context.Context, pfx string) ([]minio.ObjectInfo, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out []minio.ObjectInfo
	for o := range s.client.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: pfx, Recursive: true}) {
		if o.Err != nil {
			return nil, mapErr(o.Err)
		}
		out = append(out, o)
	}
	return out, ctx.Err()
}

// removeKeys 批量删除；本来就不在的不算错。
func (s *S3) removeKeys(ctx context.Context, keys []string) error {
	objs := make(chan minio.ObjectInfo, len(keys))
	for _, k := range keys {
		objs <- minio.ObjectInfo{Key: k}
	}
	close(objs)
	var first error
	for r := range s.client.RemoveObjects(ctx, s.cfg.Bucket, objs, minio.RemoveObjectsOptions{}) {
		if err := mapErr(r.Err); err != nil && first == nil && !errors.Is(err, driver.ErrNotFound) {
			first = err
		}
	}
	return first
}
