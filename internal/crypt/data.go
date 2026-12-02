package crypt

// 文件内容加密，格式与 rclone backend/crypt/cipher.go 一致（rclone 版权和许可见 crypt.go 的包注释）。

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/nacl/secretbox"
)

// 内容格式常量。
const (
	fileMagic       = "RCLONE\x00\x00"
	fileMagicSize   = 8 // len(fileMagic)
	fileNonceSize   = 24
	FileHeaderSize  = fileMagicSize + fileNonceSize // 32 字节文件头
	blockHeaderSize = secretbox.Overhead            // 每块 16 字节认证码
	BlockDataSize   = 64 * 1024                     // 每块明文 64KiB
	blockSize       = blockHeaderSize + BlockDataSize
)

// 内容解密的错误。
var (
	ErrFileTooShort = errors.New("加密文件太短，缺少文件头")
	ErrBadMagic     = errors.New("不是加密文件：文件头标识不对")
	ErrBadBlockSize = errors.New("加密文件大小不合法：末块不完整")
	ErrAuthFailed   = errors.New("数据块认证失败：密码不对或文件已损坏")
	ErrTruncated    = errors.New("加密文件被截断：读到的数据比预期少")
	ErrBadRange     = errors.New("读取范围不合法")

	errRandNonce = errors.New("生成随机 nonce 失败")
)

// EncryptedSize 返回 n 字节明文加密后的大小。
func EncryptedSize(n int64) int64 {
	blocks, residue := n/BlockDataSize, n%BlockDataSize
	size := int64(FileHeaderSize) + blocks*blockSize
	if residue != 0 {
		size += blockHeaderSize + residue
	}
	return size
}

// DecryptedSize 返回 n 字节密文解密后的大小；n 不可能是合法密文的大小时返回错误。
func DecryptedSize(n int64) (int64, error) {
	n -= FileHeaderSize
	if n < 0 {
		return 0, ErrFileTooShort
	}
	blocks, residue := n/blockSize, n%blockSize
	size := blocks * BlockDataSize
	if residue != 0 {
		residue -= blockHeaderSize
		if residue <= 0 {
			return 0, ErrBadBlockSize
		}
	}
	return size + residue, nil
}

// ---- nonce ----

// nonce 是 secretbox 的 24 字节 nonce，按小端当作一个大整数逐块加 1。
type nonce [fileNonceSize]byte

// carry 从第 i 字节开始进 1。
func (n *nonce) carry(i int) {
	for ; i < len(n); i++ {
		n[i]++
		if n[i] != 0 {
			break
		}
	}
}

// increment 加 1（rclone 的 nonce.increment）。
func (n *nonce) increment() { n.carry(0) }

// add 加上一个 uint64（rclone 的 nonce.add），用于跳到第 x 块。
func (n *nonce) add(x uint64) {
	var carry uint16
	for i := range 8 {
		carry += uint16(n[i]) + uint16(byte(x))
		x >>= 8
		n[i] = byte(carry)
		carry >>= 8
	}
	if carry != 0 {
		n.carry(8)
	}
}

// ---- 加密 ----

// encryptReader 流式加密：先输出文件头，再逐块输出 secretbox 密文。
type encryptReader struct {
	c     *Cipher
	in    io.Reader
	nonce nonce
	plain []byte // 读明文用，BlockDataSize
	out   []byte // 待输出的数据
	pos   int
	err   error // 明文读完（io.EOF）或出错后记下，输出完缓冲后返回
}

// NewEncryptReader 返回一个读取即得到 r 加密后内容的 Reader（文件头 nonce 随机生成）。
// 输出的总长度是 EncryptedSize(明文长度)。r 返回的非 EOF 错误会原样传出。
func (c *Cipher) NewEncryptReader(r io.Reader) (io.Reader, error) {
	var n nonce
	if _, err := io.ReadFull(rand.Reader, n[:]); err != nil {
		return nil, fmt.Errorf("%w：%w", errRandNonce, err)
	}
	return c.newEncryptReader(r, n)
}

func (c *Cipher) newEncryptReader(r io.Reader, n nonce) (*encryptReader, error) {
	c.mu.RLock()
	closed := c.closed
	c.mu.RUnlock()
	if closed {
		return nil, ErrClosed
	}
	e := &encryptReader{
		c:     c,
		in:    r,
		nonce: n,
		plain: make([]byte, BlockDataSize),
		out:   make([]byte, 0, blockSize),
	}
	e.out = append(e.out, fileMagic...)
	e.out = append(e.out, n[:]...)
	return e, nil
}

func (e *encryptReader) Read(p []byte) (int, error) {
	if e.pos >= len(e.out) {
		if e.err != nil {
			return 0, e.err
		}
		n, err := readFill(e.in, e.plain)
		if err != nil {
			e.err = err
		}
		if n == 0 {
			if e.err == nil {
				e.err = io.EOF
			}
			return 0, e.err
		}
		e.c.mu.RLock()
		if e.c.closed {
			e.c.mu.RUnlock()
			e.err = ErrClosed
			return 0, e.err
		}
		e.out = secretbox.Seal(e.out[:0], e.plain[:n], (*[24]byte)(&e.nonce), &e.c.dataKey)
		e.c.mu.RUnlock()
		e.pos = 0
		e.nonce.increment()
	}
	n := copy(p, e.out[e.pos:])
	e.pos += n
	return n, nil
}

// readFill 尽量读满 buf，直到读满或出错；返回读到的字节数和遇到的错误（可能是 io.EOF）。
func readFill(r io.Reader, buf []byte) (n int, err error) {
	for n < len(buf) && err == nil {
		var nn int
		nn, err = r.Read(buf[n:])
		n += nn
	}
	if n == len(buf) && err == io.EOF {
		err = nil // 读满了，EOF 留给下一次
	}
	return n, err
}

