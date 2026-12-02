package crypt

// 兼容性测试向量逐字取自 rclone 的 backend/crypt/cipher_test.go
// （https://github.com/rclone/rclone，Copyright (C) 2012 by Nick Craig-Wood，MIT 许可）。
// rclone 的测试用空密码构造 Cipher，此时它使用全零密钥；这里用 newWithKey 传入 80 字节全零密钥得到同样的状态。
// 生产代码的 New 不接受空密码。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path"
	"strings"
	"testing"
)

type vec struct{ in, want string }

// zeroCipher 构造和 rclone 测试里 newCipher(mode, "", "", dirEnc, enc) 等价的全零密钥 Cipher。
func zeroCipher(t *testing.T, mode, encoding string, dirEnc bool, suffix string) *Cipher {
	t.Helper()
	c, err := newWithKey(Options{FilenameMode: mode, Encoding: encoding, DirNameEncrypt: dirEnc, Suffix: suffix}, make([]byte, keySize))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustEnc(t *testing.T, s string) nameEncoding {
	t.Helper()
	e, err := newNameEncoding(s)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// ---- 密钥派生（rclone TestKey） ----

func TestKeyVectors(t *testing.T) {
	for _, tc := range []struct {
		password, salt   string
		dataKey, nameKey [32]byte
		nameTweak        [16]byte
	}{
		{"potato", "",
			[32]byte{0x74, 0x55, 0xC7, 0x1A, 0xB1, 0x7C, 0x86, 0x5B, 0x84, 0x71, 0xF4, 0x7B, 0x79, 0xAC, 0xB0, 0x7E, 0xB3, 0x1D, 0x56, 0x78, 0xB8, 0x0C, 0x7E, 0x2E, 0xAF, 0x4F, 0xC8, 0x06, 0x6A, 0x9E, 0xE4, 0x68},
			[32]byte{0x76, 0x5D, 0xA2, 0x7A, 0xB1, 0x5D, 0x77, 0xF9, 0x57, 0x96, 0x71, 0x1F, 0x7B, 0x93, 0xAD, 0x63, 0xBB, 0xB4, 0x84, 0x07, 0x2E, 0x71, 0x80, 0xA8, 0xD1, 0x7A, 0x9B, 0xBE, 0xC1, 0x42, 0x70, 0xD0},
			[16]byte{0xC1, 0x8D, 0x59, 0x32, 0xF5, 0x5B, 0x28, 0x28, 0xC5, 0xE1, 0xE8, 0x72, 0x15, 0x52, 0x03, 0x10}},
		{"Potato", "",
			[32]byte{0xAE, 0xEA, 0x6A, 0xD3, 0x47, 0xDF, 0x75, 0xB9, 0x63, 0xCE, 0x12, 0xF5, 0x76, 0x23, 0xE9, 0x46, 0xD4, 0x2E, 0xD8, 0xBF, 0x3E, 0x92, 0x8B, 0x39, 0x24, 0x37, 0x94, 0x13, 0x3E, 0x5E, 0xF7, 0x5E},
			[32]byte{0x54, 0xF7, 0x02, 0x6E, 0x8A, 0xFC, 0x56, 0x0A, 0x86, 0x63, 0x6A, 0xAB, 0x2C, 0x9C, 0x51, 0x62, 0xE5, 0x1A, 0x12, 0x23, 0x51, 0x83, 0x6E, 0xAF, 0x50, 0x42, 0x0F, 0x98, 0x1C, 0x86, 0x0A, 0x19},
			[16]byte{0xF8, 0xC1, 0xB6, 0x27, 0x2D, 0x52, 0x9B, 0x4A, 0x8F, 0xDA, 0xEB, 0x42, 0x4A, 0x28, 0xDD, 0xF3}},
		{"potato", "sausage",
			[32]byte{0x8e, 0x9b, 0x6b, 0x99, 0xf8, 0x69, 0x4, 0x67, 0xa0, 0x71, 0xf9, 0xcb, 0x92, 0xd0, 0xaa, 0x78, 0x7f, 0x8f, 0xf1, 0x78, 0xbe, 0xc9, 0x6f, 0x99, 0x9f, 0xd5, 0x20, 0x6e, 0x64, 0x4a, 0x1b, 0x50},
			[32]byte{0x3e, 0xa9, 0x5e, 0xf6, 0x81, 0x78, 0x2d, 0xc9, 0xd9, 0x95, 0x5d, 0x22, 0x5b, 0xfd, 0x44, 0x2c, 0x6f, 0x5d, 0x68, 0x97, 0xb0, 0x29, 0x1, 0x5c, 0x6f, 0x46, 0x2e, 0x2a, 0x9d, 0xae, 0x2c, 0xe3},
			[16]byte{0xf1, 0x7f, 0xd7, 0x14, 0x1d, 0x65, 0x27, 0x4f, 0x36, 0x3f, 0xc2, 0xa0, 0x4d, 0xd2, 0x14, 0x8a}},
		{"potato", "Sausage",
			[32]byte{0xda, 0x81, 0x8c, 0x67, 0xef, 0x11, 0xf, 0xc8, 0xd5, 0xc8, 0x62, 0x4b, 0x7f, 0xe2, 0x9e, 0x35, 0x35, 0xb0, 0x8d, 0x79, 0x84, 0x89, 0xac, 0xcb, 0xa0, 0xff, 0x2, 0x72, 0x3, 0x1a, 0x5e, 0x64},
			[32]byte{0x2, 0x81, 0x7e, 0x7b, 0xea, 0x99, 0x81, 0x5a, 0xd0, 0x2d, 0xb9, 0x64, 0x48, 0xb0, 0x28, 0x27, 0x7c, 0x20, 0xb4, 0xd4, 0xa4, 0x68, 0xad, 0x4e, 0x5c, 0x29, 0xf, 0x79, 0xef, 0xee, 0xdb, 0x3b},
			[16]byte{0x9a, 0xb5, 0xb, 0x3d, 0xcb, 0x60, 0x59, 0x55, 0xa5, 0x4d, 0xe6, 0xb6, 0x47, 0x3, 0x23, 0xe2}},
	} {
		c, err := New(Options{Password: tc.password, Salt: tc.salt})
		if err != nil {
			t.Fatal(err)
		}
		if c.dataKey != tc.dataKey || c.nameKey != tc.nameKey || c.nameTweak != tc.nameTweak {
			t.Errorf("password=%q salt=%q 派生的密钥和 rclone 不一致", tc.password, tc.salt)
		}
		c.Close()
		if c.dataKey != [32]byte{} || c.nameKey != [32]byte{} || c.nameTweak != [16]byte{} {
			t.Error("Close 之后密钥没有清零")
		}
	}
}

// ---- 文件名编码（rclone TestEncodeFileName*） ----

func TestEncodingVectors(t *testing.T) {
	cases := map[string][]vec{
		"base32": {
			{"", ""}, {"1", "64"}, {"12", "64p0"}, {"123", "64p36"}, {"1234", "64p36d0"}, {"12345", "64p36d1l"},
			{"123456", "64p36d1l6o"}, {"1234567", "64p36d1l6org"}, {"12345678", "64p36d1l6orjg"},
			{"123456789", "64p36d1l6orjge8"}, {"1234567890", "64p36d1l6orjge9g"}, {"12345678901", "64p36d1l6orjge9g64"},
			{"123456789012", "64p36d1l6orjge9g64p0"}, {"1234567890123", "64p36d1l6orjge9g64p36"},
			{"12345678901234", "64p36d1l6orjge9g64p36d0"}, {"123456789012345", "64p36d1l6orjge9g64p36d1l"},
			{"1234567890123456", "64p36d1l6orjge9g64p36d1l6o"},
		},
		"base64": {
			{"", ""}, {"1", "MQ"}, {"12", "MTI"}, {"123", "MTIz"}, {"1234", "MTIzNA"}, {"12345", "MTIzNDU"},
			{"123456", "MTIzNDU2"}, {"1234567", "MTIzNDU2Nw"}, {"12345678", "MTIzNDU2Nzg"}, {"123456789", "MTIzNDU2Nzg5"},
			{"1234567890", "MTIzNDU2Nzg5MA"}, {"12345678901", "MTIzNDU2Nzg5MDE"}, {"123456789012", "MTIzNDU2Nzg5MDEy"},
			{"1234567890123", "MTIzNDU2Nzg5MDEyMw"}, {"12345678901234", "MTIzNDU2Nzg5MDEyMzQ"},
			{"123456789012345", "MTIzNDU2Nzg5MDEyMzQ1"}, {"1234567890123456", "MTIzNDU2Nzg5MDEyMzQ1Ng"},
		},
		"base32768": {
			{"", ""}, {"1", "㼿"}, {"12", "㻙ɟ"}, {"123", "㻙ⲿ"}, {"1234", "㻙ⲍƟ"}, {"12345", "㻙ⲍ⍟"},
			{"123456", "㻙ⲍ⍆ʏ"}, {"1234567", "㻙ⲍ⍆觟"}, {"12345678", "㻙ⲍ⍆觓ɧ"}, {"123456789", "㻙ⲍ⍆觓栯"},
			{"1234567890", "㻙ⲍ⍆觓栩ɣ"}, {"12345678901", "㻙ⲍ⍆觓栩朧"}, {"123456789012", "㻙ⲍ⍆觓栩朤ʅ"},
			{"1234567890123", "㻙ⲍ⍆觓栩朤談"}, {"12345678901234", "㻙ⲍ⍆觓栩朤諆ɔ"},
			{"123456789012345", "㻙ⲍ⍆觓栩朤諆媕"}, {"1234567890123456", "㻙ⲍ⍆觓栩朤諆媕䆿"},
		},
	}
	for name, vs := range cases {
		enc := mustEnc(t, name)
		for _, v := range vs {
			if got := enc.EncodeToString([]byte(v.in)); got != v.want {
				t.Errorf("%s 编码 %q = %q，期望 %q", name, v.in, got, v.want)
			}
			back, err := enc.DecodeString(v.want)
			if err != nil || string(back) != v.in {
				t.Errorf("%s 解码 %q = %q, %v", name, v.want, back, err)
			}
			if name == "base32" {
				back, err := enc.DecodeString(strings.ToUpper(v.want))
				if err != nil || string(back) != v.in {
					t.Errorf("base32 大写解码 %q = %q, %v", v.want, back, err)
				}
			}
		}
	}
}

func TestDecodeErrors(t *testing.T) {
	for _, tc := range []struct{ enc, in string }{
		{"base32", "64="}, {"base32", "!"}, {"base32", "hello=hello"},
		{"base64", "64="}, {"base64", "!"}, {"base64", "Hello=Hello"},
		{"base32768", "㼿c"}, {"base32768", "!"}, {"base32768", "㻙ⲿ=㻙ⲿ"},
	} {
		if _, err := mustEnc(t, tc.enc).DecodeString(tc.in); err == nil {
			t.Errorf("%s 解码 %q 应该失败", tc.enc, tc.in)
		}
	}
	// rclone 报告的出错位置
	for in, pos := range map[string]int{"㼿c": 1, "!": 0, "㻙ⲿ=㻙ⲿ": 2} {
		_, err := base32768Safe.DecodeString(in)
		var be base32768Error
		if !errors.As(err, &be) || int(be) != pos {
			t.Errorf("base32768 解码 %q 的错误位置 = %v，期望 %d", in, err, pos)
		}
	}
}

// ---- 单段加密（rclone TestEncryptSegment*） ----

var segmentVectors = map[string][]vec{
	"base32": {
		{"", ""},
		{"1", "p0e52nreeaj0a5ea7s64m4j72s"},
		{"12", "l42g6771hnv3an9cgc8cr2n1ng"},
		{"123", "qgm4avr35m5loi1th53ato71v0"},
		{"1234", "8ivr2e9plj3c3esisjpdisikos"},
		{"12345", "rh9vu63q3o29eqmj4bg6gg7s44"},
		{"123456", "bn717l3alepn75b2fb2ejmi4b4"},
		{"1234567", "n6bo9jmb1qe3b1ogtj5qkf19k8"},
		{"12345678", "u9t24j7uaq94dh5q53m3s4t9ok"},
		{"123456789", "37hn305g6j12d1g0kkrl7ekbs4"},
		{"1234567890", "ot8d91eplaglb62k2b1trm2qv0"},
		{"12345678901", "h168vvrgb53qnrtvvmb378qrcs"},
		{"123456789012", "s3hsdf9e29ithrqbjqu01t8q2s"},
		{"1234567890123", "cf3jimlv1q2oc553mv7s3mh3eo"},
		{"12345678901234", "moq0uqdlqrblrc5pa5u5c7hq9g"},
		{"123456789012345", "eeam3li4rnommi3a762h5n7meg"},
		{"1234567890123456", "mijbj0frqf6ms7frcr6bd9h0env53jv96pjaaoirk7forcgpt70g"},
	},
	"base64": {
		{"", ""},
		{"1", "yBxRX25ypgUVyj8MSxJnFw"},
		{"12", "qQUDHOGN_jVdLIMQzYrhvA"},
		{"123", "1CxFf2Mti1xIPYlGruDh-A"},
		{"1234", "RL-xOTmsxsG7kuTy2XJUxw"},
		{"12345", "3FP_GHoeBJdq0yLgaED8IQ"},
		{"123456", "Xc4T1Gqrs3OVYnrE6dpEWQ"},
		{"1234567", "uZeEzssOnDWHEOzLqjwpog"},
		{"12345678", "8noiTP5WkkbEuijsPhOpxQ"},
		{"123456789", "GeNxgLA0wiaGAKU3U7qL4Q"},
		{"1234567890", "x1DUhdmqoVWYVBLD3dha-A"},
		{"12345678901", "iEyP_3BZR6vvv_2WM6NbZw"},
		{"123456789012", "4OPGvS4SZdjvS568APUaFw"},
		{"1234567890123", "Y8c5Wr8OhYYUo7fPwdojdg"},
		{"12345678901234", "tjQPabXW112wuVF8Vh46TA"},
		{"123456789012345", "c5Vh1kTd8WtIajmFEtz2dA"},
		{"1234567890123456", "tKa5gfvTzW4d-2bMtqYgdf5Rz-k2ZqViW6HfjbIZ6cE"},
	},
	"base32768": {
		{"", ""},
		{"1", "詮㪗鐮僀伎作㻖㢧⪟"},
		{"12", "竢朧䉱虃光塬䟛⣡蓟"},
		{"123", "遶㞟鋅缕袡鲅ⵝ蝁ꌟ"},
		{"1234", "䢟銮䵵狌㐜燳谒颴詟"},
		{"12345", "钉Ꞇ㖃蚩憶狫朰杜㜿"},
		{"123456", "啇ᚵⵕ憗䋫➫➓肤卟"},
		{"1234567", "茫螓翁連劘樓㶔抉矟"},
		{"12345678", "龝☳䘊辄岅較络㧩襟"},
		{"123456789", "ⲱ苀㱆犂媐Ꮤ锇惫靟"},
		{"1234567890", "計宁憕偵匢皫╛纺ꌟ"},
		{"12345678901", "檆䨿鑫㪺藝ꡖ勇䦛婟"},
		{"123456789012", "雑頏䰂䲝淚哚鹡魺⪟"},
		{"1234567890123", "塃璶繁躸圅㔟䗃肃懟"},
		{"12345678901234", "腺ᕚ崚鏕鏥讥鼌䑺䲿"},
		{"123456789012345", "怪绕滻蕶肣但⠥荖惟"},
		{"1234567890123456", "肳哀旚挶靏鏻㾭䱠慟㪳ꏆ賊兲铧敻塹魀ʟ"},
	},
}

func TestEncryptSegmentVectors(t *testing.T) {
	for encName, vs := range segmentVectors {
		c := zeroCipher(t, ModeStandard, encName, true, "")
		for _, v := range vs {
			got, err := c.encryptSegment(v.in)
			if err != nil || got != v.want {
				t.Errorf("%s 加密 %q = %q, %v；期望 %q", encName, v.in, got, err, v.want)
			}
			back, err := c.decryptSegment(v.want)
			if err != nil || back != v.in {
				t.Errorf("%s 解密 %q = %q, %v", encName, v.want, back, err)
			}
			if encName == "base32" {
				back, err := c.decryptSegment(strings.ToUpper(v.want))
				if err != nil || back != v.in {
					t.Errorf("base32 大写解密 %q = %q, %v", v.want, back, err)
				}
			}
			// 公开 API 的单个文件名
			if v.in != "" {
				got, err := c.EncryptName(v.in)
				if err != nil || got != v.want {
					t.Errorf("EncryptName(%q) = %q, %v", v.in, got, err)
				}
			}
		}
	}
}

func TestDecryptSegmentErrors(t *testing.T) {
	for encName, longName := range map[string]string{
		"base32":    strings.Repeat("a", 3328),
		"base64":    strings.Repeat("a", 2816),
		"base32768": strings.Repeat("怪", 1280),
	} {
		c := zeroCipher(t, ModeStandard, encName, true, "")
		enc := c.enc
		for _, tc := range []struct {
			in   string
			want error
		}{
			{"!", ErrNotEncryptedName},
			{longName, ErrNameTooLong},
			{enc.EncodeToString([]byte("a")), ErrNameNotBlockMultiple},
			{enc.EncodeToString([]byte("123456789abcdef")), ErrNameNotBlockMultiple},
			{enc.EncodeToString([]byte("123456789abcdef0")), ErrNameBadPadding},
		} {
			_, err := c.decryptSegment(tc.in)
			if !errors.Is(err, tc.want) {
				t.Errorf("%s 解密 %.20q 的错误 = %v，期望 %v", encName, tc.in, err, tc.want)
			}
		}
	}
	// 太长的明文名字加密时报错而不是 panic
	c := zeroCipher(t, ModeStandard, "base32", true, "")
	if _, err := c.EncryptName(strings.Repeat("a", 2048)); err == nil {
		t.Error("2048 字节的文件名应该加密失败")
	}
	if _, err := c.EncryptName(strings.Repeat("a", 2047)); err != nil {
		t.Errorf("2047 字节的文件名应该能加密：%v", err)
	}
}

// ---- 路径（rclone TestStandardEncryptFileName* / DecryptFileName* / DirName*） ----

var pathVectors = map[string]struct{ dirEnc, noDirEnc []vec }{
	"base32": {
		[]vec{
			{"1", "p0e52nreeaj0a5ea7s64m4j72s"},
			{"1/12", "p0e52nreeaj0a5ea7s64m4j72s/l42g6771hnv3an9cgc8cr2n1ng"},
			{"1/12/123", "p0e52nreeaj0a5ea7s64m4j72s/l42g6771hnv3an9cgc8cr2n1ng/qgm4avr35m5loi1th53ato71v0"},
			{"1-v2001-02-03-040506-123", "p0e52nreeaj0a5ea7s64m4j72s-v2001-02-03-040506-123"},
			{"1/12-v2001-02-03-040506-123", "p0e52nreeaj0a5ea7s64m4j72s/l42g6771hnv3an9cgc8cr2n1ng-v2001-02-03-040506-123"},
		},
		[]vec{
			{"1", "p0e52nreeaj0a5ea7s64m4j72s"},
			{"1/12", "1/l42g6771hnv3an9cgc8cr2n1ng"},
			{"1/12/123", "1/12/qgm4avr35m5loi1th53ato71v0"},
			{"1-v2001-02-03-040506-123", "p0e52nreeaj0a5ea7s64m4j72s-v2001-02-03-040506-123"},
			{"1/12-v2001-02-03-040506-123", "1/l42g6771hnv3an9cgc8cr2n1ng-v2001-02-03-040506-123"},
		},
	},
	"base64": {
		[]vec{
			{"1", "yBxRX25ypgUVyj8MSxJnFw"},
			{"1/12", "yBxRX25ypgUVyj8MSxJnFw/qQUDHOGN_jVdLIMQzYrhvA"},
			{"1/12/123", "yBxRX25ypgUVyj8MSxJnFw/qQUDHOGN_jVdLIMQzYrhvA/1CxFf2Mti1xIPYlGruDh-A"},
			{"1-v2001-02-03-040506-123", "yBxRX25ypgUVyj8MSxJnFw-v2001-02-03-040506-123"},
			{"1/12-v2001-02-03-040506-123", "yBxRX25ypgUVyj8MSxJnFw/qQUDHOGN_jVdLIMQzYrhvA-v2001-02-03-040506-123"},
		},
		[]vec{
			{"1", "yBxRX25ypgUVyj8MSxJnFw"},
			{"1/12", "1/qQUDHOGN_jVdLIMQzYrhvA"},
			{"1/12/123", "1/12/1CxFf2Mti1xIPYlGruDh-A"},
			{"1-v2001-02-03-040506-123", "yBxRX25ypgUVyj8MSxJnFw-v2001-02-03-040506-123"},
			{"1/12-v2001-02-03-040506-123", "1/qQUDHOGN_jVdLIMQzYrhvA-v2001-02-03-040506-123"},
		},
	},
	"base32768": {
		[]vec{
			{"1", "詮㪗鐮僀伎作㻖㢧⪟"},
			{"1/12", "詮㪗鐮僀伎作㻖㢧⪟/竢朧䉱虃光塬䟛⣡蓟"},
			{"1/12/123", "詮㪗鐮僀伎作㻖㢧⪟/竢朧䉱虃光塬䟛⣡蓟/遶㞟鋅缕袡鲅ⵝ蝁ꌟ"},
			{"1-v2001-02-03-040506-123", "詮㪗鐮僀伎作㻖㢧⪟-v2001-02-03-040506-123"},
			{"1/12-v2001-02-03-040506-123", "詮㪗鐮僀伎作㻖㢧⪟/竢朧䉱虃光塬䟛⣡蓟-v2001-02-03-040506-123"},
		},
		[]vec{
			{"1", "詮㪗鐮僀伎作㻖㢧⪟"},
			{"1/12", "1/竢朧䉱虃光塬䟛⣡蓟"},
			{"1/12/123", "1/12/遶㞟鋅缕袡鲅ⵝ蝁ꌟ"},
			{"1-v2001-02-03-040506-123", "詮㪗鐮僀伎作㻖㢧⪟-v2001-02-03-040506-123"},
			{"1/12-v2001-02-03-040506-123", "1/竢朧䉱虃光塬䟛⣡蓟-v2001-02-03-040506-123"},
		},
	},
}

func TestStandardPathVectors(t *testing.T) {
	for encName, pv := range pathVectors {
		withDir := zeroCipher(t, ModeStandard, encName, true, "")
		noDir := zeroCipher(t, ModeStandard, encName, false, "")
		for _, set := range []struct {
			c  *Cipher
			vs []vec
		}{{withDir, pv.dirEnc}, {noDir, pv.noDirEnc}} {
			for _, v := range set.vs {
				got, err := set.c.EncryptPath(v.in)
				if err != nil || got != v.want {
					t.Errorf("%s dirEnc=%v EncryptPath(%q) = %q, %v；期望 %q", encName, set.c.dirNameEncrypt, v.in, got, err, v.want)
				}
				back, err := set.c.DecryptPath(v.want)
				if err != nil || back != v.in {
					t.Errorf("%s dirEnc=%v DecryptPath(%q) = %q, %v", encName, set.c.dirNameEncrypt, v.want, back, err)
				}
			}
		}
		// 前面多一个字符时报“不是 16 的倍数”（rclone testStandardDecryptFileName）
		for _, v := range pv.dirEnc[:3] {
			_, err := withDir.DecryptPath(withDir.enc.EncodeToString([]byte("1")) + v.want)
			if !errors.Is(err, ErrNameNotBlockMultiple) {
				t.Errorf("%s 解密带多余前缀的 %q 错误 = %v", encName, v.want, err)
			}
		}
		// 目录路径（rclone TestStandardEncryptDirName* / DecryptDirName*）
		for _, v := range pv.dirEnc[:3] {
			got, err := withDir.EncryptDirPath(v.in)
			if err != nil || got != v.want {
				t.Errorf("%s EncryptDirPath(%q) = %q, %v", encName, v.in, got, err)
			}
			back, err := withDir.DecryptDirPath(v.want)
			if err != nil || back != v.in {
				t.Errorf("%s DecryptDirPath(%q) = %q, %v", encName, v.want, back, err)
			}
			_, err = withDir.DecryptDirPath(withDir.enc.EncodeToString([]byte("1")) + v.want)
			if !errors.Is(err, ErrNameNotBlockMultiple) {
				t.Errorf("%s DecryptDirPath 带多余前缀的错误 = %v", encName, err)
			}
			// 不加密目录名时原样
			for _, p := range []string{v.in, v.want} {
				if got, err := noDir.EncryptDirPath(p); err != nil || got != p {
					t.Errorf("不加密目录名时 EncryptDirPath(%q) = %q, %v", p, got, err)
				}
				if got, err := noDir.DecryptDirPath(p); err != nil || got != p {
					t.Errorf("不加密目录名时 DecryptDirPath(%q) = %q, %v", p, got, err)
				}
			}
		}
		// 单段目录名
		got, err := withDir.EncryptDirName("12")
		if err != nil || got != strings.Split(pv.dirEnc[1].want, "/")[1] {
			t.Errorf("%s EncryptDirName(12) = %q, %v", encName, got, err)
		}
	}
}

func TestNonStandardEncryptPath(t *testing.T) {
	check := func(c *Cipher, in, want string) {
		t.Helper()
		if got, err := c.EncryptPath(in); err != nil || got != want {
			t.Errorf("mode=%s EncryptPath(%q) = %q, %v；期望 %q", c.mode, in, got, err, want)
		}
	}
	// off 模式
	check(zeroCipher(t, ModeOff, "", true, ""), "1/12/123", "1/12/123.bin")
	check(zeroCipher(t, ModeOff, "", true, ".jpg"), "1/12/123", "1/12/123.jpg")
	check(zeroCipher(t, ModeOff, "", true, "none"), "1/12/123", "1/12/123")
	// obfuscate 模式
	c := zeroCipher(t, ModeObfuscate, "", true, "")
	check(c, "1/12/123/!hello", "49.6/99.23/150.890/53.!!lipps")
	check(c, "1/12/123/!hello-v2001-02-03-040506-123", "49.6/99.23/150.890/53-v2001-02-03-040506-123.!!lipps")
	check(c, "1/12/123/hello-v2001-02-03-040506-123.txt", "49.6/99.23/150.890/162.uryyB-v2001-02-03-040506-123.GKG")
	check(c, "¡", "161.ä")
	check(c, "Π", "160.ς")
	// obfuscate 模式，不加密目录名
	c = zeroCipher(t, ModeObfuscate, "", false, "")
	check(c, "1/12/123/!hello", "1/12/123/53.!!lipps")
	check(c, "1/12/123/!hello-v2001-02-03-040506-123", "1/12/123/53-v2001-02-03-040506-123.!!lipps")
	check(c, "¡", "161.ä")
	check(c, "Π", "160.ς")
	// rclone TestNonStandardEncryptDirName
	for _, enc := range []string{"base32", "base64", "base32768"} {
		c := zeroCipher(t, ModeStandard, enc, false, "")
		for _, p := range []string{"1/12", "1/12/123"} {
			if got, _ := c.EncryptDirPath(p); got != p {
				t.Errorf("不加密目录名时 EncryptDirPath(%q) = %q", p, got)
			}
		}
		c = zeroCipher(t, ModeOff, enc, true, "")
		if got, _ := c.EncryptDirPath("1/12/123"); got != "1/12/123" {
			t.Errorf("off 模式 EncryptDirPath = %q", got)
		}
	}
}

func TestNonStandardDecryptPath(t *testing.T) {
	for _, enc := range []string{"base32", "base64", "base32768"} {
		for _, tc := range []struct {
			mode    string
			dirEnc  bool
			in      string
			want    string
			wantErr error
			suffix  string
		}{
			{ModeOff, true, "1/12/123.bin", "1/12/123", nil, ""},
			{ModeOff, true, "1/12/123.bix", "", ErrNotEncryptedName, ""},
			{ModeOff, true, ".bin", "", ErrNotEncryptedName, ""},
			{ModeOff, true, "1/12/123-v2001-02-03-040506-123.bin", "1/12/123-v2001-02-03-040506-123", nil, ""},
			{ModeOff, true, "1/12/123-v1970-01-01-010101-123-v2001-02-03-040506-123.bin", "1/12/123-v1970-01-01-010101-123-v2001-02-03-040506-123", nil, ""},
			{ModeOff, true, "1/12/123-v1970-01-01-010101-123-v2001-02-03-040506-123.txt.bin", "1/12/123-v1970-01-01-010101-123-v2001-02-03-040506-123.txt", nil, ""},
			{ModeOff, true, "1/12/123.jpg", "1/12/123", nil, ".jpg"},
			{ModeOff, true, "1/12/123", "1/12/123", nil, "none"},
			{ModeObfuscate, true, "!.hello", "hello", nil, ""},
			{ModeObfuscate, true, "hello", "", ErrNotEncryptedName, ""},
			{ModeObfuscate, true, "161.ä", "¡", nil, ""},
			{ModeObfuscate, true, "160.ς", "Π", nil, ""},
			{ModeObfuscate, false, "1/12/123/53.!!lipps", "1/12/123/!hello", nil, ""},
			{ModeObfuscate, false, "1/12/123/53-v2001-02-03-040506-123.!!lipps", "1/12/123/!hello-v2001-02-03-040506-123", nil, ""},
		} {
			c := zeroCipher(t, tc.mode, enc, tc.dirEnc, tc.suffix)
			got, err := c.DecryptPath(tc.in)
			if got != tc.want || !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Errorf("mode=%s DecryptPath(%q) = %q, %v；期望 %q, %v", tc.mode, tc.in, got, err, tc.want, tc.wantErr)
			}
		}
	}
	// rclone TestNonStandardDecryptDirName：off 模式目录名原样
	c := zeroCipher(t, ModeOff, "", true, "")
	for _, p := range []string{"1/12/123.bin", "1/12/123", ".bin"} {
		if got, err := c.DecryptDirPath(p); err != nil || got != p {
			t.Errorf("off 模式 DecryptDirPath(%q) = %q, %v", p, got, err)
		}
	}
}

// rclone TestEncDecMatches
func TestEncDecMatches(t *testing.T) {
	for _, enc := range []string{"base32", "base64", "base32768"} {
		for _, tc := range []struct{ mode, in string }{
			{ModeStandard, "1/2/3/4"},
			{ModeOff, "1/2/3/4"},
			{ModeObfuscate, "1/2/3/4/!helloΠ"},
			{ModeObfuscate, "Avatar The Last Airbender"},
			{ModeStandard, "中文目录/照片 2024/IMG_0001.JPG"},
			{ModeObfuscate, "中文目录/照片 2024/IMG_0001.JPG"},
		} {
			c := zeroCipher(t, tc.mode, enc, true, "")
			e, err := c.EncryptPath(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			out, err := c.DecryptPath(e)
			if err != nil || out != tc.in {
				t.Errorf("%s/%s 往返 %q → %q → %q, %v", enc, tc.mode, tc.in, e, out, err)
			}
		}
	}
}

// rclone TestVersionedDirName
func TestVersionedDirName(t *testing.T) {
	const dir = "dir-v2001-02-03-040506-123"
	for _, mode := range []string{ModeStandard, ModeObfuscate} {
		c := zeroCipher(t, mode, "base32", true, "")
		encDir, _ := c.EncryptDirPath(dir)
		encFile, _ := c.EncryptPath(dir + "/file.txt")
		if encDir != path.Dir(encFile) {
			t.Errorf("%s：目录加密 %q 和文件父目录 %q 不一致", mode, encDir, path.Dir(encFile))
		}
		if got, err := c.DecryptDirPath(encDir); err != nil || got != dir {
			t.Errorf("%s：目录往返 %q, %v", mode, got, err)
		}
		encFile, _ = c.EncryptPath(dir)
		if encFile == encDir || !strings.Contains(encFile, "-v2001-02-03-040506-123") {
			t.Errorf("%s：文件名应保留明文版本后缀，得到 %q", mode, encFile)
		}
		if got, err := c.DecryptPath(encFile); err != nil || got != dir {
			t.Errorf("%s：文件往返 %q, %v", mode, got, err)
		}
		// 旧式目录名（文件名形式）也能解开
		if got, err := c.DecryptDirPath(encFile); err != nil || got != dir {
			t.Errorf("%s：旧式目录名 %q, %v", mode, got, err)
		}
		if _, err := c.DecryptDirPath("!!!-v2001-02-03-040506-123"); err == nil {
			t.Errorf("%s：两种形式都不对的目录名应该报错", mode)
		}
	}
}

// ---- 大小（rclone TestEncryptedSize / TestDecryptedSize） ----

func TestSizes(t *testing.T) {
	for _, tc := range []struct{ in, want int64 }{
		{0, 32},
		{1, 32 + 16 + 1},
		{65535, 32 + 16 + 65535},
		{65536, 32 + 16 + 65536},
		{65537, 32 + 16 + 65536 + 16 + 1},
		{1 << 20, 32 + 16*(16+65536)},
		{(1 << 20) + 65535, 32 + 16*(16+65536) + 16 + 65535},
		{1 << 30, 32 + 16384*(16+65536)},
		{(1 << 40) + 1, 32 + 16777216*(16+65536) + 16 + 1},
	} {
		if got := EncryptedSize(tc.in); got != tc.want {
			t.Errorf("EncryptedSize(%d) = %d，期望 %d", tc.in, got, tc.want)
		}
		if got, err := DecryptedSize(tc.want); err != nil || got != tc.in {
			t.Errorf("DecryptedSize(%d) = %d, %v", tc.want, got, err)
		}
	}
	for _, tc := range []struct {
		in   int64
		want error
	}{
		{-1, ErrFileTooShort},
		{0, ErrFileTooShort},
		{1, ErrFileTooShort},
		{7, ErrFileTooShort},
		{31, ErrFileTooShort},
		{32 + 1, ErrBadBlockSize},
		{32 + 16, ErrBadBlockSize},
		{32 + 16 + 65536 + 1, ErrBadBlockSize},
		{32 + 16 + 65536 + 16, ErrBadBlockSize},
	} {
		if _, err := DecryptedSize(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("DecryptedSize(%d) 错误 = %v，期望 %v", tc.in, err, tc.want)
		}
	}
	// 边界：恰好一个头加一字节块是最小的非空文件
	if got, err := DecryptedSize(32 + 16 + 1); err != nil || got != 1 {
		t.Errorf("DecryptedSize(49) = %d, %v", got, err)
	}
}

// ---- nonce（rclone TestNonceIncrement / TestNonceAdd，挑了代表性的几条） ----

func TestNonce(t *testing.T) {
	ff := func(n int) nonce {
		var x nonce
		for i := range n {
			x[i] = 0xFF
		}
		return x
	}
	for _, tc := range []struct{ in, out nonce }{
		{nonce{0x00}, nonce{0x01}},
		{nonce{0xFF}, nonce{0x00, 0x01}},
		{nonce{0xFF, 0xFF}, nonce{0x00, 0x00, 0x01}},
		{ff(8), nonce{0, 0, 0, 0, 0, 0, 0, 0, 0x01}},
		{ff(23), nonce{23: 0x01}},
		{ff(24), nonce{}},
	} {
		x := tc.in
		x.increment()
		if x != tc.out {
			t.Errorf("increment(%x) = %x，期望 %x", tc.in, x, tc.out)
		}
	}
	for _, tc := range []struct {
		add     uint64
		in, out nonce
	}{
		{0x01, nonce{0x00}, nonce{0x01}},
		{0xFF, nonce{0xFF}, nonce{0xFE, 0x01}},
		{0xFFFF, nonce{0xFF, 0xFF}, nonce{0xFE, 0xFF, 0x01}},
		{0xFFFFFFFF, nonce{0xFF, 0xFF, 0xFF, 0xFF}, nonce{0xFE, 0xFF, 0xFF, 0xFF, 0x01}},
		{0xFFFFFFFFFFFFFFFF, ff(8), nonce{0xFE, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x01}},
		{0xFFFFFFFFFFFFFFFF, ff(9), nonce{0xFE, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x00, 0x01}},
		{0xFFFFFFFFFFFFFFFF, ff(16), nonce{0xFE, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0, 0, 0, 0, 0, 0x01}},
		{0xFFFFFFFFFFFFFFFF, ff(24), nonce{0xFE, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}},
	} {
		x := tc.in
		x.add(tc.add)
		if x != tc.out {
			t.Errorf("add(%x, %#x) = %x，期望 %x", tc.in, tc.add, x, tc.out)
		}
	}
}

// ---- 内容（rclone TestEncryptData 的 file0 / file1 / file16） ----

var (
	file0 = []byte{
		0x52, 0x43, 0x4c, 0x4f, 0x4e, 0x45, 0x00, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18,
	}
	file1 = []byte{
		0x52, 0x43, 0x4c, 0x4f, 0x4e, 0x45, 0x00, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18,
		0x09, 0x5b, 0x44, 0x6c, 0xd6, 0x23, 0x7b, 0xbc, 0xb0, 0x8d, 0x09, 0xfb, 0x52, 0x4c, 0xe5, 0x65,
		0xAA,
	}
	file16 = []byte{
		0x52, 0x43, 0x4c, 0x4f, 0x4e, 0x45, 0x00, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18,
		0xb9, 0xc4, 0x55, 0x2a, 0x27, 0x10, 0x06, 0x29, 0x18, 0x96, 0x0a, 0x3e, 0x60, 0x8c, 0x29, 0xb9,
		0xaa, 0x8a, 0x5e, 0x1e, 0x16, 0x5b, 0x6d, 0x07, 0x5d, 0xe4, 0xe9, 0xbb, 0x36, 0x7f, 0xd6, 0xd4,
	}
	// rclone 测试里随机源依次给出 1, 2, …, 24 作为文件头 nonce
	nonce1to24 = nonce{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24}
)

// memOpen 模拟从内存里按范围读取密文，并记录每次调用。
type memOpen struct {
	data  []byte
	calls [][2]int64
}

func (m *memOpen) open(_ context.Context, off, length int64) (io.ReadCloser, error) {
	m.calls = append(m.calls, [2]int64{off, length})
	end := int64(len(m.data))
	if length >= 0 {
		end = min(off+length, end)
	}
	return io.NopCloser(bytes.NewReader(m.data[off:end])), nil
}

func readRange(t *testing.T, c *Cipher, data []byte, off, length int64) ([]byte, error) {
	t.Helper()
	m := &memOpen{data: data}
	rc, err := c.DecryptRange(context.Background(), m.open, int64(len(data)), off, length)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func TestEncryptDataVectors(t *testing.T) {
	c := zeroCipher(t, ModeStandard, "", true, "")
	for _, tc := range []struct{ in, want []byte }{
		{[]byte{}, file0},
		{[]byte{1}, file1},
		{[]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, file16},
	} {
		r, err := c.newEncryptReader(bytes.NewReader(tc.in), nonce1to24)
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(out, tc.want) {
			t.Errorf("加密 %x = %x, %v；期望 %x", tc.in, out, err, tc.want)
		}
		back, err := readRange(t, c, tc.want, 0, -1)
		if err != nil || !bytes.Equal(back, tc.in) {
			t.Errorf("解密 rclone 向量 = %x, %v；期望 %x", back, err, tc.in)
		}
	}
}

// pseudoRandom 生成确定的测试数据。
func pseudoRandom(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func encryptAll(t *testing.T, c *Cipher, plain []byte) []byte {
	t.Helper()
	r, err := c.NewEncryptReader(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(out)) != EncryptedSize(int64(len(plain))) {
		t.Fatalf("密文长度 %d，EncryptedSize 给出 %d", len(out), EncryptedSize(int64(len(plain))))
	}
	return out
}

func TestRoundTrip(t *testing.T) {
	c, err := New(Options{Password: "correct horse", Salt: "battery staple"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, n := range []int{0, 1, 15, 16, 17, 65535, 65536, 65537, 2*65536 - 1, 2 * 65536, 3*65536 + 12345} {
		plain := pseudoRandom(n, uint64(n))
		enc := encryptAll(t, c, plain)
		got, err := readRange(t, c, enc, 0, -1)
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%d 字节往返失败：%v", n, err)
		}
	}
	// 每次加密的 nonce 随机，同样的明文密文不同
	a, b := encryptAll(t, c, []byte("hello")), encryptAll(t, c, []byte("hello"))
	if bytes.Equal(a, b) {
		t.Error("两次加密结果相同，nonce 没有随机")
	}
}

// 小缓冲逐字节读，以及 nonce 逐块递增（rclone testEncryptDecrypt）
func TestEncryptNonceProgress(t *testing.T) {
	c := zeroCipher(t, ModeStandard, "", true, "")
	plain := pseudoRandom(3*65536+7, 1)
	r, _ := c.newEncryptReader(bytes.NewReader(plain), nonce{})
	var out bytes.Buffer
	buf := make([]byte, 7)
	if _, err := io.CopyBuffer(&out, struct{ io.Reader }{r}, buf); err != nil {
		t.Fatal(err)
	}
	if r.nonce != (nonce{4}) {
		t.Errorf("4 块之后 nonce = %x，期望 04", r.nonce)
	}
	got, err := readRange(t, c, out.Bytes(), 0, -1)
	if err != nil || !bytes.Equal(got, plain) {
		t.Errorf("往返失败：%v", err)
	}
}

func TestDecryptRange(t *testing.T) {
	c := zeroCipher(t, ModeStandard, "", true, "")
	const size = 4*65536 + 1000 // 5 块，末块 1000 字节
	plain := pseudoRandom(size, 42)
	enc := encryptAll(t, c, plain)

	offsets := []int64{0, 1, 65535, 65536, 65537, 131071, 131072, 131073, 4 * 65536, size - 1, size}
	lengths := []int64{-1, 0, 1, 2, 100, 65535, 65536, 65537, 131072, 1 << 30}
	for _, off := range offsets {
		for _, length := range lengths {
			got, err := readRange(t, c, enc, off, length)
			if err != nil {
				t.Errorf("off=%d length=%d：%v", off, length, err)
				continue
			}
			end := int64(size)
			if length >= 0 {
				end = min(off+length, size)
			}
			if !bytes.Equal(got, plain[off:end]) {
				t.Errorf("off=%d length=%d：内容不对（得到 %d 字节，期望 %d）", off, length, len(got), end-off)
			}
		}
	}

	// 超出范围
	if _, err := readRange(t, c, enc, size+1, 1); !errors.Is(err, ErrBadRange) {
		t.Errorf("越界读取错误 = %v", err)
	}
	if _, err := readRange(t, c, enc, -1, 1); !errors.Is(err, ErrBadRange) {
		t.Errorf("负起点错误 = %v", err)
	}
}

// 读的密文范围按块对齐（期望值来自 rclone TestNewDecrypterSeekLimit 的 open 回调检查）。
// rclone 先读文件头再读块；这里第一块就是 0 号块时把文件头和块合成一次读取。
func TestDecryptRangeOpenCalls(t *testing.T) {
	c := zeroCipher(t, ModeStandard, "", true, "")
	plain := pseudoRandom(10*65536, 7)
	enc := encryptAll(t, c, plain)
	const hdr, bs, bds = int64(FileHeaderSize), int64(blockSize), int64(BlockDataSize)
	for _, tc := range []struct{ off, length, wantOff, wantLen int64 }{
		{0, 1, hdr, bs},
		{1, 1, hdr, bs},
		{bds - 1, 1, hdr, bs},
		{bds, 1, hdr + bs, bs},
		{bds + 1, 1, hdr + bs, bs},
		{0, 100, hdr, bs},
		{1, 100, hdr, bs},
		{bds - 1, 100, hdr, 2 * bs},
		{bds, 100, hdr + bs, bs},
		{bds + 1, 100, hdr + bs, bs},
		{0, bds - 1, hdr, bs},
		{1, bds - 1, hdr, bs},
		{bds - 1, bds - 1, hdr, 2 * bs},
		{bds, bds - 1, hdr + bs, bs},
		{bds + 1, bds - 1, hdr + bs, bs},
		{0, bds, hdr, bs},
		{1, bds, hdr, 2 * bs},
		{bds - 1, bds, hdr, 2 * bs},
		{bds, bds, hdr + bs, bs},
		{bds + 1, bds, hdr + bs, 2 * bs},
		{0, bds + 1, hdr, 2 * bs},
		{1, bds + 1, hdr, 2 * bs},
		{bds - 1, bds + 1, hdr, 2 * bs},
		{bds, bds + 1, hdr + bs, 2 * bs},
		{bds + 1, bds + 1, hdr + bs, 2 * bs},
	} {
		m := &memOpen{data: enc}
		rc, err := c.DecryptRange(context.Background(), m.open, int64(len(enc)), tc.off, tc.length)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || !bytes.Equal(got, plain[tc.off:tc.off+tc.length]) {
			t.Errorf("off=%d length=%d 内容不对：%v", tc.off, tc.length, err)
		}
		var want [][2]int64
		if tc.wantOff == hdr {
			want = [][2]int64{{0, hdr + tc.wantLen}}
		} else {
			want = [][2]int64{{0, hdr}, {tc.wantOff, tc.wantLen}}
		}
		if fmt.Sprint(m.calls) != fmt.Sprint(want) {
			t.Errorf("off=%d length=%d 读取范围 %v，期望 %v", tc.off, tc.length, m.calls, want)
		}
	}
}

func TestTamperDetection(t *testing.T) {
	c := zeroCipher(t, ModeStandard, "", true, "")
	plain := pseudoRandom(3*65536, 9)
	enc := encryptAll(t, c, plain)

	// 篡改第 1 块
	bad := bytes.Clone(enc)
	bad[FileHeaderSize+blockSize+100] ^= 1
	if _, err := readRange(t, c, bad, 0, -1); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("篡改后整读错误 = %v，期望认证失败", err)
	}
	if _, err := readRange(t, c, bad, 65536+5, 10); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("篡改后读第 1 块错误 = %v", err)
	}
	// 只读第 0 块和第 2 块不受影响：只解需要的块
	if got, err := readRange(t, c, bad, 10, 100); err != nil || !bytes.Equal(got, plain[10:110]) {
		t.Errorf("读未篡改的第 0 块失败：%v", err)
	}
	if got, err := readRange(t, c, bad, 2*65536, 100); err != nil || !bytes.Equal(got, plain[2*65536:2*65536+100]) {
		t.Errorf("读未篡改的第 2 块失败：%v", err)
	}

	// 篡改文件头 nonce：所有块都认证失败
	bad = bytes.Clone(enc)
	bad[FileHeaderSize-1] ^= 1
	if _, err := readRange(t, c, bad, 0, 1); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("篡改 nonce 错误 = %v", err)
	}

	// 交换两块：块 nonce 绑定位置，认证失败
	bad = bytes.Clone(enc)
	b0 := bytes.Clone(bad[FileHeaderSize : FileHeaderSize+blockSize])
	copy(bad[FileHeaderSize:], bad[FileHeaderSize+blockSize:FileHeaderSize+2*blockSize])
	copy(bad[FileHeaderSize+blockSize:], b0)
	if _, err := readRange(t, c, bad, 0, 1); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("交换块后错误 = %v", err)
	}

	// 文件头标识不对（rclone TestNewDecrypter 的 bad magic）
	for i := range fileMagicSize {
		bad = bytes.Clone(file0)
		bad[i] ^= 1
		if _, err := readRange(t, c, bad, 0, -1); !errors.Is(err, ErrBadMagic) {
			t.Errorf("改第 %d 字节标识后错误 = %v", i, err)
		}
	}
	// 读第 1 块时也先校验文件头
	bad = bytes.Clone(enc)
	bad[0] = 'X'
	if _, err := readRange(t, c, bad, 65536, 10); !errors.Is(err, ErrBadMagic) {
		t.Errorf("跳块读取时文件头错误 = %v", err)
	}

	// 太短 / 末块不完整
	for i := range len(file0) {
		if _, err := readRange(t, c, file0[:i], 0, -1); !errors.Is(err, ErrFileTooShort) {
			t.Errorf("%d 字节的文件错误 = %v", i, err)
		}
	}
	if _, err := readRange(t, c, enc[:FileHeaderSize+10], 0, -1); !errors.Is(err, ErrBadBlockSize) {
		t.Errorf("末块不完整错误 = %v", err)
	}

	// 底层返回的数据比声明的少：报截断
	m := &memOpen{data: enc[:len(enc)-100]}
	rc, err := c.DecryptRange(context.Background(), m.open, int64(len(enc)), 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(rc); !errors.Is(err, ErrTruncated) {
		t.Errorf("截断错误 = %v", err)
	}

	// 密码不对
	other, err := New(Options{Password: "wrong"})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := readRange(t, other, enc, 0, 1); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("错误密码的错误 = %v", err)
	}
}

func TestOptionsAndClose(t *testing.T) {
	for _, opts := range []Options{
		{Password: ""},
		{Password: "x", FilenameMode: "rot13"},
		{Password: "x", Encoding: "base16"},
		{Password: "x", FilenameMode: ModeOff, Suffix: "bin"},
	} {
		if _, err := New(opts); err == nil {
			t.Errorf("%+v 应该报错", opts)
		}
	}
	c, err := New(Options{Password: "x", FilenameMode: "STANDARD", Encoding: "Base64"})
	if err != nil {
		t.Fatal(err)
	}
	if c.FilenameMode() != ModeStandard {
		t.Errorf("FilenameMode = %q", c.FilenameMode())
	}
	enc := encryptAll(t, c, pseudoRandom(70000, 3))
	m := &memOpen{data: enc}
	rc, err := c.DecryptRange(context.Background(), m.open, int64(len(enc)), 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	r, _ := c.NewEncryptReader(bytes.NewReader([]byte("abc")))

	c.Close()
	c.Close() // 可以重复调用
	if _, err := c.EncryptName("a"); !errors.Is(err, ErrClosed) {
		t.Errorf("关闭后 EncryptName 错误 = %v", err)
	}
	if _, err := c.DecryptPath("a"); !errors.Is(err, ErrClosed) {
		t.Errorf("关闭后 DecryptPath 错误 = %v", err)
	}
	if _, err := c.NewEncryptReader(bytes.NewReader(nil)); !errors.Is(err, ErrClosed) {
		t.Errorf("关闭后 NewEncryptReader 错误 = %v", err)
	}
	// 进行中的读取：读完当前块后下一块失败
	if _, err := io.ReadAll(rc); !errors.Is(err, ErrClosed) {
		t.Errorf("关闭后继续解密的错误 = %v", err)
	}
	if _, err := io.ReadAll(r); !errors.Is(err, ErrClosed) {
		t.Errorf("关闭后继续加密的错误 = %v", err)
	}
}

// 上下文取消后不再解密后面的块
func TestDecryptRangeContext(t *testing.T) {
	c := zeroCipher(t, ModeStandard, "", true, "")
	enc := encryptAll(t, c, pseudoRandom(3*65536, 5))
	ctx, cancel := context.WithCancel(context.Background())
	m := &memOpen{data: enc}
	rc, err := c.DecryptRange(ctx, m.open, int64(len(enc)), 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := io.ReadFull(rc, make([]byte, 65536)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(rc); !errors.Is(err, context.Canceled) {
		t.Errorf("取消后错误 = %v", err)
	}
}
