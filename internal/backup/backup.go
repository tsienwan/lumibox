// Package backup 备份和还原。
//
// 备份文件是一个 zip：manifest.json（格式版本、程序版本、时间）、lumibox.db（VACUUM INTO 得到的一致快照，
// 其中的凭据表被清空）和 secrets.bin（全部凭据，用备份口令派生的密钥重新加密）。
// 所以换一台机器、换一个主密钥也能还原；没有口令拿不到任何凭据。
//
// 还原分两步：先把备份校验后放到数据目录的 restore/ 里，下次启动时在打开数据库之前替换掉。
package backup

import (
	"archive/zip"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/scrypt"
)

// Format 是备份格式的版本。
const Format = 1

// Manifest 是备份的说明。
type Manifest struct {
	Format    int    `json:"format"`
	Version   string `json:"version"`
	CreatedAt int64  `json:"created_at"`
	Salt      []byte `json:"salt"`
}

// Secrets 是凭据库的读取接口。
type Secrets interface {
	Get(name string) ([]byte, error)
	Put(name string, value []byte) error
}

type secretItem struct {
	Name  string `json:"name"`
	Value []byte `json:"value"`
}

func deriveKey(pass string, salt []byte) ([]byte, error) {
	if len([]rune(pass)) < 8 {
		return nil, errors.New("备份口令至少要 8 个字符")
	}
	return scrypt.Key([]byte(pass), salt, 1<<15, 8, 1, 32)
}

func seal(key, plain []byte) ([]byte, error) {
	b, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(b)
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	return g.Seal(nonce, nonce, plain, []byte("lumibox-backup-v1")), nil
}

func open(key, sealed []byte) ([]byte, error) {
	b, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(b)
	if len(sealed) < g.NonceSize() {
		return nil, errors.New("备份文件已损坏")
	}
	plain, err := g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], []byte("lumibox-backup-v1"))
	if err != nil {
		return nil, errors.New("备份口令不对，或者备份文件已损坏")
	}
	return plain, nil
}

// Write 生成备份写到 w。tmpDir 用来放临时的数据库快照。
func Write(w io.Writer, db *sql.DB, sec Secrets, pass, version, tmpDir string) error {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := deriveKey(pass, salt)
	if err != nil {
		return err
	}
	snap := filepath.Join(tmpDir, fmt.Sprintf("backup-%d.db", time.Now().UnixNano()))
	defer os.Remove(snap)
	if _, err := db.Exec(`VACUUM INTO ?`, snap); err != nil {
		return fmt.Errorf("生成数据库快照失败：%w", err)
	}
	// 快照里的凭据是用本机主密钥加密的，换机器后没用，而且不该随备份流出：清掉，另外用口令加密一份。
	names, err := secretNames(db)
	if err != nil {
		return err
	}
	var items []secretItem
	for _, n := range names {
		v, err := sec.Get(n)
		if err != nil {
			return fmt.Errorf("读取凭据 %s 失败：%w", n, err)
		}
		items = append(items, secretItem{n, v})
	}
	if err := scrub(snap); err != nil {
		return err
	}
	raw, _ := json.Marshal(items)
	sealed, _ := seal(key, raw)
	zw := zip.NewWriter(w)
	mf, _ := json.MarshalIndent(Manifest{Format: Format, Version: version, CreatedAt: time.Now().Unix(), Salt: salt}, "", "  ")
	for _, f := range []struct {
		name string
		data func(io.Writer) error
	}{
		{"manifest.json", func(w io.Writer) error { _, err := w.Write(mf); return err }},
		{"secrets.bin", func(w io.Writer) error { _, err := w.Write(sealed); return err }},
		{"lumibox.db", func(w io.Writer) error {
			f, err := os.Open(snap)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(w, f)
			return err
		}},
	} {
		fw, err := zw.Create(f.name)
		if err != nil {
			return err
		}
		if err := f.data(fw); err != nil {
			return err
		}
	}
	return zw.Close()
}

