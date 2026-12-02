// Package secrets 是加密的凭据库：信封加密，主密钥不进数据库。
// 配置里只出现 ref:<名称>；凭据本体只在需要时取出，不缓存、不打印。
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ErrNotFound 表示凭据不存在。
var ErrNotFound = errors.New("凭据不存在")

// RefPrefix 是凭据引用的前缀。
const RefPrefix = "ref:"

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_./-]{0,127}$`)

// Store 是加密的凭据库。
type Store struct {
	db    *sql.DB
	aead  cipher.AEAD
	auto  bool
	keyAt string
}

// LoadOrCreateKey 读取主密钥。优先用 envFile 指向的文件；没有配置时用数据目录里的 master.key，
// 不存在就生成一个（auto=true，页面上会提示用户把它和数据库分开保管）。
func LoadOrCreateKey(envFile, dataDir string) (key []byte, path string, auto bool, err error) {
	if envFile != "" {
		key, err = readKey(envFile)
		return key, envFile, false, err
	}
	path = filepath.Join(dataDir, "master.key")
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return nil, "", false, err
		}
		enc := base64.StdEncoding.EncodeToString(k) + "\n"
		if err := os.WriteFile(path, []byte(enc), 0o600); err != nil {
			return nil, "", false, fmt.Errorf("生成主密钥失败：%w", err)
		}
	}
	key, err = readKey(path)
	return key, path, true, err
}

func readKey(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取主密钥失败：%w", err)
	}
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(k) != 32 {
		return nil, errors.New("主密钥文件格式不对：应该是 base64 编码的 32 字节")
	}
	return k, nil
}

// New 用主密钥创建凭据库。
func New(db *sql.DB, master []byte, keyPath string, auto bool) (*Store, error) {
	block, err := aes.NewCipher(master)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, aead: aead, auto: auto, keyAt: keyPath}, nil
}

// AutoKey 报告主密钥是不是自动生成在数据目录里的。
func (s *Store) AutoKey() bool { return s.auto }

// ValidName 报告凭据名是否合法。
func ValidName(name string) bool { return nameRe.MatchString(name) && !strings.Contains(name, "..") }

// Ref 把凭据名包装成引用。
func Ref(name string) string { return RefPrefix + name }

// RefName 从引用里取出凭据名。
func RefName(ref string) (string, bool) {
	name, ok := strings.CutPrefix(ref, RefPrefix)
	if !ok || !ValidName(name) {
		return "", false
	}
	return name, true
}

// Put 写入（或覆盖）一条凭据。名字作为附加数据参与认证，密文不能被挪到别的名字下使用。
func (s *Store) Put(name string, value []byte) error {
	if !ValidName(name) {
		return fmt.Errorf("凭据名不合法：%q", name)
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	sealed := s.aead.Seal(nil, nonce, value, []byte(name))
	_, err := s.db.Exec(`INSERT INTO secrets(name, nonce, sealed, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET nonce = excluded.nonce, sealed = excluded.sealed, updated_at = excluded.updated_at`,
		name, nonce, sealed, time.Now().Unix())
	return err
}

// Get 取出一条凭据的明文。调用方用完即弃。
func (s *Store) Get(name string) ([]byte, error) {
	var nonce, sealed []byte
	err := s.db.QueryRow(`SELECT nonce, sealed FROM secrets WHERE name = ?`, name).Scan(&nonce, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.aead.Open(nil, nonce, sealed, []byte(name))
	if err != nil {
		return nil, errors.New("凭据无法解密：主密钥可能换过")
	}
	return plain, nil
}

// Has 报告凭据是否存在。
func (s *Store) Has(name string) bool {
	var one int
	return s.db.QueryRow(`SELECT 1 FROM secrets WHERE name = ?`, name).Scan(&one) == nil
}

// Delete 删除一条凭据；不存在时不报错。
func (s *Store) Delete(name string) error {
	_, err := s.db.Exec(`DELETE FROM secrets WHERE name = ?`, name)
	return err
}

// DeletePrefix 删除某个前缀下的全部凭据（例如删除存储时）。
func (s *Store) DeletePrefix(prefix string) error {
	_, err := s.db.Exec(`DELETE FROM secrets WHERE substr(name, 1, ?) = ?`, len(prefix), prefix)
	return err
}
