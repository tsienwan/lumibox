// Package share 管理分享：一个或多个路径，可以设密码、有效期、访问次数上限，是否允许下载和预览。
// 每次访问都重新校验：分享没过期、创建者仍然有分享权限、分享的路径仍然在创建者当前能读的范围里（由调用方用 access 判定）。
package share

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/follow"
)

// Share 是一个分享。
type Share struct {
	ID            string   `json:"id"`
	CreatorID     int64    `json:"creator_id"`
	Creator       string   `json:"creator,omitempty"`
	Paths         []string `json:"paths"`
	HasPassword   bool     `json:"has_password"`
	ExpiresAt     int64    `json:"expires_at"` // 0 表示不过期
	MaxAccess     int      `json:"max_access"` // 0 表示不限
	Accessed      int      `json:"accessed"`
	AllowDownload bool     `json:"allow_download"`
	AllowPreview  bool     `json:"allow_preview"`
	Proxy         bool     `json:"proxy"` // 下载走服务器代理，不暴露网盘直链
	Remark        string   `json:"remark"`
	Disabled      bool     `json:"disabled"`
	CreatedAt     int64    `json:"created_at"`
	pwdHash       string
}

// Input 是新建或修改分享的参数。Password 为 nil 表示不修改，空字符串表示去掉密码。
type Input struct {
	ID            string   `json:"id"` // 自定义编号（可选）
	Paths         []string `json:"paths"`
	Password      *string  `json:"password"`
	ExpiresAt     int64    `json:"expires_at"`
	MaxAccess     int      `json:"max_access"`
	AllowDownload bool     `json:"allow_download"`
	AllowPreview  bool     `json:"allow_preview"`
	Proxy         bool     `json:"proxy"`
	Remark        string   `json:"remark"`
	Disabled      bool     `json:"disabled"`
}

