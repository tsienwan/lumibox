// Package driver 定义存储驱动的接口。
//
// 必需的只有 Driver：初始化、列目录、取链接。写操作是一组可选的小接口，用类型断言探测。
// 驱动不 import 任何上层包；需要的东西（配置、凭据、HTTP 客户端、日志）都从 Env 拿。
package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"time"
)

// ErrNotSupported 表示驱动不支持这个操作，请上层兜底（例如跨目录移动改成复制再删除）。
var ErrNotSupported = errors.New("这个存储不支持该操作")

// ErrNotFound 表示对象不存在。
var ErrNotFound = errors.New("文件或目录不存在")

// ErrExists 表示目标已经存在。
var ErrExists = errors.New("目标已经存在")

// ErrPartial 表示改名、移动没做完，新位置上已经有一部分内容（见 Partial）。
var ErrPartial = errors.New("只做完了一部分")

// Partial 在 err 上注明新位置上已经有内容了：上层要把那里的目录密码、拒绝规则留着。错误信息不变。
func Partial(err error) error { return partial{err} }

type partial struct{ error }

func (p partial) Unwrap() error        { return p.error }
func (p partial) Is(target error) bool { return target == ErrPartial }

// LeftAs 是覆盖到一半的错误：旧文件已经删掉（或者说不准删没删），新的又没能改成原来的名字。这时临时文件可能是唯一的一份内容，
// 驱动要留着它，用这条错误告诉用户它叫什么。不包住 err：包住“不存在”这类的，上层会按那一类去处理。
func LeftAs(name string, err error) error {
	return fmt.Errorf("没能换上新文件，旧文件可能已经删掉了。新内容留在同一个目录里，名字是 %s：%v", name, err)
}

// Driver 是所有驱动必须实现的最小接口。
type Driver interface {
	// Init 读取配置、登录、校验。失败时存储显示为“出错”，不影响别的存储。
	Init(ctx context.Context, env Env) error
	Close() error
	// List 列出目录。dir.Path 是存储内的路径，以 / 开头。
	List(ctx context.Context, dir Ref) ([]Entry, error)
	// Open 取文件的访问方式：可以直接访问的 URL，或者一个 RangeReader。
	Open(ctx context.Context, file Ref, opt OpenOptions) (*Link, error)
}

// Ref 是驱动内部的定位：路径总是有；按 ID 定位的网盘额外带 ID。
type Ref struct {
	Path string
	ID   string
}

// Entry 是目录里的一项。
type Entry struct {
	Name    string            `json:"name"`
	Size    int64             `json:"size"`
	ModTime time.Time         `json:"mtime"`
	IsDir   bool              `json:"is_dir"`
	ID      string            `json:"-"`
	Hashes  map[string]string `json:"hashes,omitempty"`
	Thumb   string            `json:"-"`
}

// OpenOptions 是取链接时的上下文。
type OpenOptions struct {
	// Redirect 表示调用方打算 302 跳转；驱动可以据此返回预签名地址。
	Redirect bool
	// ClientIP、UserAgent 给直链绑定 IP 或 UA 的网盘用。
	ClientIP  string
	UserAgent string
}

// Link 是文件的访问方式。URL 和 Reader 至少有一个。
type Link struct {
	URL     string      // 外部可直接访问的地址（可 302）
	Header  http.Header // 访问 URL 时要带的头（代理时用）
	Expires time.Time   // URL 的有效期
	Reader  RangeReader // 本地流（只能代理）
	Size    int64
	ModTime time.Time
	Closer  io.Closer // 释放底层连接；可以为空
}

// RangeReader 按范围读取文件。length < 0 表示读到末尾。
type RangeReader interface {
	ReadRange(ctx context.Context, off, length int64) (io.ReadCloser, error)
}

// RangeReaderFunc 把函数适配成 RangeReader。
type RangeReaderFunc func(ctx context.Context, off, length int64) (io.ReadCloser, error)

// ReadRange 实现 RangeReader。
func (f RangeReaderFunc) ReadRange(ctx context.Context, off, length int64) (io.ReadCloser, error) {
	return f(ctx, off, length)
}

// ---- 可选能力 ----

// Stater 不列父目录，直接取单个对象。
type Stater interface {
	Stat(ctx context.Context, obj Ref) (Entry, error)
}

// Mkdirer 新建目录。
type Mkdirer interface {
	Mkdir(ctx context.Context, parent Ref, name string) (Entry, error)
}

// Renamer 重命名（同一目录内）。
type Renamer interface {
	Rename(ctx context.Context, obj Ref, newName string) (Entry, error)
}

