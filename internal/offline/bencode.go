package offline

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// 一个最小的 bencode 解析器，只用来从种子文件里找出 info 字典的原始字节、算 infohash。

var errBadTorrent = errors.New("种子文件格式不对")

const maxBencodeDepth = 64

// bvalue 是解析出来的值。只保留算 infohash 需要的东西：字典的键和原始字节、整数、字符串。
type bvalue struct {
	raw  []byte            // 这个值在原文里的完整字节
	dict map[string]bvalue // 字典
	str  []byte            // 字符串
	num  int64             // 整数
	kind byte              // 'd' 'l' 'i' 's'
}

type bdecoder struct {
	b []byte
	i int
}

func (d *bdecoder) value(depth int) (bvalue, error) {
	if depth > maxBencodeDepth || d.i >= len(d.b) {
		return bvalue{}, errBadTorrent
	}
	start := d.i
	switch c := d.b[d.i]; {
	case c == 'i':
		d.i++
		n, err := d.int('e')
		if err != nil {
			return bvalue{}, err
		}
		return bvalue{raw: d.b[start:d.i], num: n, kind: 'i'}, nil
	case c == 'l':
		d.i++
		for {
			if d.i >= len(d.b) {
				return bvalue{}, errBadTorrent
			}
			if d.b[d.i] == 'e' {
				d.i++
				return bvalue{raw: d.b[start:d.i], kind: 'l'}, nil
			}
			if _, err := d.value(depth + 1); err != nil {
				return bvalue{}, err
			}
		}
	case c == 'd':
		d.i++
		m := map[string]bvalue{}
		for {
			if d.i >= len(d.b) {
				return bvalue{}, errBadTorrent
			}
			if d.b[d.i] == 'e' {
				d.i++
				return bvalue{raw: d.b[start:d.i], dict: m, kind: 'd'}, nil
			}
			k, err := d.str()
			if err != nil {
				return bvalue{}, err
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return bvalue{}, err
			}
			m[string(k)] = v
		}
	case c >= '0' && c <= '9':
		s, err := d.str()
		if err != nil {
			return bvalue{}, err
		}
		return bvalue{raw: d.b[start:d.i], str: s, kind: 's'}, nil
	}
	return bvalue{}, errBadTorrent
}

// int 读一个十进制整数，直到 end 为止（end 被消耗掉）。
func (d *bdecoder) int(end byte) (int64, error) {
	neg := false
	if d.i < len(d.b) && d.b[d.i] == '-' {
		neg = true
		d.i++
	}
	var n int64
	digits := 0
	for d.i < len(d.b) && d.b[d.i] != end {
		c := d.b[d.i]
		if c < '0' || c > '9' || n > (1<<62)/10 {
			return 0, errBadTorrent
		}
		n = n*10 + int64(c-'0')
		digits++
		d.i++
	}
	if d.i >= len(d.b) || digits == 0 {
		return 0, errBadTorrent
	}
	d.i++
	if neg {
		n = -n
	}
	return n, nil
}

func (d *bdecoder) str() ([]byte, error) {
	if d.i >= len(d.b) || d.b[d.i] < '0' || d.b[d.i] > '9' {
		return nil, errBadTorrent
	}
	n, err := d.int(':')
	if err != nil || n < 0 || n > int64(len(d.b)-d.i) {
		return nil, errBadTorrent
	}
	s := d.b[d.i : d.i+int(n)]
	d.i += int(n)
	return s, nil
}

// torrentInfoHash 算种子的 infohash（40 位小写十六进制）：v1 和混合种子是 sha1(info)，
// 纯 v2 种子（meta version 2 且没有 pieces）是 sha256(info) 的前 20 字节，和 qBittorrent、Transmission 的显示一致。
func torrentInfoHash(torrent []byte) (string, error) {
	d := &bdecoder{b: torrent}
	top, err := d.value(0)
	if err != nil {
		return "", err
	}
	if top.kind != 'd' || d.i != len(torrent) {
		return "", errBadTorrent
	}
	info, ok := top.dict["info"]
	if !ok || info.kind != 'd' {
		return "", errBadTorrent
	}
	if mv, ok := info.dict["meta version"]; ok && mv.kind == 'i' && mv.num == 2 {
		if _, hasPieces := info.dict["pieces"]; !hasPieces {
			sum := sha256.Sum256(info.raw)
			return hex.EncodeToString(sum[:20]), nil
		}
	}
	sum := sha1.Sum(info.raw)
	return hex.EncodeToString(sum[:]), nil
}
