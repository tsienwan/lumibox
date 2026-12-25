package app

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
)

func sums(s string) string {
	a, b := sha256.Sum256([]byte(s)), md5.Sum([]byte(s))
	return hex.EncodeToString(a[:]) + " " + hex.EncodeToString(b[:])
}

// hashesOf 发一次请求，返回 SHA-256、MD5 和正在算的任务。
func hashesOf(c *client, method, p string) (string, int64, int) {
	var code int
	var out map[string]any
	if method == "GET" {
		code, out = c.do("GET", "/api/v1/fs/hash?path="+p, nil)
	} else {
		code, out = c.do("POST", "/api/v1/fs/hash", map[string]string{"path": p})
	}
	if code != 200 {
		return "", 0, code
	}
	hs := out["hashes"].(map[string]any)
	str := func(k string) string { v, _ := hs[k].(string); return v }
	return strings.TrimSpace(str("sha256") + " " + str("md5")), int64(out["task"].(float64)), code
}

func TestHashSmallAndLarge(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.put("/甲", "a.txt", "hello")
	if hs, _, _ := hashesOf(c, "GET", "/甲/a.txt"); hs != "" {
		t.Fatalf("没算之前不该有：%s", hs)
	}
	if hs, id, _ := hashesOf(c, "POST", "/甲/a.txt"); hs != sums("hello") || id != 0 {
		t.Fatalf("小文件应当当场算好：%s %d", hs, id)
	}
	if hs, _, _ := hashesOf(c, "GET", "/甲/a.txt"); hs != sums("hello") {
		t.Fatalf("算过的应当记着：%s", hs)
	}
	os.WriteFile(filepath.Join(g.dir, "a", "a.txt"), []byte("changed!"), 0o644)
	if hs, _, _ := hashesOf(c, "GET", "/甲/a.txt"); hs != "" {
		t.Fatalf("文件变了还在用旧的：%s", hs)
	}
	g.put("/甲", "空.txt", "")
	if hs, _, _ := hashesOf(c, "POST", "/甲/空.txt"); hs != sums("") {
		t.Fatalf("空文件：%s", hs)
	}
	if _, _, code := hashesOf(c, "POST", "/甲"); code != 400 {
		t.Fatalf("目录没有校验值：%d", code)
	}
	if _, _, code := hashesOf(c, "POST", "/甲/没有"); code != 404 {
		t.Fatalf("没有这个文件：%d", code)
	}

	// 网盘上的大文件走任务，能取消；网盘给了的直接显示。
	big := strings.Repeat("0123456789abcdef", 9<<16)
	g.storage("/盘", "test-hash", map[string]any{"algo": "md5", "files": "big.bin=" + big})
	want := sums(big)
	hs, _, _ := hashesOf(c, "GET", "/盘/big.bin")
	if !strings.EqualFold(hs, want[65:]) {
		t.Fatalf("网盘给了的 MD5 应当直接显示：%s", hs)
	}
	hashDriveHold.Store(true)
	defer hashDriveHold.Store(false)
	_, id, _ := hashesOf(c, "POST", "/盘/big.bin")
	if _, again, _ := hashesOf(c, "POST", "/盘/big.bin"); id == 0 || again != id {
		t.Fatalf("正在算时应当返回同一个任务：%d %d", id, again)
	}
	if code, _ := c.do("POST", fmt.Sprintf("/api/v1/tasks/%d/cancel", id), nil); code != 200 {
		t.Fatalf("取消失败：%d", code)
	}
	g.wait(id)
	hashDriveHold.Store(false)
	if hs, id, _ := hashesOf(c, "GET", "/盘/big.bin"); len(hs) != 32 || id != 0 {
		t.Fatalf("取消之后不该有结果：%s %d", hs, id)
	}
	_, id, _ = hashesOf(c, "POST", "/盘/big.bin")
	g.wait(id)
	if hs, id, _ := hashesOf(c, "GET", "/盘/big.bin"); !strings.EqualFold(hs, want) || id != 0 {
		t.Fatalf("结果不对：%s %d", hs, id)
	}
}

