// Package s3 是 S3 兼容对象存储的驱动（AWS、MinIO、R2、OSS、COS 等）。
// 对象存储没有真正的目录：以“/”结尾的空对象当作目录标记，公共前缀当作目录。
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是 S3 存储的配置。
type Config struct {
	Endpoint  string `json:"endpoint" label:"服务地址" help:"例如 https://s3.example.com，不带存储桶名" required:"true"`
	Region    string `json:"region" label:"区域" default:"us-east-1"`
	Bucket    string `json:"bucket" label:"存储桶" required:"true"`
	Prefix    string `json:"prefix" label:"根目录" help:"只显示这个前缀下的内容，留空表示整个存储桶"`
	AccessKey string `json:"access_key" label:"Access Key" secret:"true" required:"true"`
	SecretKey string `json:"secret_key" label:"Secret Key" secret:"true" required:"true"`
	PathStyle bool   `json:"path_style" label:"路径风格访问" help:"MinIO 等自建服务通常要打开"`
	Presign   bool   `json:"presign" label:"下载时跳转到预签名地址" help:"关掉后由服务器代理下载" default:"true"`
	LinkTTL   int    `json:"link_ttl" label:"预签名有效期（分钟）" default:"60"`
	// virtualHost 由服务商预设设置：存储桶名放在域名里（阿里云 OSS、腾讯云 COS 等要求这样）。
	virtualHost bool
	// r2Account、r2Token 由 Cloudflare R2 预设设置：填了用量查询令牌时用来查账户的用量。
	r2Account, r2Token string
}

func init() {
	driver.Register(driver.Info{
		Slug: "s3", Name: "S3 兼容对象存储", Category: driver.CategoryObject, Config: Config{}, Trash: driver.TrashCopy,
		New: func() driver.Driver { return &S3{} },
	})
}

// S3 是 S3 驱动。
type S3 struct {
	cfg    Config
	client *minio.Client
	http   *http.Client
	prefix string // 规范化后的前缀：空或以 / 结尾，不以 / 开头
}

// Init 建立客户端并确认存储桶可访问。
func (s *S3) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&s.cfg); err != nil {
		return err
	}
	s.http = env.HTTP()
	u, err := url.Parse(strings.TrimSpace(s.cfg.Endpoint))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("服务地址要写成 https://主机名 的形式")
	}
	lookup := minio.BucketLookupAuto
	if s.cfg.virtualHost {
		lookup = minio.BucketLookupDNS
	}
	if s.cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}
	s.client, err = minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(s.cfg.AccessKey, s.cfg.SecretKey, ""),
		Secure:       u.Scheme == "https",
		Region:       s.cfg.Region,
		BucketLookup: lookup,
		Transport:    env.HTTP().Transport,
	})
	if err != nil {
		return err
	}
	s.prefix = strings.Trim(s.cfg.Prefix, "/")
	if s.prefix != "" {
		s.prefix += "/"
	}
	if s.cfg.LinkTTL <= 0 {
		s.cfg.LinkTTL = 60
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ok, err := s.client.BucketExists(cctx, s.cfg.Bucket)
	if err != nil {
		return fmt.Errorf("访问存储桶失败：%s", minioMsg(err))
	}
	if !ok {
		return errors.New("存储桶不存在")
	}
	return nil
}

// Close 无需释放。
func (s *S3) Close() error { return nil }

// key 把存储内路径变成对象键（不带开头的 /）。
func (s *S3) key(p string) string {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	return s.prefix + p
}

func (s *S3) dirKey(p string) string {
	k := s.key(p)
	if k != "" && !strings.HasSuffix(k, "/") {
		k += "/"
	}
	return k
}

func minioMsg(err error) string {
	var er minio.ErrorResponse
	if errors.As(err, &er) && er.Message != "" {
		return er.Code + "：" + er.Message
	}
	return err.Error()
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	var er minio.ErrorResponse
	if errors.As(err, &er) && (er.Code == "NoSuchKey" || er.StatusCode == 404) {
		return driver.ErrNotFound
	}
	return errors.New(minioMsg(err))
}

// List 列出目录：公共前缀是子目录，对象是文件。
func (s *S3) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	pfx := s.dirKey(dir.Path)
	var out []driver.Entry
	for obj := range s.client.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: pfx}) {
		if obj.Err != nil {
			return nil, mapErr(obj.Err)
		}
		name := strings.TrimPrefix(obj.Key, pfx)
		if name == "" {
			continue // 目录标记本身
		}
		if strings.HasSuffix(name, "/") {
			out = append(out, driver.Entry{Name: strings.TrimSuffix(name, "/"), IsDir: true})
			continue
		}
		e := driver.Entry{Name: name, Size: obj.Size, ModTime: obj.LastModified}
		if etag := strings.Trim(obj.ETag, `"`); etag != "" && !strings.Contains(etag, "-") {
			e.Hashes = map[string]string{"md5": etag}
		}
		out = append(out, e)
	}
	return out, nil
}

