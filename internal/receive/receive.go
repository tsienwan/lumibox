// Package receive 管理收文件链接：没有账号的人打开链接就能往指定的目录里上传，看不到目录里有什么。
// 可以设密码、有效期、单个文件的大小、总数、总量和允许的扩展名。创建者还有没有权限由调用方每次用 access 判定。
package receive

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/tsienwan/lumibox/internal/follow"
)

// Link 是一个收文件链接。
type Link struct {
	ID          string   `json:"id"`
	CreatorID   int64    `json:"creator_id"`
	Creator     string   `json:"creator,omitempty"`
	Path        string   `json:"path"`
	Title       string   `json:"title"` // 给上传的人看的
	HasPassword bool     `json:"has_password"`
	ExpiresAt   int64    `json:"expires_at"` // 0 表示不过期
	MaxSize     int64    `json:"max_size"`   // 单个文件的字节数，0 表示不限；下面两个是合计
	MaxFiles    int64    `json:"max_files"`
	MaxTotal    int64    `json:"max_total"`
	Exts        []string `json:"exts"` // 允许的扩展名（小写，不带点），空表示不限
	Files       int64    `json:"files"`
	Bytes       int64    `json:"bytes"`
	LastAt      int64    `json:"last_at"`
	Disabled    bool     `json:"disabled"`
	CreatedAt   int64    `json:"created_at"`
	pwdHash     string
}

// Input 是新建或修改的参数。Password 为 nil 表示不修改，空字符串表示去掉密码。
type Input struct {
	Path      string   `json:"path"`
	Title     string   `json:"title"`
	Password  *string  `json:"password"`
	ExpiresAt int64    `json:"expires_at"`
	MaxSize   int64    `json:"max_size"`
	MaxFiles  int64    `json:"max_files"`
	MaxTotal  int64    `json:"max_total"`
	Exts      []string `json:"exts"`
	Disabled  bool     `json:"disabled"`
}

var (
	ErrNotFound = errors.New("这个链接不存在，或者已经失效")
	ErrFull     = errors.New("这个链接已经收满了")
	ErrBadLimit = errors.New("有效期或上限不对")
	ErrBadExt   = errors.New("扩展名只写字母和数字，例如 jpg、pdf，最多 50 个")
	ErrTitle    = errors.New("标题最多 100 个字")
)

// Store 是收文件链接的存储。
type Store struct{ db *sql.DB }

// New 创建存储。
func New(db *sql.DB) *Store { return &Store{db: db} }

var extRe = regexp.MustCompile(`^[a-z0-9]{1,16}(\.[a-z0-9]{1,16})?$`)

func (in *Input) check() error {
	in.Path, in.Title = path.Clean("/"+in.Path), strings.TrimSpace(in.Title)
	if in.ExpiresAt < 0 || in.MaxSize < 0 || in.MaxFiles < 0 || in.MaxTotal < 0 {
		return ErrBadLimit
	}
	if len([]rune(in.Title)) > 100 {
		return ErrTitle
	}
	exts := []string{}
	for _, e := range in.Exts {
		e = strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(e)), "*"), ".")
		if e == "" || slices.Contains(exts, e) {
			continue
		}
		if !extRe.MatchString(e) {
			return ErrBadExt
		}
		exts = append(exts, e)
	}
	if len(exts) > 50 {
		return ErrBadExt
	}
	in.Exts = exts
	return nil
}

func passwordHash(p *string, hash func(string) (string, error)) (string, error) {
	if p == nil || *p == "" {
		return "", nil
	}
	return hash(*p)
}