func secretNames(db *sql.DB) ([]string, error) {
	rs, err := db.Query(`SELECT name FROM secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var n string
		rs.Scan(&n)
		out = append(out, n)
	}
	return out, nil
}

func scrub(dbPath string) error {
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM secrets; DELETE FROM sessions;`); err != nil {
		return err
	}
	_, err = db.Exec(`VACUUM`)
	return err
}

// Stage 校验备份文件并把它放到 dataDir/restore/，下次启动时生效。
func Stage(r io.ReaderAt, size int64, pass, dataDir string) (*Manifest, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, errors.New("这不是 Lumibox 的备份文件")
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	read := func(name string) ([]byte, error) {
		f := files[name]
		if f == nil {
			return nil, errors.New("这不是 Lumibox 的备份文件")
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(io.LimitReader(rc, 4<<30))
	}
	mraw, err := read("manifest.json")
	if err != nil {
		return nil, err
	}
	var m Manifest
	if json.Unmarshal(mraw, &m) != nil || m.Format == 0 {
		return nil, errors.New("这不是 Lumibox 的备份文件")
	}
	if m.Format > Format {
		return nil, errors.New("这个备份来自更新的版本，请先升级程序")
	}
	key, err := deriveKey(pass, m.Salt)
	if err != nil {
		return nil, err
	}
	sealed, err := read("secrets.bin")
	if err != nil {
		return nil, err
	}
	plain, err := open(key, sealed)
	if err != nil {
		return nil, err
	}
	dbRaw, err := read("lumibox.db")
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(dbRaw, []byte("SQLite format 3\x00")) {
		return nil, errors.New("备份里的数据库已损坏")
	}
	dir := filepath.Join(dataDir, "restore")
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "lumibox.db"), dbRaw, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets.json"), plain, 0o600); err != nil {
		return nil, err
	}
	return &m, nil
}

// Pending 报告有没有等着生效的还原。
func Pending(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, "restore", "lumibox.db"))
	return err == nil
}

// ApplyDB 在打开数据库之前调用：用暂存的快照替换数据库（原库改名留作 lumibox.db.before-restore）。
// 返回暂存的凭据，等凭据库就绪后用 ApplySecrets 写入。上一次换好了库、凭据还没写回去就断了的，不再换库，只返回凭据接着做完。
func ApplyDB(dataDir string) ([]byte, error) {
	dir := filepath.Join(dataDir, "restore")
	staged := filepath.Join(dir, "lumibox.db")
	going := filepath.Join(dir, "applying.json")
	if _, err := os.Stat(staged); err != nil {
		secrets, err := os.ReadFile(going)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return secrets, err
	}
	// 换库之前先给凭据改名：之后只剩它时，就知道库已经换过了，还差它没写回去。
	if err := os.Rename(filepath.Join(dir, "secrets.json"), going); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	secrets, err := os.ReadFile(going)
	if err != nil {
		return nil, err
	}
	cur := filepath.Join(dataDir, "lumibox.db")
	if _, err := os.Stat(cur); err == nil {
		// 没合并进库的日志（上次被直接杀掉时会留下）跟着原来的库走，不能留在原处套到还原出来的库上。
		for _, suffix := range []string{"-wal", "-shm", ""} {
			os.Remove(cur + ".before-restore" + suffix)
			if err := os.Rename(cur+suffix, cur+".before-restore"+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
	}
	if err := os.Rename(staged, cur); err != nil {
		return nil, err
	}
	return secrets, nil
}

// ApplySecrets 用当前主密钥把暂存的凭据写进凭据库，然后删除暂存目录。
func ApplySecrets(dataDir string, raw []byte, sec Secrets) error {
	var items []secretItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	for _, it := range items {
		if err := sec.Put(it.Name, it.Value); err != nil {
			return err
		}
	}
	return os.RemoveAll(filepath.Join(dataDir, "restore"))
}
