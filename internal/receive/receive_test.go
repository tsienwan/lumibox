package receive

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/store"
)

func TestLimits(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO users(id, name, pwd_hash, role, created_at, updated_at) VALUES (1, 'a', '', 'admin', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	hash := func(p string) (string, error) { return "h:" + p, nil }
	pw := "abc"
	l, err := s.Create(1, Input{Path: "a/b/", Title: " 照片 ", Password: &pw, MaxFiles: 3, MaxTotal: 100, Exts: []string{".JPG", "*.tar.gz", "jpg", ""}}, hash)
	if err != nil {
		t.Fatal(err)
	}
	if l.Path != "/a/b" || l.Title != "照片" || l.Creator != "a" || !l.HasPassword || strings.Join(l.Exts, ",") != "jpg,tar.gz" || len(l.ID) != 12 {
		t.Fatalf("%+v", l)
	}
	for name, want := range map[string]bool{"x.jpg": true, "x.JPG": true, "x.jpg.exe": false, ".jpg": false, "jpg": false, "x.tar.gz": true, "x.gz": false, "xjpg": false} {
		if l.Accepts(name) != want {
			t.Errorf("%s 应该是 %v", name, want)
		}
	}
	for name, want := range map[string]bool{"照片 (1).jpg": true, "a\nb": false, "a\u202egpj.exe": false, "a\x7f": false} {
		if PlainName(name) != want {
			t.Errorf("%q 应该是 %v", name, want)
		}
	}
	if !l.Fits(100, 0, 0) || l.Fits(101, 0, 0) || l.Fits(50, 1, 60) || l.Fits(1, 3, 0) {
		t.Error("没传完的也要占名额")
	}

	// 同时占名额，不能超过上限。
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 10 {
		wg.Go(func() {
			if s.Add(l.ID, 10) == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if l, _ = s.Get(l.ID); ok != 3 || l.Files != 3 || l.Bytes != 30 || !l.Full() {
		t.Fatalf("%d %+v", ok, l)
	}
	s.Undo(l.ID, 10)
	if err := s.Add(l.ID, 81); err != ErrFull {
		t.Error("总量超过上限应该拒绝", err)
	}
	if err := s.Add(l.ID, 80); err != nil {
		t.Error(err)
	}

	// 修改时密码不传就不变，传空就去掉；收了多少不清零。
	in := Input{Path: "/c", MaxFiles: 9}
	if l, _ = s.Update(l.ID, in, hash); l.PasswordHash() != "h:abc" || l.Files != 3 || l.Path != "/c" || len(l.Exts) != 0 {
		t.Errorf("%+v", l)
	}
	none := ""
	in.Password, in.ExpiresAt = &none, time.Now().Unix()-1
	if l, _ = s.Update(l.ID, in, hash); l.HasPassword || l.Open() {
		t.Errorf("%+v", l)
	}
	if s.Add(l.ID, 1) == nil {
		t.Error("过期了还能收")
	}
	for _, bad := range []Input{{MaxSize: -1}, {Exts: []string{"a b"}}, {Exts: []string{"../x"}}, {Title: strings.Repeat("长", 101)}} {
		if _, err := s.Create(1, bad, hash); err == nil {
			t.Errorf("%+v 应该拒绝", bad)
		}
	}
	db.Exec(`DELETE FROM users`)
	if list, _ := s.List(0); len(list) != 0 {
		t.Error("用户删了，链接也该没了")
	}
}