// CopyRenamer 由改名时要把内容整个复制一遍的驱动（对象存储）实现：文件夹改名，连同里面的改名，一次复制做完。
type CopyRenamer interface {
	// CopyRename 把 obj 改成同一级的 newName。inside 是里面跟着改的名字：相对 obj 的路径 → 新名字（还在原来那一层）。
	// 失败时尽量回到没动过的样子。resume 表示上次做到一半程序就被结束了，新位置上已有的是那时复制过去的，接着做完。
	CopyRename(ctx context.Context, obj Ref, newName string, inside map[string]string, resume bool) (Entry, error)
}

// RenameMapper 由能把整棵子树逐项映射到下层存储的组合驱动实现。只换算名字，不操作文件。
// 结果是下层的全局原路径和同级新名字。和 Rename 一样，遇到只读、引用本身等不能改的要拒绝。
type RenameMapper interface {
	MapRename(obj Ref, newName string, isDir bool) (src, name string, err error)
}

// Mover 在同一存储内移动。
type Mover interface {
	Move(ctx context.Context, obj, dstDir Ref) (Entry, error)
}

// Copier 在同一存储内复制。
type Copier interface {
	Copy(ctx context.Context, obj, dstDir Ref) (Entry, error)
}

// Remover 删除文件或目录（目录连同内容）。
type Remover interface {
	Remove(ctx context.Context, obj Ref) error
}

// Putter 上传文件。实现必须做到：
//   - 响应 ctx 取消；
//   - 从 up.Reader 读取数据（上层已经套好进度统计；限速在 Env.HTTP 里，自己建连接的套在这里，见 Info.Direct）；
//   - 分片上传时并发不超过 Env.Limits().UploadConcurrency。
type Putter interface {
	Put(ctx context.Context, dir Ref, up Upload) (Entry, error)
}

// Locker 由需要在网页上单独解锁的存储（设了空闲自动锁定的加密层）实现：返回空闲多久后锁上，0 表示不锁。
type Locker interface {
	LockAfter() time.Duration
}

// Backed 由把数据存在另一个存储的某个目录里的存储（加密层）实现：返回那个目录的全局路径，
// 空表示不要隐藏。文件列表、搜索、WebDAV、MCP 和分享里不列出这个目录，免得看到一堆密文、误删或误改；
// 知道路径的人仍然能直接打开，权限照旧。
type Backed interface {
	BackingDir() string
}

// TrashReporter 由“删除之后还能不能找回来”取决于配置的驱动实现，代替 Info.Trash 里的静态声明。
type TrashReporter interface {
	TrashKind() TrashKind
}

// Layered 由把全部数据存在另一个存储里的驱动（加密层）实现：返回那个目录的全局路径。
// 和 Backed 的区别：Backed 只说要不要在列表里隐藏它，这里总是返回，用来判断底层存储的能力。
type Layered interface {
	Under() string
}

// Forwarder 由把路径原样转给别的存储的驱动（别名）实现：返回要修改的对象在别的存储里的全局路径；
// 不允许修改（只读，或者是引用本身）时返回错误。删除时由上层到真正的存储里放进回收站。
type Forwarder interface {
	Forward(obj Ref) (string, error)
}

// Pointer 由内容其实在别的存储里的驱动（别名）实现：返回对象在别的存储里的全局路径，空表示没有。
// 和 Forwarder 的区别：Forwarder 问的是能不能改，这里只读的也返回。
type Pointer interface {
	Target(obj Ref) string
}

// Mirrored 由把别处的目录合进来的驱动（别名）实现：别处的 from 变成 to 时（都是全局路径），
// 返回从自己这边看是哪个路径变成了哪个（存储内路径，可能不止一对）；没有引用到的返回空。
// 设在别名这边的目录密码、收藏靠它跟着走。
type Mirrored interface {
	Mirror(from, to string) [][2]string
}

// Preparer 由用之前可能要先在本机建目录的驱动实现。管理员新建存储、修改配置时，保存之前调用；
// config 是提交上来的配置，used 是现有的同类存储的配置（修改时包括它自己原来的）。目录还不存在、可以代建时返回 *MissingDirError，
// 管理员确认之后再带着 create 调用一次。启动和重新加载时不调用：那时不在多半是硬盘没挂上，不能建一个空的顶上去。
type Preparer interface {
	Prepare(config map[string]any, used []map[string]any, create bool) error
}

// MissingDirError 表示目录还不存在，管理员确认之后可以代建。
type MissingDirError struct{ Dir string }

func (e *MissingDirError) Error() string { return "目录还不存在：" + e.Dir }

// OSFile 由文件就在本机磁盘上的驱动实现：返回操作系统里的这个文件，用来认出从不同路径看到的同一个文件。
type OSFile interface {
	OSInfo(obj Ref) (fs.FileInfo, error)
}

