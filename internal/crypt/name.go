package crypt

// 文件名加密，行为与 rclone backend/crypt/cipher.go 的 EncryptFileName / DecryptFileName /
// EncryptDirName / DecryptDirName 一致（rclone 版权和许可见 crypt.go 的包注释）。

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const nameBlockSize = 16

// 文件名解密的错误。
var (
	ErrNotEncryptedName     = errors.New("不是加密的文件名")
	ErrNameNotBlockMultiple = errors.New("加密文件名长度不是 16 字节的倍数")
	ErrNameTooShort         = errors.New("加密文件名解码后为空")
	ErrNameTooLong          = errors.New("加密文件名太长")
	ErrNameBadPadding       = errors.New("加密文件名填充不对：密码不对或文件名已损坏")
)

// rclone 的 obfuscate 模式用 '!' 做转义字符。
const obfuscQuoteRune = '!'

// ---- 单段加解密 ----

// encryptSegment 用 EME 加密一段文件名（standard 模式）。调用方持有读锁。
func (c *Cipher) encryptSegment(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	padded := pkcs7Pad([]byte(plaintext))
	if len(padded) > emeMaxBlocks*nameBlockSize {
		return "", fmt.Errorf("文件名太长，最多 %d 字节", emeMaxBlocks*nameBlockSize-1)
	}
	ct, err := emeTransform(c.block, c.nameTweak[:], padded, true)
	if err != nil {
		return "", err
	}
	return c.enc.EncodeToString(ct), nil
}

// decryptSegment 解密一段 standard 模式的文件名。调用方持有读锁。
func (c *Cipher) decryptSegment(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	raw, err := c.enc.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("%w：%w", ErrNotEncryptedName, err)
	}
	if len(raw)%nameBlockSize != 0 {
		return "", ErrNameNotBlockMultiple
	}
	if len(raw) == 0 {
		return "", ErrNameTooShort
	}
	if len(raw) > emeMaxBlocks*nameBlockSize {
		return "", ErrNameTooLong
	}
	padded, err := emeTransform(c.block, c.nameTweak[:], raw, false)
	if err != nil {
		return "", err
	}
	plain, err := pkcs7Unpad(padded)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// pkcs7Pad 按 PKCS#7 填充到 16 的倍数（正好是倍数时也补一整组）。
func pkcs7Pad(buf []byte) []byte {
	n := nameBlockSize - len(buf)%nameBlockSize
	out := make([]byte, len(buf), len(buf)+n)
	copy(out, buf)
	for range n {
		out = append(out, byte(n))
	}
	return out
}

// pkcs7Unpad 去掉 PKCS#7 填充。
func pkcs7Unpad(buf []byte) ([]byte, error) {
	l := len(buf)
	if l == 0 || l%nameBlockSize != 0 {
		return nil, ErrNameBadPadding
	}
	n := int(buf[l-1])
	if n == 0 || n > nameBlockSize {
		return nil, ErrNameBadPadding
	}
	for i := range n {
		if buf[l-1-i] != byte(n) {
			return nil, ErrNameBadPadding
		}
	}
	return buf[:l-n], nil
}

