package crypt

// EME（ECB-Mix-ECB）宽块加密模式，Halevi 和 Rogaway 在 2003 年的论文
// “A Parallelizable Enciphering Mode” 中提出。rclone 用它加密文件名：
// 同一个名字总是得到同一个密文，开头相同的名字也不会有相同的密文前缀。
//
// 算法参照 github.com/rfjakob/eme（Copyright (c) 2015 Jakob Unterwurzacher，MIT 许可），
// 按论文重新实现，不依赖该库。

import (
	gocipher "crypto/cipher"
	"crypto/subtle"
	"errors"
)

// emeMaxBlocks 是 EME 一次能处理的最多分组数（16 字节一组，共 2048 字节）。
const emeMaxBlocks = 16 * 8

var errEMELength = errors.New("EME 输入长度必须是 16 的倍数，且在 16 到 2048 字节之间")

// emeMultByTwo 在 GF(2^128) 上乘 2（小端字节序，EME-32 草案 Figure 4.1），常量时间。
func emeMultByTwo(out, in []byte) {
	var tmp [16]byte
	tmp[0] = (in[0] << 1) ^ (135 & byte(-(in[15] >> 7)))
	for j := 1; j < 16; j++ {
		tmp[j] = (in[j] << 1) | (in[j-1] >> 7)
	}
	copy(out, tmp[:])
}

// emeTransform 用分组密码 bc（必须是 16 字节分组）和 16 字节 tweak 对 in 做 EME 加密或解密，
// 返回新分配的结果。
func emeTransform(bc gocipher.Block, tweak, in []byte, encrypt bool) ([]byte, error) {
	if bc.BlockSize() != 16 || len(tweak) != 16 {
		return nil, errors.New("EME 只支持 16 字节分组和 16 字节 tweak")
	}
	if len(in) == 0 || len(in)%16 != 0 || len(in)/16 > emeMaxBlocks {
		return nil, errEMELength
	}
	m := len(in) / 16
	aesOp := bc.Encrypt
	if !encrypt {
		aesOp = bc.Decrypt
	}

	// L_j = 2^(j+1) * AES_enc(K, 0)，注意这里始终用加密方向
	L := make([]byte, m*16)
	var li [16]byte
	bc.Encrypt(li[:], li[:])
	for j := 0; j < m; j++ {
		emeMultByTwo(li[:], li[:])
		copy(L[j*16:], li[:])
	}

	out := make([]byte, len(in))
	var pp [16]byte
	// 第一遍：PPP_j = AES(K, P_j xor L_j)
	for j := 0; j < m; j++ {
		subtle.XORBytes(pp[:], in[j*16:(j+1)*16], L[j*16:(j+1)*16])
		aesOp(out[j*16:(j+1)*16], pp[:])
	}

	// MP = (xor 所有 PPP_j) xor T；MC = AES(K, MP)；M = MP xor MC
	var mp, mc, mm [16]byte
	subtle.XORBytes(mp[:], out[0:16], tweak)
	for j := 1; j < m; j++ {
		subtle.XORBytes(mp[:], mp[:], out[j*16:(j+1)*16])
	}
	aesOp(mc[:], mp[:])
	subtle.XORBytes(mm[:], mp[:], mc[:])

	// CCC_j = 2^(j-1) * M xor PPP_j（j >= 1）
	for j := 1; j < m; j++ {
		emeMultByTwo(mm[:], mm[:])
		subtle.XORBytes(out[j*16:(j+1)*16], out[j*16:(j+1)*16], mm[:])
	}

	// CCC_0 = (xor 其余 CCC_j) xor T xor MC
	var ccc0 [16]byte
	subtle.XORBytes(ccc0[:], mc[:], tweak)
	for j := 1; j < m; j++ {
		subtle.XORBytes(ccc0[:], ccc0[:], out[j*16:(j+1)*16])
	}
	copy(out[0:16], ccc0[:])

	// 第二遍：C_j = AES(K, CCC_j) xor L_j
	for j := 0; j < m; j++ {
		blk := out[j*16 : (j+1)*16]
		aesOp(blk, blk)
		subtle.XORBytes(blk, blk, L[j*16:(j+1)*16])
	}
	return out, nil
}