// Usage 是存储服务报告的用量。不知道的项为 -1。
type Usage struct {
	Used    int64  `json:"used"`            // 已用空间（字节）
	Total   int64  `json:"total"`           // 总容量（字节）
	Objects int64  `json:"objects"`         // 对象数
	ClassA  int64  `json:"class_a"`         // 本月 A 类（写入、列表）操作次数
	ClassB  int64  `json:"class_b"`         // 本月 B 类（读取）操作次数
	Scope   string `json:"scope,omitempty"` // 统计范围的说明，例如“整个账户”
}

// UsageReporter 由能报告比容量更细的用量的存储实现（例如 Cloudflare R2 的操作次数）。
// 没有配置查询用量所需的凭据时返回 ErrNotSupported。
type UsageReporter interface {
	Usage(ctx context.Context) (Usage, error)
}

// Spacer 报告容量。
type Spacer interface {
	Space(ctx context.Context) (used, total int64, err error)
}

// Upload 是一次上传。
type Upload struct {
	Name    string
	Size    int64 // 未知时为 -1
	ModTime time.Time
	Reader  io.Reader
	// Overwrite 为假时，目标已存在要返回 ErrExists。
	Overwrite bool
}

// Env 是驱动的运行环境。
type Env interface {
	// Config 把本存储的配置解析到 dst（指向配置结构体）。标了 secret 的字段会从凭据库里取出明文填进去；
	// 驱动只能把它们留在自己的内存里，不能写进日志或错误信息。
	Config(dst any) error
	// SaveSecret 写回驱动运行中更新的凭据（例如刷新后的 token），field 是配置结构体里的 json 字段名。
	SaveSecret(field string, value string) error
	HTTP() *http.Client
	Logger() *slog.Logger
	Limits() Limits
}

// Health 是可选接口：驱动在运行中发现自己出了问题（例如登录凭据失效）时，Health 返回原因，存储会显示为出错；
// 恢复后返回 nil。错误信息会显示给管理员，不能带凭据。
type Health interface {
	Health() error
}

// Limits 是全局的资源上限。
type Limits struct {
	UploadConcurrency int
}

// Resolver 让组合驱动（加密层、别名）访问别的挂载点。路径是全局路径；这是系统内部调用，不做用户权限判定，
// 但不能访问调用者自己（避免循环）。
type Resolver interface {
	List(ctx context.Context, p string) ([]Entry, error)
	Stat(ctx context.Context, p string) (Entry, error)
	Open(ctx context.Context, p string, opt OpenOptions) (*Link, error)
	Mkdir(ctx context.Context, parent, name string) (Entry, error)
	Rename(ctx context.Context, p, newName string) (Entry, error)
	Move(ctx context.Context, p, dstDir string) (Entry, error) // 只支持同一存储内；否则返回 ErrNotSupported
	Copy(ctx context.Context, p, dstDir string) (Entry, error) // 同上
	Remove(ctx context.Context, p string) error
	Put(ctx context.Context, dir string, up Upload) (Entry, error)
}

// ResolverEnv 是能提供 Resolver 的运行环境（组合驱动用类型断言取得）。
type ResolverEnv interface {
	Resolver() Resolver
}

// ---- 网盘转码播放（多清晰度） ----

// VideoStream 是网盘转码好的一种清晰度。
type VideoStream struct {
	Key    string // 驱动内的标识，取播放来源时原样传回
	Label  string // 显示名，例如 “1080P”“超清”
	Height int    // 画面高度，0 表示未知；用来排序
	HLS    bool   // 播放来源是 HLS 播放列表（否则是整段视频文件）
}

// VideoSource 是某个清晰度的播放来源：HLS 播放列表或一个视频文件。
type VideoSource struct {
	// URL 是播放列表或视频文件的地址；Playlist 不为空时它只用来解析播放列表里的相对地址。
	URL string
	// Playlist 是驱动直接拿到的播放列表内容（有的网盘接口直接返回 m3u8 文本）。
	Playlist []byte
	// Header 是取播放列表、分片、视频时要带的请求头（服务器代理，不会发给浏览器）。
	Header http.Header
	// HLS 表示这是播放列表，否则是可以按范围读取的视频文件。
	HLS bool
	// Expires 是地址的有效期，零值表示按默认的几分钟缓存。
	Expires time.Time
}

// VideoStreamer 是网盘自带的转码播放。清晰度列表为空表示这个文件没有转码结果（还在转码或不支持）。
type VideoStreamer interface {
	VideoStreams(ctx context.Context, file Ref) ([]VideoStream, error)
	VideoSource(ctx context.Context, file Ref, key string) (*VideoSource, error)
}
