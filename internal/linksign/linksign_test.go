package linksign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"testing"
	"time"
)

type mem map[string][]byte

func (m mem) Put(n string, v []byte) error { m[n] = v; return nil }
func (m mem) Get(n string) ([]byte, error) {
	if v, ok := m[n]; ok {
		return v, nil
	}
	return nil, errors.New("没有")
}
func (m mem) Has(n string) bool     { _, ok := m[n]; return ok }
func (m mem) Delete(n string) error { delete(m, n); return nil }

func TestSignVerifyRotate(t *testing.T) {
	sec := mem{}
	s, err := New(sec)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.ParseQuery(s.Query("/a/b.txt", "u:1", "", time.Hour))
	if sub, scope, err := s.Verify("/a/b.txt", q); err != nil || sub != "u:1" || scope != "" {
		t.Fatalf("签名校验失败：%v", err)
	}
	if _, _, err := s.Verify("/a/c.txt", q); err == nil {
		t.Fatal("换了路径应该失效")
	}
	q2, _ := url.ParseQuery(q.Encode())
	q2.Set("u", "u:2")
	if _, _, err := s.Verify("/a/b.txt", q2); err == nil {
		t.Fatal("换了主体应该失效")
	}
	expired, _ := url.ParseQuery(s.Query("/x", "u:1", "", -time.Second))
	if _, _, err := s.Verify("/x", expired); err == nil {
		t.Fatal("过期的签名应该失效")
	}
	// 轮换后旧签名仍然有效（保留旧密钥）；重新加载也一样。
	s.Rotate()
	if _, _, err := s.Verify("/a/b.txt", q); err != nil {
		t.Fatal("轮换后旧签名应该仍然有效")
	}
	s2, _ := New(sec)
	if _, _, err := s2.Verify("/a/b.txt", q); err != nil {
		t.Fatal("重新加载后旧签名应该仍然有效")
	}
	// 作废全部后旧签名失效。
	s.RevokeAll()
	if _, _, err := s.Verify("/a/b.txt", q); err == nil {
		t.Fatal("作废全部后旧签名应该失效")
	}
	mac := s.MAC("unlock", "/a", "h", "1")
	if !s.CheckMAC(mac, "unlock", "/a", "h", "1") || s.CheckMAC(mac, "unlock", "/a", "h2", "1") {
		t.Fatal("MAC 校验不对")
	}
}

// 带范围的签名改不了、也去不掉范围；不带范围的写法不变，以前发出去的链接接着能用。
func TestScope(t *testing.T) {
	s, err := New(mem{})
	if err != nil {
		t.Fatal(err)
	}
	const scope = `["/a"]`
	q, _ := url.ParseQuery(s.Query("/a/b.txt", "u:1", scope, time.Hour))
	if sub, got, err := s.Verify("/a/b.txt", q); err != nil || sub != "u:1" || got != scope {
		t.Fatalf("带范围的签名校验失败：%q %q %v", sub, got, err)
	}
	for _, v := range []string{"", `["/"]`, scope + "\n"} {
		q2, _ := url.ParseQuery(q.Encode())
		if q2.Set("l", v); v == "" {
			q2.Del("l")
		}
		if _, _, err := s.Verify("/a/b.txt", q2); err == nil {
			t.Errorf("范围改成 %q 应该失效", v)
		}
	}
	// 把范围挪进主体里也不行：两种写法开头不同，拼不出一样的内容。
	q2, _ := url.ParseQuery(q.Encode())
	q2.Del("l")
	q2.Set("u", "u:1\n"+scope)
	if _, _, err := s.Verify("/a/b.txt", q2); err == nil {
		t.Error("范围挪进主体里应该失效")
	}

	old := url.Values{"e": {"4102444800"}, "k": {"1"}, "u": {"u:1"}}
	h := hmac.New(sha256.New, s.keys[1])
	h.Write([]byte("v1\n/a/b.txt\nu:1\n4102444800"))
	old.Set("s", base64.RawURLEncoding.EncodeToString(h.Sum(nil)))
	if _, scope, err := s.Verify("/a/b.txt", old); err != nil || scope != "" {
		t.Errorf("以前发出去的链接应该接着能用：%v", err)
	}
	old.Set("l", `["/"]`)
	if _, _, err := s.Verify("/a/b.txt", old); err == nil {
		t.Error("给以前的链接加上范围应该失效")
	}
}
