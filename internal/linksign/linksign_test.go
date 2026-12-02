package linksign

import (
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
	q, _ := url.ParseQuery(s.Query("/a/b.txt", "u:1", time.Hour))
	if sub, err := s.Verify("/a/b.txt", q); err != nil || sub != "u:1" {
		t.Fatalf("签名校验失败：%v", err)
	}
	if _, err := s.Verify("/a/c.txt", q); err == nil {
		t.Fatal("换了路径应该失效")
	}
	q2, _ := url.ParseQuery(q.Encode())
	q2.Set("u", "u:2")
	if _, err := s.Verify("/a/b.txt", q2); err == nil {
		t.Fatal("换了主体应该失效")
	}
	expired, _ := url.ParseQuery(s.Query("/x", "u:1", -time.Second))
	if _, err := s.Verify("/x", expired); err == nil {
		t.Fatal("过期的签名应该失效")
	}
	// 轮换后旧签名仍然有效（保留旧密钥）；重新加载也一样。
	s.Rotate()
	if _, err := s.Verify("/a/b.txt", q); err != nil {
		t.Fatal("轮换后旧签名应该仍然有效")
	}
	s2, _ := New(sec)
	if _, err := s2.Verify("/a/b.txt", q); err != nil {
		t.Fatal("重新加载后旧签名应该仍然有效")
	}
	// 作废全部后旧签名失效。
	s.RevokeAll()
	if _, err := s.Verify("/a/b.txt", q); err == nil {
		t.Fatal("作废全部后旧签名应该失效")
	}
	mac := s.MAC("unlock", "/a", "h", "1")
	if !s.CheckMAC(mac, "unlock", "/a", "h", "1") || s.CheckMAC(mac, "unlock", "/a", "h2", "1") {
		t.Fatal("MAC 校验不对")
	}
}