// Stat 取单个对象；目录用“有没有以它为前缀的对象”判断。
func (s *S3) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	if path.Clean("/"+obj.Path) == "/" {
		return driver.Entry{IsDir: true}, nil
	}
	name := path.Base(obj.Path)
	info, err := s.client.StatObject(ctx, s.cfg.Bucket, s.key(obj.Path), minio.StatObjectOptions{})
	if err == nil {
		return driver.Entry{Name: name, Size: info.Size, ModTime: info.LastModified}, nil
	}
	if !errors.Is(mapErr(err), driver.ErrNotFound) {
		return driver.Entry{}, mapErr(err)
	}
	// 目录标记对象（以 / 结尾的空对象）：有些服务（例如 SeaweedFS）的空目录只能这样找到。
	if s.hasMarker(ctx, obj.Path) {
		return driver.Entry{Name: name, IsDir: true}, nil
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for o := range s.client.ListObjects(cctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: s.dirKey(obj.Path), MaxKeys: 1}) {
		if o.Err != nil {
			return driver.Entry{}, mapErr(o.Err)
		}
		return driver.Entry{Name: name, IsDir: true}, nil
	}
	return driver.Entry{}, driver.ErrNotFound
}

// Open 能跳转时返回预签名地址，否则返回按范围读取的 Reader。
func (s *S3) Open(ctx context.Context, file driver.Ref, opt driver.OpenOptions) (*driver.Link, error) {
	key := s.key(file.Path)
	info, err := s.client.StatObject(ctx, s.cfg.Bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	link := &driver.Link{Size: info.Size, ModTime: info.LastModified}
	if s.cfg.Presign && opt.Redirect {
		ttl := time.Duration(s.cfg.LinkTTL) * time.Minute
		params := url.Values{}
		params.Set("response-content-disposition", contentDisposition(path.Base(file.Path)))
		u, err := s.client.PresignedGetObject(ctx, s.cfg.Bucket, key, ttl, params)
		if err != nil {
			return nil, mapErr(err)
		}
		link.URL = u.String()
		link.Expires = time.Now().Add(ttl)
		return link, nil
	}
	bucket, client := s.cfg.Bucket, s.client
	link.Reader = driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
		o := minio.GetObjectOptions{}
		if off > 0 || length >= 0 {
			end := int64(0)
			if length >= 0 {
				end = off + length - 1
			}
			if err := o.SetRange(off, end); err != nil {
				return nil, err
			}
		}
		obj, err := client.GetObject(ctx, bucket, key, o)
		if err != nil {
			return nil, mapErr(err)
		}
		return obj, nil
	})
	return link, nil
}

// contentDisposition 让浏览器用原文件名保存（RFC 5987 编码，兼容中文名）。
func contentDisposition(name string) string {
	return "attachment; filename*=UTF-8''" + url.PathEscape(name)
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) {
		return errors.New("名字不合法")
	}
	return nil
}

// Mkdir 写一个以 / 结尾的空对象作为目录标记。
func (s *S3) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := validName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(parent.Path, name)
	if _, err := s.Stat(ctx, driver.Ref{Path: p}); err == nil {
		return driver.Entry{}, driver.ErrExists
	}
	_, err := s.client.PutObject(ctx, s.cfg.Bucket, s.dirKey(p), strings.NewReader(""), 0, minio.PutObjectOptions{})
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return driver.Entry{Name: name, IsDir: true, ModTime: time.Now()}, nil
}

// Rename 对象存储不能原地改名：复制到新键再删除旧键；目录要逐个对象处理。
func (s *S3) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := validName(newName); err != nil {
		return driver.Entry{}, err
	}
	return s.moveTo(ctx, obj.Path, path.Join(path.Dir(obj.Path), newName))
}

// Move 移动到同一存储的另一个目录。
func (s *S3) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return s.moveTo(ctx, obj.Path, path.Join(dstDir.Path, path.Base(obj.Path)))
}