// ---- 解密 ----

// OpenFunc 打开底层密文从 off 开始的 length 字节（length < 0 表示到末尾）。
type OpenFunc func(ctx context.Context, off, length int64) (io.ReadCloser, error)

// DecryptRange 解密明文 [off, off+length) 这一段（length < 0 表示到末尾，超过末尾的部分截掉）。
// encSize 是密文总大小。它按 64KiB 块对齐算出需要的密文范围，通过 open 只读这些块，
// 只把需要的明文字节交给调用方。文件头的标识不对返回 ErrBadMagic，块认证失败返回 ErrAuthFailed。
//
// 读取文件头和第一个需要的块时如果中间不隔别的块，只调用一次 open；否则调用两次（先读 32 字节文件头）。
func (c *Cipher) DecryptRange(ctx context.Context, open OpenFunc, encSize, off, length int64) (io.ReadCloser, error) {
	plainSize, err := DecryptedSize(encSize)
	if err != nil {
		return nil, err
	}
	if off < 0 || off > plainSize {
		return nil, fmt.Errorf("%w：起点 %d，明文大小 %d", ErrBadRange, off, plainSize)
	}
	if length < 0 || length > plainSize-off {
		length = plainSize - off
	}
	c.mu.RLock()
	closed := c.closed
	c.mu.RUnlock()
	if closed {
		return nil, ErrClosed
	}

	firstBlock := off / BlockDataSize
	var lastBlock int64 // 包含
	if length > 0 {
		lastBlock = (off + length - 1) / BlockDataSize
	}
	encStart := int64(FileHeaderSize) + firstBlock*blockSize
	encEnd := min(int64(FileHeaderSize)+(lastBlock+1)*blockSize, encSize)
	if length == 0 {
		encEnd = encStart
	}

	d := &decryptReader{
		c:         c,
		ctx:       ctx,
		plainSize: plainSize,
		block:     firstBlock,
		skip:      int(off - firstBlock*BlockDataSize),
		remaining: length,
		in:        make([]byte, blockSize),
		plain:     make([]byte, 0, BlockDataSize),
	}

	// 读文件头
	var rc io.ReadCloser
	if firstBlock == 0 {
		rc, err = open(ctx, 0, encEnd)
		if err != nil {
			return nil, err
		}
		if err := d.readHeader(io.LimitReader(rc, encEnd)); err != nil {
			rc.Close()
			return nil, err
		}
		d.rc = rc
		d.r = io.LimitReader(rc, encEnd-FileHeaderSize)
	} else {
		hrc, err := open(ctx, 0, FileHeaderSize)
		if err != nil {
			return nil, err
		}
		err = d.readHeader(io.LimitReader(hrc, FileHeaderSize))
		hrc.Close()
		if err != nil {
			return nil, err
		}
		if length == 0 {
			d.rc = io.NopCloser(bytes.NewReader(nil))
			d.r = d.rc
			return d, nil
		}
		rc, err = open(ctx, encStart, encEnd-encStart)
		if err != nil {
			return nil, err
		}
		d.rc = rc
		d.r = io.LimitReader(rc, encEnd-encStart)
	}
	d.nonce.add(uint64(firstBlock))
	return d, nil
}

// decryptReader 逐块解密一段范围。
type decryptReader struct {
	c         *Cipher
	ctx       context.Context
	rc        io.ReadCloser
	r         io.Reader
	nonce     nonce
	plainSize int64
	block     int64 // 下一个要解密的块号
	skip      int   // 第一块开头要丢掉的明文字节数
	remaining int64 // 还要交给调用方的明文字节数
	in        []byte
	plain     []byte // 解密输出的缓冲，逐块复用
	buf       []byte // 当前块里还没交出去的明文
	err       error
}

func (d *decryptReader) readHeader(r io.Reader) error {
	var hdr [FileHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrFileTooShort
		}
		return err
	}
	if string(hdr[:fileMagicSize]) != fileMagic {
		return ErrBadMagic
	}
	copy(d.nonce[:], hdr[fileMagicSize:])
	return nil
}

func (d *decryptReader) Read(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	if d.remaining <= 0 {
		d.err = io.EOF
		return 0, d.err
	}
	if len(d.buf) == 0 {
		if err := d.fill(); err != nil {
			d.err = err
			return 0, err
		}
	}
	n := copy(p, d.buf[:min(int64(len(d.buf)), d.remaining)])
	d.buf = d.buf[n:]
	d.remaining -= int64(n)
	return n, nil
}

// fill 读入并解密下一块。
func (d *decryptReader) fill() error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	// 这一块的明文长度：除最后一块外都是 BlockDataSize
	plainLen := min(int64(BlockDataSize), d.plainSize-d.block*BlockDataSize)
	in := d.in[:blockHeaderSize+plainLen]
	if _, err := io.ReadFull(d.r, in); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	d.c.mu.RLock()
	if d.c.closed {
		d.c.mu.RUnlock()
		return ErrClosed
	}
	out, ok := secretbox.Open(d.plain[:0], in, (*[24]byte)(&d.nonce), &d.c.dataKey)
	d.c.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w（第 %d 块）", ErrAuthFailed, d.block)
	}
	d.nonce.increment()
	d.block++
	if d.skip > 0 {
		out = out[d.skip:]
		d.skip = 0
	}
	d.buf = out
	return nil
}

// Close 关闭底层的密文读取。
func (d *decryptReader) Close() error {
	if d.err == nil {
		d.err = errors.New("已关闭")
	}
	return d.rc.Close()
}