var (
	ErrNotFound = errors.New("分享不存在或已失效")
	ErrBadID    = errors.New("分享编号只能包含字母、数字、连字符和下划线，长度 4～32")
	ErrIDTaken  = errors.New("这个分享编号已经被用了")
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,32}$`)

// Store 是分享的存储。
type Store struct {
	db *sql.DB

	mu   sync.Mutex
	seen map[logKey]time.Time // 最近在取哪些文件，见 Log
}

// New 创建分享存储。
func New(db *sql.DB) *Store { return &Store{db: db, seen: map[logKey]time.Time{}} }

const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func randomID(n int) string {
	b := make([]byte, n)
	for i := range b {
		x, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b[i] = alphabet[x.Int64()]
	}
	return string(b)
}

func cleanPaths(ps []string) ([]string, error) {
	if len(ps) == 0 || len(ps) > 100 {
		return nil, errors.New("一个分享里要有 1～100 个路径")
	}
	var out []string
	for _, p := range ps {
		if strings.Contains(p, "..") {
			return nil, errors.New("路径不合法")
		}
		out = append(out, path.Clean("/"+p))
	}
	return out, nil
}

// Create 新建分享。paths 是全局路径。hash 把明文密码变成哈希。
func (s *Store) Create(creator int64, in Input, hash func(string) (string, error)) (*Share, error) {
	paths, err := cleanPaths(in.Paths)
	if err != nil {
		return nil, err
	}
	id := in.ID
	if id != "" && !idRe.MatchString(id) {
		return nil, ErrBadID
	}
	pwd := ""
	if in.Password != nil && *in.Password != "" {
		if pwd, err = hash(*in.Password); err != nil {
			return nil, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for attempt := 0; ; attempt++ {
		cand := id
		if cand == "" {
			cand = randomID(8 + attempt/3)
		}
		_, err = tx.Exec(`INSERT INTO shares(id, creator_id, pwd_hash, expires_at, max_access, allow_download, allow_preview, proxy, remark, disabled, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cand, creator, pwd, in.ExpiresAt, in.MaxAccess, b2i(in.AllowDownload), b2i(in.AllowPreview),
			b2i(in.Proxy), strings.TrimSpace(in.Remark), b2i(in.Disabled), time.Now().Unix())
		if err == nil {
			id = cand
			break
		}
		if !strings.Contains(err.Error(), "UNIQUE") {
			return nil, err
		}
		if in.ID != "" {
			return nil, ErrIDTaken
		}
		if attempt > 12 {
			return nil, err
		}
	}
	for i, p := range paths {
		if _, err := tx.Exec(`INSERT INTO share_paths(share_id, idx, path) VALUES (?, ?, ?)`, id, i, p); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Update 修改分享（只有创建者或管理员可以，由调用方判断）。
func (s *Store) Update(id string, in Input, hash func(string) (string, error)) (*Share, error) {
	paths, err := cleanPaths(in.Paths)
	if err != nil {
		return nil, err
	}
	// 算哈希可能要排队，不能放进事务里：数据库只有一个连接，等的时候整个网站都会停住。
	pwd := ""
	if in.Password != nil && *in.Password != "" {
		if pwd, err = hash(*in.Password); err != nil {
			return nil, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE shares SET expires_at = ?, max_access = ?, allow_download = ?, allow_preview = ?, proxy = ?, remark = ?, disabled = ? WHERE id = ?`,
		in.ExpiresAt, in.MaxAccess, b2i(in.AllowDownload), b2i(in.AllowPreview), b2i(in.Proxy), strings.TrimSpace(in.Remark), b2i(in.Disabled), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if in.Password != nil {
		if _, err := tx.Exec(`UPDATE shares SET pwd_hash = ? WHERE id = ?`, pwd, id); err != nil {
			return nil, err
		}
	}
	tx.Exec(`DELETE FROM share_paths WHERE share_id = ?`, id)
	for i, p := range paths {
		if _, err := tx.Exec(`INSERT INTO share_paths(share_id, idx, path) VALUES (?, ?, ?)`, id, i, p); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Moved 让分享里的路径跟着改名走。
func (s *Store) Moved(mv follow.Move) error { return mv.Rows(s.db, "share_paths") }

// Delete 删除分享。
func (s *Store) Delete(id string) error {
	_, err := s.db.Exec(`DELETE FROM shares WHERE id = ?`, id)
	return err
}

func scanShare(row interface{ Scan(...any) error }) (*Share, error) {
	var sh Share
	var dl, pv, px, dis int
	err := row.Scan(&sh.ID, &sh.CreatorID, &sh.Creator, &sh.pwdHash, &sh.ExpiresAt, &sh.MaxAccess, &sh.Accessed, &dl, &pv, &px, &sh.Remark, &dis, &sh.CreatedAt)
	if err != nil {
		return nil, err
	}
	sh.AllowDownload, sh.AllowPreview, sh.Proxy, sh.Disabled, sh.HasPassword = dl != 0, pv != 0, px != 0, dis != 0, sh.pwdHash != ""
	return &sh, nil
}

const cols = `s.id, s.creator_id, COALESCE(u.name, ''), s.pwd_hash, s.expires_at, s.max_access, s.accessed, s.allow_download, s.allow_preview, s.proxy, s.remark, s.disabled, s.created_at`

func (s *Store) loadPaths(sh *Share) error {
	rs, err := s.db.Query(`SELECT path FROM share_paths WHERE share_id = ? ORDER BY idx`, sh.ID)
	if err != nil {
		return err
	}
	defer rs.Close()
	sh.Paths = []string{}
	for rs.Next() {
		var p string
		rs.Scan(&p)
		sh.Paths = append(sh.Paths, p)
	}
	return nil
}

// Get 取一个分享（不校验有效性）。
func (s *Store) Get(id string) (*Share, error) {
	sh, err := scanShare(s.db.QueryRow(`SELECT `+cols+` FROM shares s LEFT JOIN users u ON u.id = s.creator_id WHERE s.id = ?`, id))
	if err != nil {
		return nil, ErrNotFound
	}
	return sh, s.loadPaths(sh)
}

// List 列出分享；creator 为 0 表示全部。
func (s *Store) List(creator int64) ([]*Share, error) {
	q := `SELECT ` + cols + ` FROM shares s LEFT JOIN users u ON u.id = s.creator_id`
	args := []any{}
	if creator != 0 {
		q += ` WHERE s.creator_id = ?`
		args = append(args, creator)
	}
	rs, err := s.db.Query(q+` ORDER BY s.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	var out []*Share
	for rs.Next() {
		sh, err := scanShare(rs)
		if err != nil {
			rs.Close()
			return nil, err
		}
		out = append(out, sh)
	}
	rs.Close()
	for _, sh := range out {
		s.loadPaths(sh)
	}
	return out, nil
}

// Valid 报告分享本身是否还有效（不含创建者权限，由调用方另外判定）。访问次数用完了也算失效（列表里这样显示）。
func (sh *Share) Valid() bool {
	return sh.Open() && (sh.MaxAccess == 0 || sh.Accessed < sh.MaxAccess)
}

// Open 报告分享有没有停用、过期。访问次数由 Visit 判定：已经计过数的访问者用完次数后还能接着看。
func (sh *Share) Open() bool {
	if sh.Disabled || len(sh.Paths) == 0 {
		return false
	}
	return sh.ExpiresAt == 0 || time.Now().Unix() <= sh.ExpiresAt
}

// PasswordHash 返回密码哈希（校验用）。
func (sh *Share) PasswordHash() string { return sh.pwdHash }

// Visit 记录一次访问：同一个地址 30 分钟内只计一次；达到上限时原子地拒绝新的访问者。
// 分享的每个公开接口（信息、解锁、列目录、下载）都要先过它，直接调用列目录或下载接口也一样计数。
func (s *Store) Visit(id, ip string) error {
	now := time.Now().Unix()
	var at int64
	if s.db.QueryRow(`SELECT at FROM share_visits WHERE share_id = ? AND ip = ?`, id, ip).Scan(&at) == nil && now-at < 1800 {
		return nil
	}
	res, err := s.db.Exec(`UPDATE shares SET accessed = accessed + 1 WHERE id = ? AND (max_access = 0 OR accessed < max_access)`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = s.db.Exec(`INSERT INTO share_visits(share_id, ip, at) VALUES (?, ?, ?) ON CONFLICT(share_id, ip) DO UPDATE SET at = excluded.at`, id, ip, now)
	if err != nil {
		return err
	}
	return s.Log(id, ip, Opened, "")
}

// Resolve 把分享里的相对路径（/分享项的名字/子路径）换成全局路径。分享的根目录返回空串，由调用方列出各个分享项。
func (sh *Share) Resolve(rel string) (string, error) {
	if strings.Contains(rel, "..") {
		return "", ErrNotFound
	}
	rel = path.Clean("/" + rel)
	if rel == "/" {
		return "", nil // 分享根目录：由调用方列出各个路径
	}
	first, rest, _ := strings.Cut(strings.TrimPrefix(rel, "/"), "/")
	for _, p := range sh.Paths {
		if path.Base(p) == first {
			return path.Join(p, "/"+rest), nil
		}
	}
	return "", ErrNotFound
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