func (s *S3) moveTo(ctx context.Context, src, dst string) (driver.Entry, error) {
	if _, err := s.Stat(ctx, driver.Ref{Path: dst}); err == nil {
		return driver.Entry{}, driver.ErrExists
	}
	e, err := s.Stat(ctx, driver.Ref{Path: src})
	if err != nil {
		return driver.Entry{}, err
	}
	if !e.IsDir {
		if err := s.copyKey(ctx, s.key(src), s.key(dst)); err != nil {
			return driver.Entry{}, err
		}
		if err := s.client.RemoveObject(ctx, s.cfg.Bucket, s.key(src), minio.RemoveObjectOptions{}); err != nil {
			return driver.Entry{}, mapErr(err)
		}
		e.Name = path.Base(dst)
		return e, nil
	}
	sp, dp := s.dirKey(src), s.dirKey(dst)
	marker := s.hasMarker(ctx, src)
	for o := range s.client.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: sp, Recursive: true}) {
		if o.Err != nil {
			return driver.Entry{}, mapErr(o.Err)
		}
		to := dp + strings.TrimPrefix(o.Key, sp)
		if strings.HasSuffix(o.Key, "/") {
			// 目录标记不复制（有的服务把它当真目录，复制会失败），在新位置重新写一个。
			if _, err := s.client.PutObject(ctx, s.cfg.Bucket, to, strings.NewReader(""), 0, minio.PutObjectOptions{}); err != nil {
				return driver.Entry{}, mapErr(err)
			}
			continue
		}
		if err := s.copyKey(ctx, o.Key, to); err != nil {
			return driver.Entry{}, err
		}
	}
	if marker {
		// 有的服务在递归列表里不返回目录标记，单独补一个。
		if _, err := s.client.PutObject(ctx, s.cfg.Bucket, dp, strings.NewReader(""), 0, minio.PutObjectOptions{}); err != nil {
			return driver.Entry{}, mapErr(err)
		}
	}
	if err := s.removePrefix(ctx, sp); err != nil {
		return driver.Entry{}, err
	}
	return driver.Entry{Name: path.Base(dst), IsDir: true, ModTime: time.Now()}, nil
}

// hasMarker 报告目录标记对象是否存在。
func (s *S3) hasMarker(ctx context.Context, p string) bool {
	_, err := s.client.StatObject(ctx, s.cfg.Bucket, s.dirKey(p), minio.StatObjectOptions{})
	return err == nil
}

func (s *S3) copyKey(ctx context.Context, from, to string) error {
	_, err := s.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: s.cfg.Bucket, Object: to},
		minio.CopySrcOptions{Bucket: s.cfg.Bucket, Object: from})
	return mapErr(err)
}

func (s *S3) removePrefix(ctx context.Context, pfx string) error {
	objs := make(chan minio.ObjectInfo)
	errc := make(chan error, 1)
	go func() {
		defer close(objs)
		for o := range s.client.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: pfx, Recursive: true}) {
			if o.Err != nil {
				errc <- o.Err
				return
			}
			objs <- o
		}
	}()
	for r := range s.client.RemoveObjects(ctx, s.cfg.Bucket, objs, minio.RemoveObjectsOptions{}) {
		if r.Err != nil {
			return mapErr(r.Err)
		}
	}
	select {
	case err := <-errc:
		return mapErr(err)
	default:
	}
	// 目录标记本身可能不在递归列表里，单独删一次（不存在时不报错）。
	if strings.HasSuffix(pfx, "/") {
		if err := s.client.RemoveObject(ctx, s.cfg.Bucket, pfx, minio.RemoveObjectOptions{}); err != nil && !errors.Is(mapErr(err), driver.ErrNotFound) {
			return mapErr(err)
		}
	}
	return nil
}

// Remove 删除文件或整个目录。
func (s *S3) Remove(ctx context.Context, obj driver.Ref) error {
	if path.Clean("/"+obj.Path) == "/" {
		return errors.New("不能删除存储的根目录")
	}
	e, err := s.Stat(ctx, obj)
	if err != nil {
		return err
	}
	if e.IsDir {
		return s.removePrefix(ctx, s.dirKey(obj.Path))
	}
	return mapErr(s.client.RemoveObject(ctx, s.cfg.Bucket, s.key(obj.Path), minio.RemoveObjectOptions{}))
}

// Put 上传；大小未知时由客户端库自动分片。
func (s *S3) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := validName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(dir.Path, up.Name)
	if !up.Overwrite {
		if _, err := s.Stat(ctx, driver.Ref{Path: p}); err == nil {
			return driver.Entry{}, driver.ErrExists
		}
	}
	info, err := s.client.PutObject(ctx, s.cfg.Bucket, s.key(p), up.Reader, up.Size, minio.PutObjectOptions{})
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return driver.Entry{Name: up.Name, Size: info.Size, ModTime: time.Now()}, nil
}