// obfuscateSegment 是 rclone 的 obfuscate 算法：按名字和密钥算出轮转量，逐字符轮转。
func (c *Cipher) obfuscateSegment(plaintext string) string {
	if plaintext == "" {
		return ""
	}
	// 不是合法 UTF-8 时不轮转，只加 "!." 前缀
	if !utf8.ValidString(plaintext) {
		return "!." + plaintext
	}

	var dir int
	for _, r := range plaintext {
		dir += int(r)
	}
	dir %= 256

	var result bytes.Buffer
	result.WriteString(strconv.Itoa(dir) + ".")

	// 真正的轮转量再加上文件名密钥
	for _, b := range c.nameKey {
		dir += int(b)
	}

	for _, r := range plaintext {
		switch {
		case r == obfuscQuoteRune:
			result.WriteRune(obfuscQuoteRune)
			result.WriteRune(obfuscQuoteRune)

		case r >= '0' && r <= '9':
			thisdir := dir%9 + 1
			result.WriteRune(rune('0' + (int(r)-'0'+thisdir)%10))

		case (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
			thisdir := dir%25 + 1
			pos := int(r - 'A')
			if pos >= 26 {
				pos -= 6
			}
			pos = (pos + thisdir) % 52
			if pos >= 26 {
				pos += 6
			}
			result.WriteRune(rune('A' + pos))

		case r >= 0xA0 && r <= 0xFF:
			thisdir := dir%95 + 1
			result.WriteRune(rune(0xA0 + (int(r)-0xA0+thisdir)%96))

		case r >= 0x100:
			thisdir := dir%127 + 1
			base := int(r - r%256)
			nr := rune(base + (int(r)-base+thisdir)%256)
			if !utf8.ValidRune(nr) {
				// 轮转后不是合法字符（落进代理区）就原样转义
				result.WriteRune(obfuscQuoteRune)
				result.WriteRune(r)
			} else {
				result.WriteRune(nr)
			}

		default:
			result.WriteRune(r)
		}
	}
	return result.String()
}

// deobfuscateSegment 是 obfuscateSegment 的逆运算。
func (c *Cipher) deobfuscateSegment(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	num, rest, ok := strings.Cut(ciphertext, ".")
	if !ok {
		return "", ErrNotEncryptedName
	}
	if num == "!" {
		return rest, nil
	}
	dir, err := strconv.Atoi(num)
	if err != nil {
		return "", ErrNotEncryptedName
	}
	for _, b := range c.nameKey {
		dir += int(b)
	}

	var result bytes.Buffer
	inQuote := false
	for _, r := range rest {
		switch {
		case inQuote:
			result.WriteRune(r)
			inQuote = false

		case r == obfuscQuoteRune:
			inQuote = true

		case r >= '0' && r <= '9':
			thisdir := dir%9 + 1
			nr := '0' + int(r) - '0' - thisdir
			if nr < '0' {
				nr += 10
			}
			result.WriteRune(rune(nr))

		case (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
			thisdir := dir%25 + 1
			pos := int(r - 'A')
			if pos >= 26 {
				pos -= 6
			}
			pos -= thisdir
			if pos < 0 {
				pos += 52
			}
			if pos >= 26 {
				pos += 6
			}
			result.WriteRune(rune('A' + pos))

		case r >= 0xA0 && r <= 0xFF:
			thisdir := dir%95 + 1
			nr := 0xA0 + int(r) - 0xA0 - thisdir
			if nr < 0xA0 {
				nr += 96
			}
			result.WriteRune(rune(nr))

		case r >= 0x100:
			thisdir := dir%127 + 1
			base := int(r - r%256)
			nr := rune(base + (int(r) - base - thisdir))
			if int(nr) < base {
				nr += 256
			}
			result.WriteRune(nr)

		default:
			result.WriteRune(r)
		}
	}
	return result.String(), nil
}

// ---- 版本后缀（rclone lib/version） ----
//
// rclone 加密文件名时，最后一段末尾（扩展名之前）形如 "-v2001-02-03-040506-123" 的版本后缀保持明文，
// 只加密去掉版本后缀的部分，再把版本后缀插回密文的扩展名之前。为了兼容，这里照做。

const versionLen = len("-v2006-01-02-150405-000")

var versionRegexp = regexp.MustCompile(`-v\d{4}-\d{2}-\d{2}-\d{6}-\d{3}$`)

// splitExt 和 rclone lib/version 的 splitExt 一致：".file" 整个算 base。
func splitExt(name string) (base, ext string) {
	ext = path.Ext(name)
	base = name[:len(name)-len(ext)]
	if ext != "" && base == "" {
		base, ext = ext, base
	}
	return base, ext
}

// versionMatch 判断名字是否带版本后缀（rclone 的 version.Match）。
func versionMatch(name string) bool {
	base, _ := splitExt(name)
	return versionRegexp.MatchString(base)
}

// versionRemove 去掉版本后缀，返回去掉后的名字和版本后缀本身；
// 和 rclone 的 version.Remove 一样，时间不合法（如 13 月）时视为没有版本后缀。
func versionRemove(name string) (rest, ver string, ok bool) {
	base, ext := splitExt(name)
	if len(base) < versionLen || base[len(base)-4] != '-' {
		return name, "", false
	}
	ver = base[len(base)-versionLen:]
	if _, err := time.Parse("-v2006-01-02-150405.000", ver[:versionLen-4]+"."+ver[versionLen-3:]); err != nil {
		return name, "", false
	}
	return base[:len(base)-versionLen] + ext, ver, true
}

// versionAdd 把版本后缀插回名字的扩展名之前（rclone 的 version.Add）。
func versionAdd(name, ver string) string {
	base, ext := splitExt(name)
	return base + ver + ext
}

// ---- 路径 ----

// cryptSegments 逐段加密或解密路径。isFile 表示最后一段是文件名（会保留明文版本后缀）。
// 调用方持有读锁，且 mode 不是 off。
func (c *Cipher) cryptSegments(p string, isFile, encrypt bool) (string, error) {
	segments := strings.Split(p, "/")
	last := len(segments) - 1
	for i, seg := range segments {
		if !c.dirNameEncrypt && i != last {
			continue
		}
		ver, hasVersion := "", false
		if isFile && i == last && versionMatch(seg) {
			var rest string
			rest, ver, hasVersion = versionRemove(seg)
			if hasVersion {
				seg = rest
			}
		}
		var err error
		switch {
		case encrypt && c.mode == ModeStandard:
			seg, err = c.encryptSegment(seg)
		case encrypt:
			seg = c.obfuscateSegment(seg)
		case c.mode == ModeStandard:
			seg, err = c.decryptSegment(seg)
		default:
			seg, err = c.deobfuscateSegment(seg)
		}
		if err != nil {
			return "", err
		}
		if hasVersion {
			seg = versionAdd(seg, ver)
		}
		segments[i] = seg
	}
	return strings.Join(segments, "/"), nil
}

// EncryptPath 加密文件路径（用 "/" 分隔的相对路径，最后一段是文件名），
// 等同于 rclone 的 EncryptFileName。目录名是否加密由 DirNameEncrypt 决定；off 模式下整个路径加后缀。
func (c *Cipher) EncryptPath(p string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return "", ErrClosed
	}
	if c.mode == ModeOff {
		return p + c.suffix, nil
	}
	return c.cryptSegments(p, true, true)
}

// DecryptPath 解密文件路径，等同于 rclone 的 DecryptFileName。
func (c *Cipher) DecryptPath(p string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return "", ErrClosed
	}
	if c.mode == ModeOff {
		rest := len(p) - len(c.suffix)
		if rest <= 0 || !strings.HasSuffix(p, c.suffix) {
			return "", ErrNotEncryptedName
		}
		dec := p[:rest]
		if versionMatch(dec) {
			if unversioned, _, _ := versionRemove(dec); unversioned == "" {
				return "", ErrNotEncryptedName
			}
		}
		return dec, nil
	}
	return c.cryptSegments(p, true, false)
}

