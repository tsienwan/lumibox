// Package linksign 生成和校验签名链接。
//
//	sig = base64url( HMAC-SHA256( key[kid], "v1\n" + 路径 + "\n" + 主体 + "\n" + 过期时间 ) )
//
// 签发的人这次只能访问一部分目录时（API 令牌限定了目录），链接里另外带上这个范围，算进签名，开头换成 v2：
//
//	sig = base64url( HMAC-SHA256( key[kid], "v2\n" + 路径 + "\n" + 主体 + "\n" + 范围 + "\n" + 过期时间 ) )
//
// 签名密钥独立存在凭据库里（system/sign/<kid>），不是任何人的登录令牌；可以轮换：新签名用最新的密钥，
// 旧密钥保留到它签过的链接全部过期。主体是 "u:<用户编号>" 或 "s:<分享编号>"，删除用户或关闭分享后链接立刻失效。
package linksign

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Secrets 是签名器需要的凭据库。
type Secrets interface {
	Put(name string, value []byte) error
	Get(name string) ([]byte, error)
	Has(name string) bool
	Delete(name string) error
}

// DefaultTTL 是列表里签名链接的默认有效期。
const DefaultTTL = 4 * time.Hour

// 最多保留的旧密钥个数。
const keepKeys = 3

// Signer 签名器。
type Signer struct {
	sec  Secrets
	mu   sync.RWMutex
	keys map[int][]byte
	cur  int
}

func keyName(kid int) string { return fmt.Sprintf("system/sign/%d", kid) }

// New 加载签名密钥；一个都没有时生成第一个。
func New(sec Secrets) (*Signer, error) {
	s := &Signer{sec: sec, keys: map[int][]byte{}}
	for kid := 1; kid < 10000; kid++ {
		if !sec.Has(keyName(kid)) {
			if kid > s.cur+keepKeys+1 && s.cur > 0 {
				break
			}
			continue
		}
		k, err := sec.Get(keyName(kid))
		if err != nil {
			return nil, err
		}
		s.keys[kid], s.cur = k, kid
	}
	if s.cur == 0 {
		if _, err := s.Rotate(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Rotate 生成新密钥并用于之后的签名，返回新的密钥编号。超过保留个数的旧密钥会被删除，它们签过的链接随之失效。
func (s *Signer) Rotate() (int, error) {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kid := s.cur + 1
	if err := s.sec.Put(keyName(kid), k); err != nil {
		return 0, err
	}
	s.keys[kid], s.cur = k, kid
	for old := range s.keys {
		if old <= kid-keepKeys {
			delete(s.keys, old)
			s.sec.Delete(keyName(old))
		}
	}
	return kid, nil
}

// RevokeAll 一次作废所有已签发的链接（删除旧密钥，只留一把新的）。
func (s *Signer) RevokeAll() error {
	kid, err := s.Rotate()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for old := range s.keys {
		if old != kid {
			delete(s.keys, old)
			s.sec.Delete(keyName(old))
		}
	}
	return nil
}

func mac(key []byte, path, subject, scope string, exp int64) string {
	h := hmac.New(sha256.New, key)
	if scope == "" {
		fmt.Fprintf(h, "v1\n%s\n%s\n%d", path, subject, exp)
	} else {
		fmt.Fprintf(h, "v2\n%s\n%s\n%s\n%d", path, subject, scope, exp)
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Query 返回签名用的查询参数（不带开头的 ?）。path 是全局路径。scope 是签发的人这次的范围，怎么写由调用方定，不能有换行；
// 没有限定时留空。
func (s *Signer) Query(path, subject, scope string, ttl time.Duration) string {
	exp := time.Now().Add(ttl).Unix()
	s.mu.RLock()
	kid, key := s.cur, s.keys[s.cur]
	s.mu.RUnlock()
	v := url.Values{}
	v.Set("e", strconv.FormatInt(exp, 10))
	v.Set("k", strconv.Itoa(kid))
	v.Set("u", subject)
	if scope != "" {
		v.Set("l", scope)
	}
	v.Set("s", mac(key, path, subject, scope, exp))
	return v.Encode()
}

// ErrBadSignature 表示签名无效或已过期。
var ErrBadSignature = errors.New("链接无效或已过期")

// Verify 校验签名，返回主体和范围。范围不为空时，调用方要把它还原成同样的限制。
func (s *Signer) Verify(path string, q url.Values) (subject, scope string, err error) {
	exp, err := strconv.ParseInt(q.Get("e"), 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return "", "", ErrBadSignature
	}
	kid, err := strconv.Atoi(q.Get("k"))
	if err != nil {
		return "", "", ErrBadSignature
	}
	s.mu.RLock()
	key := s.keys[kid]
	s.mu.RUnlock()
	subject, scope = q.Get("u"), q.Get("l")
	if key == nil || subject == "" || strings.Contains(subject, "\n") || strings.Contains(scope, "\n") {
		return "", "", ErrBadSignature
	}
	want := mac(key, path, subject, scope, exp)
	if !hmac.Equal([]byte(want), []byte(q.Get("s"))) {
		return "", "", ErrBadSignature
	}
	return subject, scope, nil
}

// MAC 给其他需要短期签名的场景（例如目录密码解锁 cookie）用当前密钥算一个签名。
func (s *Signer) MAC(parts ...string) string {
	s.mu.RLock()
	key := s.keys[s.cur]
	s.mu.RUnlock()
	h := hmac.New(sha256.New, key)
	h.Write([]byte("v1-mac\n" + strings.Join(parts, "\n")))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// CheckMAC 用任一有效密钥校验 MAC。
func (s *Signer) CheckMAC(sig string, parts ...string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range s.keys {
		h := hmac.New(sha256.New, key)
		h.Write([]byte("v1-mac\n" + strings.Join(parts, "\n")))
		if hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(h.Sum(nil))), []byte(sig)) {
			return true
		}
	}
	return false
}