func TestHashRespectsAccess(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/甲/只能看名字.txt", "deny", access.Read)
	g.fs.Mkdir(g.ctx, "/甲", "锁")
	g.put("/甲", "a.txt", "hello")
	g.put("/甲", "只能看名字.txt", "hello")
	g.put("/甲/锁", "b.txt", "hello")
	g.put("/乙", "c.txt", "hello")
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	bob, admin := g.login("bob"), g.login("admin")
	hashesOf(admin, "POST", "/甲/a.txt")
	if hs, _, code := hashesOf(bob, "GET", "/甲/a.txt"); hs != "" || code != 200 {
		t.Fatalf("别人算的不该给他看：%s %d", hs, code)
	}
	for _, p := range []string{"/甲/只能看名字.txt", "/甲/锁/b.txt", "/乙/c.txt"} {
		for _, m := range []string{"GET", "POST"} {
			if _, _, code := hashesOf(bob, m, p); code == 200 {
				t.Errorf("%s %s 应当被拒绝", m, p)
			}
		}
		if code, _ := bob.do("POST", "/api/v1/fs/links", map[string]any{"paths": []string{p}}); code == 200 {
			t.Errorf("给没有权限的 %s 签了链接", p)
		}
	}
	guest := newClient(t, g.ts.URL)
	if _, _, code := hashesOf(guest, "POST", "/甲/a.txt"); code != 401 {
		t.Fatalf("访客不能算：%d", code)
	}
	if code, _ := guest.do("POST", "/api/v1/fs/links", map[string]any{"paths": []string{"/甲/a.txt"}}); code != 401 {
		t.Fatalf("没开放访客时不能要链接：%d", code)
	}
	// 收回权限之后，算过的也不能再看。
	hashesOf(bob, "POST", "/甲/a.txt")
	g.rule("/甲/a.txt", "deny", access.Read)
	if _, _, code := hashesOf(bob, "GET", "/甲/a.txt"); code == 200 {
		t.Fatal("收回权限之后还看得到")
	}
}

func TestLinks(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/甲")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/甲/歌/禁.txt", "deny", access.Read)
	odd := "it's #1 100% & 你好+?.txt"
	if runtime.GOOS == "windows" {
		// 本地文件名不能含问号，改用带百分号的字面序列，仍能检出重复解码。
		odd = "it's #1 100% & 你好+%3F.txt"
	}
	g.fs.Mkdir(g.ctx, "/甲", "歌")
	g.fs.Mkdir(g.ctx, "/甲/歌", "锁")
	g.put("/甲", odd, "one")
	g.put("/甲/歌", "二.txt", "two")
	g.put("/甲/歌", "禁.txt", "no")
	g.put("/甲/歌/锁", "三.txt", "three")
	g.metas.Save(meta.Meta{Path: "/甲/歌/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	bob := g.login("bob")
	hashesOf(bob, "POST", "/歌/二.txt")
	code, out := bob.do("POST", "/api/v1/fs/links", map[string]any{"paths": []string{"/" + odd, "/歌"}})
	if code != 200 {
		t.Fatalf("要链接失败：%d %v", code, out)
	}
	left := int64(out["expires_at"].(float64)) - time.Now().Unix()
	if out["skipped"].(float64) != 2 || left < 4*3600-60 || left > 4*3600 {
		t.Fatalf("跳过 %v 项，还有 %d 秒失效", out["skipped"], left)
	}
	got := map[string]string{}
	for _, x := range out["files"].([]any) {
		f := x.(map[string]any)
		// 不带会话也能下载：命令行里没有 Cookie。
		res, err := http.Get(g.ts.URL + f["url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		hs, _ := f["hashes"].(map[string]any)
		got[f["name"].(string)] = fmt.Sprint(res.StatusCode, " ", string(b), " ", len(hs))
		if strings.ContainsAny(f["url"].(string), "'\" \n") {
			t.Fatalf("地址里有没转义的字符：%s", f["url"])
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(map[string]string{odd: "200 one 0", "歌/二.txt": "200 two 2"}) {
		t.Fatalf("结果不对：%v", got)
	}
	for _, in := range [][]string{{}, {"/没有"}} {
		if code, _ := bob.do("POST", "/api/v1/fs/links", map[string]any{"paths": in}); code == 200 {
			t.Errorf("%v 应当出错", in)
		}
	}
}