// Create 新建链接。Path 是全局路径，hash 把明文密码变成哈希。
func (s *Store) Create(creator int64, in Input, hash func(string) (string, error)) (*Link, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	pwd, err := passwordHash(in.Password, hash)
	if err != nil {
		return nil, err
	}
	id := strings.ToLower(rand.Text()[:12])
	_, err = s.db.Exec(`INSERT INTO receive_links(id, creator_id, path, title, pwd_hash, expires_at, max_size, max_files, max_total, exts, disabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, creator, in.Path, in.Title, pwd, in.ExpiresAt, in.MaxSize, in.MaxFiles, in.MaxTotal,
		strings.Join(in.Exts, " "), in.Disabled, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Update 修改链接（只有创建者或管理员可以，由调用方判断）。已经收了多少不清零。
func (s *Store) Update(id string, in Input, hash func(string) (string, error)) (*Link, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	pwd, err := passwordHash(in.Password, hash)
	if err != nil {
		return nil, err
	}
	_, err = s.db.Exec(`UPDATE receive_links SET path = ?, title = ?, pwd_hash = CASE WHEN ? THEN ? ELSE pwd_hash END, expires_at = ?, max_size = ?, max_files = ?, max_total = ?, exts = ?, disabled = ? WHERE id = ?`,
		in.Path, in.Title, in.Password != nil, pwd, in.ExpiresAt, in.MaxSize, in.MaxFiles, in.MaxTotal, strings.Join(in.Exts, " "), in.Disabled, id)
	if err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Moved 让链接要存进去的目录跟着改名走。
func (s *Store) Moved(mv follow.Move) error { return mv.Rows(s.db, "receive_links") }

// Delete 删除链接。
func (s *Store) Delete(id string) error {
	_, err := s.db.Exec(`DELETE FROM receive_links WHERE id = ?`, id)
	return err
}

const query = `SELECT l.id, l.creator_id, COALESCE(u.name, ''), l.path, l.title, l.pwd_hash, l.expires_at, l.max_size, l.max_files, l.max_total, l.exts,
	l.files, l.bytes, l.last_at, l.disabled, l.created_at FROM receive_links l LEFT JOIN users u ON u.id = l.creator_id`

func scan(row interface{ Scan(...any) error }) (*Link, error) {
	var l Link
	var exts string
	if err := row.Scan(&l.ID, &l.CreatorID, &l.Creator, &l.Path, &l.Title, &l.pwdHash, &l.ExpiresAt, &l.MaxSize, &l.MaxFiles, &l.MaxTotal, &exts,
		&l.Files, &l.Bytes, &l.LastAt, &l.Disabled, &l.CreatedAt); err != nil {
		return nil, err
	}
	l.Exts, l.HasPassword = append([]string{}, strings.Fields(exts)...), l.pwdHash != ""
	return &l, nil
}

// Get 取一个链接（不校验有效性）。
func (s *Store) Get(id string) (*Link, error) {
	l, err := scan(s.db.QueryRow(query+` WHERE l.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return l, err
}

// List 列出链接，新的在前；creator 为 0 表示全部。
func (s *Store) List(creator int64) ([]*Link, error) {
	rs, err := s.db.Query(query+` WHERE ? = 0 OR l.creator_id = ? ORDER BY l.created_at DESC, l.rowid DESC`, creator, creator)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []*Link{}
	for rs.Next() {
		l, err := scan(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rs.Err()
}

// Open 报告链接有没有停用、过期。
func (l *Link) Open() bool {
	return !l.Disabled && (l.ExpiresAt == 0 || time.Now().Unix() <= l.ExpiresAt)
}

// Full 报告还能不能再收：总数或总量用完了。
func (l *Link) Full() bool {
	return l.MaxFiles > 0 && l.Files >= l.MaxFiles || l.MaxTotal > 0 && l.Bytes >= l.MaxTotal
}

// Fits 报告在还没写完的 pending 个文件、pendingBytes 字节之外，还放不放得下一个 size 字节的文件。
func (l *Link) Fits(size, pending, pendingBytes int64) bool {
	return (l.MaxFiles == 0 || l.Files+pending < l.MaxFiles) && (l.MaxTotal == 0 || l.Bytes+pendingBytes+size <= l.MaxTotal)
}

// Accepts 报告这个文件名的扩展名在不在允许的里面。
func (l *Link) Accepts(name string) bool {
	if len(l.Exts) == 0 {
		return true
	}
	name = strings.ToLower(name)
	return slices.ContainsFunc(l.Exts, func(e string) bool { return strings.HasSuffix(name, "."+e) && len(name) > len(e)+1 })
}

// PasswordHash 返回密码哈希（校验用）。
func (l *Link) PasswordHash() string { return l.pwdHash }

// Add 在写进存储之前记上一个文件；停用、过期或者超过上限时不记，返回 ErrFull。没写成的用 Undo 退回去。
func (s *Store) Add(id string, size int64) error {
	now := time.Now().Unix()
	res, err := s.db.Exec(`UPDATE receive_links SET files = files + 1, bytes = bytes + ?, last_at = ? WHERE id = ? AND NOT disabled AND (expires_at = 0 OR expires_at >= ?)
		AND (max_files = 0 OR files < max_files) AND (max_total = 0 OR bytes + ? <= max_total)`, size, now, id, now, size)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrFull
	}
	return nil
}

// Undo 退回 Add 记上的一个文件。
func (s *Store) Undo(id string, size int64) error {
	_, err := s.db.Exec(`UPDATE receive_links SET files = max(files - 1, 0), bytes = max(bytes - ?, 0) WHERE id = ?`, size, id)
	return err
}

// PlainName 报告文件名里有没有看不见的字符：换行、控制字符，和能把扩展名显示反过来的方向控制符。
func PlainName(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) })
}