// EncryptDirPath 加密目录路径，等同于 rclone 的 EncryptDirName：
// off 模式或不加密目录名时原样返回；最后一段的版本后缀也一起加密。
func (c *Cipher) EncryptDirPath(p string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return "", ErrClosed
	}
	if c.mode == ModeOff || !c.dirNameEncrypt {
		return p, nil
	}
	return c.cryptSegments(p, false, true)
}

// DecryptDirPath 解密目录路径，等同于 rclone 的 DecryptDirName。
// 和 rclone 一样，rclone v1.76 之前创建的、末段带明文版本后缀的旧式目录名也能解出来。
func (c *Cipher) DecryptDirPath(p string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return "", ErrClosed
	}
	if c.mode == ModeOff || !c.dirNameEncrypt {
		return p, nil
	}
	out, err := c.cryptSegments(p, false, false)
	if err != nil && versionMatch(path.Base(p)) {
		if legacy, legacyErr := c.cryptSegments(p, true, false); legacyErr == nil {
			return legacy, nil
		}
	}
	return out, err
}

// EncryptName 加密单个文件名（不含 "/"）。off 模式下加后缀。
func (c *Cipher) EncryptName(name string) (string, error) {
	if strings.Contains(name, "/") {
		return "", errors.New("文件名不能含有 \"/\"")
	}
	return c.EncryptPath(name)
}

// DecryptName 解密单个文件名（不含 "/"）。
func (c *Cipher) DecryptName(name string) (string, error) {
	if strings.Contains(name, "/") {
		return "", ErrNotEncryptedName
	}
	return c.DecryptPath(name)
}

// EncryptDirName 加密单个目录名（不含 "/"）。off 模式或不加密目录名时原样返回。
func (c *Cipher) EncryptDirName(name string) (string, error) {
	if strings.Contains(name, "/") {
		return "", errors.New("目录名不能含有 \"/\"")
	}
	return c.EncryptDirPath(name)
}

// DecryptDirName 解密单个目录名（不含 "/"）。
func (c *Cipher) DecryptDirName(name string) (string, error) {
	if strings.Contains(name, "/") {
		return "", ErrNotEncryptedName
	}
	return c.DecryptDirPath(name)
}
