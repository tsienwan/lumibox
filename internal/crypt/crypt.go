// Package crypt 实现与 rclone crypt 后端完全兼容的加密格式（纯算法，不碰网络和存储）。
//
// 格式和算法参照 rclone 的 backend/crypt/cipher.go
// （https://github.com/rclone/rclone，Copyright (C) 2012 by Nick Craig-Wood，MIT 许可），
// 这里按 rclone 的行为重新实现，用 rclone 公开的测试向量验证兼容（见 crypt_test.go）。
//
//   - 密钥：scrypt(密码, 盐, N=16384, r=8, p=1) 得到 80 字节，依次切成
//     内容密钥 32 字节、文件名密钥 32 字节、文件名 tweak 16 字节。
//   - 文件名：standard（PKCS#7 填充 → AES-256 EME → 编码）、obfuscate（简单轮转）、off（明文加后缀）。
//   - 内容：32 字节文件头（"RCLONE\x00\x00" + 24 字节随机 nonce），之后每 64KiB 明文一块，
//     每块用 NaCl secretbox 封装（多 16 字节认证码），块 nonce 从文件头 nonce 起按小端逐块加 1。
package crypt

import (
	"crypto/aes"
	gocipher "crypto/cipher"
	"errors"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/crypto/scrypt"
)

// 密钥长度。
const (
	dataKeySize   = 32
	nameKeySize   = 32
	nameTweakSize = 16
	keySize       = dataKeySize + nameKeySize + nameTweakSize
)

// defaultSalt 是盐为空时使用的内置盐，和 rclone backend/crypt/cipher.go 里的 defaultSalt 逐字节相同。
var defaultSalt = []byte{0xA8, 0x0D, 0xF4, 0x3A, 0x8F, 0xBD, 0x03, 0x08, 0xA7, 0xCA, 0xB8, 0x3E, 0x58, 0x1F, 0x86, 0xB1}

// 文件名加密模式。
const (
	ModeStandard  = "standard"
	ModeObfuscate = "obfuscate"
	ModeOff       = "off"
)

// 文件名编码。
const (
	EncodingBase32    = "base32"
	EncodingBase64    = "base64"
	EncodingBase32768 = "base32768"
)

// DefaultSuffix 是 off 模式下默认追加的后缀。
const DefaultSuffix = ".bin"

// ErrClosed 表示 Cipher 已经调用过 Close，密钥已清零。
var ErrClosed = errors.New("加密器已关闭")

// Options 是创建 Cipher 的参数。密码和盐都是明文（不是 rclone 配置文件里 obscure 过的形式）。
type Options struct {
	// Password 是密码，不能为空。
	Password string
	// Salt 是盐（rclone 的 password2）；为空时用 rclone 内置的默认盐。
	Salt string
	// FilenameMode 是文件名加密模式："standard"（默认）、"obfuscate"、"off"。
	FilenameMode string
	// DirNameEncrypt 表示是否加密目录名（rclone 默认是 true，这里的零值是 false，调用方要显式设置）。
	DirNameEncrypt bool
	// Encoding 是 standard 模式下密文文件名的编码："base32"（默认）、"base64"、"base32768"。
	Encoding string
	// Suffix 是 off 模式下追加的后缀，必须以 "." 开头；为空时用 ".bin"，"none" 表示不加后缀。
	Suffix string
}

// Cipher 是一套密钥和文件名规则。可以被多个 goroutine 同时使用。
type Cipher struct {
	mu        sync.RWMutex // 保护下面的密钥；Close 时写锁
	closed    bool
	dataKey   [dataKeySize]byte
	nameKey   [nameKeySize]byte
	nameTweak [nameTweakSize]byte
	block     gocipher.Block // 用 nameKey 初始化的 AES-256

	mode           string
	enc            nameEncoding
	dirNameEncrypt bool
	suffix         string
}

// New 按选项派生密钥并创建 Cipher。用完后调用 Close 清零密钥。
func New(opts Options) (*Cipher, error) {
	if opts.Password == "" {
		return nil, errors.New("密码不能为空")
	}
	key, err := deriveKey(opts.Password, opts.Salt)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return newWithKey(opts, key)
}

// deriveKey 用 scrypt 从密码和盐派生 80 字节密钥。调用方负责清零返回值。
func deriveKey(password, salt string) ([]byte, error) {
	saltBytes := defaultSalt
	if salt != "" {
		saltBytes = []byte(salt)
	}
	key, err := scrypt.Key([]byte(password), saltBytes, 16384, 8, 1, keySize)
	if err != nil {
		return nil, fmt.Errorf("派生密钥失败：%w", err)
	}
	return key, nil
}

// newWithKey 用现成的 80 字节密钥创建 Cipher。
// 测试用它构造 rclone 测试向量所用的全零密钥（rclone 在密码为空时使用全零密钥）。
func newWithKey(opts Options, key []byte) (*Cipher, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("密钥长度应为 %d 字节", keySize)
	}
	c := &Cipher{dirNameEncrypt: opts.DirNameEncrypt}

	switch strings.ToLower(opts.FilenameMode) {
	case "", ModeStandard:
		c.mode = ModeStandard
	case ModeObfuscate:
		c.mode = ModeObfuscate
	case ModeOff:
		c.mode = ModeOff
	default:
		return nil, fmt.Errorf("不认识的文件名加密模式 %q", opts.FilenameMode)
	}

	enc, err := newNameEncoding(opts.Encoding)
	if err != nil {
		return nil, err
	}
	c.enc = enc

	switch {
	case opts.Suffix == "":
		c.suffix = DefaultSuffix
	case strings.EqualFold(opts.Suffix, "none"):
		c.suffix = ""
	case !strings.HasPrefix(opts.Suffix, "."):
		return nil, fmt.Errorf("后缀 %q 必须以 \".\" 开头", opts.Suffix)
	default:
		c.suffix = opts.Suffix
	}

	copy(c.dataKey[:], key)
	copy(c.nameKey[:], key[dataKeySize:])
	copy(c.nameTweak[:], key[dataKeySize+nameKeySize:])
	c.block, err = aes.NewCipher(c.nameKey[:])
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("初始化文件名密钥失败：%w", err)
	}
	return c, nil
}

// Close 把内容密钥、文件名密钥和 tweak 清零，之后所有方法（包括正在进行的读取）都返回 ErrClosed。
// 注意：标准库 crypto/aes 内部展开的轮密钥无法从外部清零，这里只能丢弃引用等垃圾回收。
// 可以重复调用。
func (c *Cipher) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	clear(c.dataKey[:])
	clear(c.nameKey[:])
	clear(c.nameTweak[:])
	c.block = nil
}

// FilenameMode 返回文件名加密模式。
func (c *Cipher) FilenameMode() string { return c.mode }
