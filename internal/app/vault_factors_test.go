package app

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// 解锁加密库也可以用动态码，绑定了动态码就不再接受登录密码；没有 Passkey 时开始 Passkey 解锁会直接说明原因。
func TestVaultUnlockFactors(t *testing.T) {
	g := newGW(t)
	g.storage("/保险箱", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery",
		"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "lock_minutes": 5.0})
	admin := g.login("admin")
	list := func() int {
		n, _ := admin.do("GET", "/api/v1/fs/list?path="+url.QueryEscape("/保险箱"), nil)
		return n
	}
	if n, _ := admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "code": "123456"}); n != 403 {
		t.Fatalf("没绑定动态码时动态码不能解锁：%d", n)
	}
	if n, _ := admin.do("POST", "/api/v1/fs/vault/passkey", nil); n != 400 {
		t.Fatalf("没有 Passkey 时应该直接说明：%d", n)
	}
	// 绑定动态码，然后用它解锁。
	n, out := admin.do("POST", "/api/v1/me/totp/begin", nil)
	if n != 200 {
		t.Fatalf("开始绑定动态码失败：%d %v", n, out)
	}
	secret, _ := out["secret"].(string)
	code := totpNow(t, secret, 0)
	if n, out := admin.do("POST", "/api/v1/me/totp/finish", map[string]string{"code": code}); n != 200 {
		t.Fatalf("绑定动态码失败：%d %v", n, out)
	}
	if list() != 403 {
		t.Fatal("应该还锁着")
	}
	// 绑定了动态码之后，登录密码不能再用来解锁。
	if n, _ := admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "password1"}); n != 403 || list() != 403 {
		t.Fatalf("绑定动态码后登录密码不应该能解锁：%d", n)
	}
	next := totpNow(t, secret, 30)
	if n, out := admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "code": next}); n != 200 {
		t.Fatalf("动态码解锁失败：%d %v", n, out)
	}
	if list() != 200 {
		t.Fatal("动态码解锁后应该能看")
	}
	// 同一个动态码不能再用一次。
	admin.do("POST", "/api/v1/fs/vault/lock", map[string]string{"path": "/保险箱"})
	if n, _ := admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "code": next}); n != 403 {
		t.Fatalf("用过的动态码不能再解锁：%d", n)
	}
}

// totpNow 按 RFC 6238（SHA-1、30 秒、6 位）算出现在往后 offset 秒的动态码。
func totpNow(t *testing.T, secret string, offset int64) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		t.Fatalf("动态码密钥格式不对：%v", err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64((time.Now().Unix()+offset)/30))
	h := hmac.New(sha1.New, key)
	h.Write(msg[:])
	sum := h.Sum(nil)
	o := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[o:o+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000)
}
