package app

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/search"
)

// hashDrive 是测试用的网盘：只有根目录，每个文件带一种指定的校验值，记下被读了多少字节。
type hashDrive struct {
	cfg struct {
		Algo  string `json:"algo"`
		Files string `json:"files"` // 每行一个“名字=内容”
	}
	files map[string]string
	read  *atomic.Int64
}

var hashDriveRead atomic.Int64
var hashDriveHold atomic.Bool // 读文件时一直等着，直到被取消

func init() {
	driver.Register(driver.Info{Slug: "test-hash", Name: "测试网盘", Category: driver.CategoryCloud, Config: hashDrive{}.cfg, Trash: driver.TrashNative,
		New: func() driver.Driver { return &hashDrive{files: map[string]string{}, read: &hashDriveRead} }})
}

func (d *hashDrive) Init(_ context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	for _, l := range strings.Split(d.cfg.Files, "\n") {
		if n, c, ok := strings.Cut(l, "="); ok {
			d.files[n] = c
		}
	}
	return nil
}
func (d *hashDrive) Close() error { return nil }

func (d *hashDrive) List(context.Context, driver.Ref) ([]driver.Entry, error) {
	var out []driver.Entry
	for n, c := range d.files {
		e := driver.Entry{Name: n, Size: int64(len(c)), ModTime: time.Unix(1700000000, 0)}
		switch d.cfg.Algo {
		case "md5":
			h := md5.Sum([]byte(c))
			e.Hashes = map[string]string{"md5": strings.ToUpper(hex.EncodeToString(h[:]))}
		case "sha1":
			h := sha1.Sum([]byte(c))
			e.Hashes = map[string]string{"sha1": hex.EncodeToString(h[:])}
		}
		out = append(out, e)
	}
	return out, nil
}

func (d *hashDrive) Open(_ context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	c, ok := d.files[path.Base(f.Path)]
	if !ok {
		return nil, driver.ErrNotFound
	}
	return &driver.Link{Size: int64(len(c)), Reader: driver.RangeReaderFunc(func(ctx context.Context, off, n int64) (io.ReadCloser, error) {
		if hashDriveHold.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		b := c[off:]
		if n >= 0 && n < int64(len(b)) {
			b = b[:n]
		}
		d.read.Add(int64(len(b)))
		return io.NopCloser(bytes.NewReader([]byte(b))), nil
	})}, nil
}

func (d *hashDrive) Remove(_ context.Context, f driver.Ref) error {
	if _, ok := d.files[path.Base(f.Path)]; !ok {
		return errors.New("没有")
	}
	delete(d.files, path.Base(f.Path))
	return nil
}

func (g *gwEnv) dups(c *client, p string, read bool) usage {
	g.t.Helper()
	if code, ec := g.runTask(c, "/api/v1/fs/duplicates", map[string]any{"path": p, "read": read}); code != 200 {
		g.t.Fatalf("提交查重失败：%d %s", code, ec)
	}
	return g.dupsOf(c, p)
}

func (g *gwEnv) dupsOf(c *client, p string) usage {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/fs/duplicates?path="+url.QueryEscape(p), nil)
	rep, _ := out["report"].(map[string]any)
	if code != 200 || rep == nil {
		g.t.Fatalf("读取查重结果失败：%d %v", code, out)
	}
	return rep
}

// groups 写成“路径 路径 | 路径 路径”。
func (u usage) groups() string {
	var out []string
	for _, x := range u["groups"].([]any) {
		var ps []string
		for _, f := range x.(map[string]any)["files"].([]any) {
			ps = append(ps, f.(map[string]any)["path"].(string))
		}
		out = append(out, strings.Join(ps, " "))
	}
	return strings.Join(out, " | ")
}

func (g *gwEnv) dupsRemove(c *client, p string, paths ...string) (string, int) {
	g.t.Helper()
	code, out := c.do("POST", "/api/v1/fs/duplicates/remove", map[string]any{"path": p, "paths": paths})
	if code != 200 {
		return out["error"].(map[string]any)["message"].(string), 0
	}
	msg := ""
	for _, f := range out["failed"].([]any) {
		msg += f.(map[string]any)["path"].(string) + "：" + f.(map[string]any)["error"].(string) + "\n"
	}
	return msg, len(out["trashed"].([]any))
}

func TestDupsLocal(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	big := strings.Repeat("0123456789abcdef", 20000) // 320 KB，比开头和结尾加起来长
	mid := big[:160000] + "!" + big[160001:]         // 大小、开头、结尾都一样，只有中间不同
	end := big[:len(big)-1] + "!"
	g.fs.Mkdir(g.ctx, "/甲", "子")
	g.put("/甲", "大.bin", big)
	g.put("/甲/子", "大 副本.bin", big)
	g.put("/乙", "大.bin", big)
	g.put("/甲", "中间不同.bin", mid)
	g.put("/甲", "结尾不同.bin", end)
	g.put("/甲", "小.txt", "hello")
	g.put("/乙", "小.txt", "hello")
	g.put("/乙", "同样大小.txt", "world")
	g.put("/甲", "空1", "")
	g.put("/乙", "空2", "")

	rep := g.dups(c, "/", false)
	if rep.groups() != "/乙/大.bin /甲/大.bin /甲/子/大 副本.bin | /乙/小.txt /甲/小.txt" || rep.n("unsure") != 0 {
		t.Fatalf("结果不对：%s %v", rep.groups(), rep["unsure"])
	}
	// 用索引时，索引里过时的内容要重新核对：没了的、改过大小的都不能算。
	g.index(search.IndexParams{})
	os.Remove(filepath.Join(g.dir, "b", "大.bin"))
	os.WriteFile(filepath.Join(g.dir, "b", "小.txt"), []byte("hello again"), 0o644)
	if rep = g.dups(c, "/", false); rep["indexed"] != true || rep.groups() != "/甲/大.bin /甲/子/大 副本.bin" {
		t.Fatalf("用索引查的结果不对：%v %s", rep["indexed"], rep.groups())
	}
}

// 不同的网盘：只有同一种算法的才比；本机的文件按网盘用的算法算，不用下载网盘里的。
func TestDupsAcrossDrives(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	hashDriveRead.Store(0)
	x := strings.Repeat("x", 200000)
	y := strings.Repeat("x", 100000) + "y" + strings.Repeat("x", 99999)
	add := func(mount, algo string, files string) {
		g.storage(mount, "test-hash", map[string]any{"algo": algo, "files": files})
	}
	add("/盘1", "md5", "a.bin="+x+"\nb.bin="+y)
	add("/盘2", "sha1", "c.bin="+x)
	add("/盘3", "", "d.bin="+x)
	if rep := g.dups(c, "/", false); rep.groups() != "" || rep.n("unsure") != 4 || rep.n("unsure_size") != 800000 || hashDriveRead.Load() != 0 {
		t.Fatalf("没有共同算法时不能猜，也不能擅自下载：%s %v 读了 %d", rep.groups(), rep["unsure"], hashDriveRead.Load())
	}
	// 本机有一份：同时算出 MD5 和 SHA-1，把两个网盘的接到一起；没有校验值的那个仍然不知道。
	g.put("/甲", "e.bin", x)
	if rep := g.dups(c, "/", false); rep.groups() != "/甲/e.bin /盘1/a.bin /盘2/c.bin" || rep.n("unsure") != 1+3+1 || hashDriveRead.Load() != 0 {
		t.Fatalf("结果不对：%s %v 读了 %d", rep.groups(), rep["unsure"], hashDriveRead.Load())
	}
	// 明确要求时才从网盘读。
	if rep := g.dups(c, "/", true); rep.groups() != "/甲/e.bin /盘1/a.bin /盘2/c.bin /盘3/d.bin" || rep.n("unsure") != 0 || hashDriveRead.Load() == 0 {
		t.Fatalf("结果不对：%s %v 读了 %d", rep.groups(), rep["unsure"], hashDriveRead.Load())
	}
	// 读过的记着，再查不用重读；这份结果里也不会再说不知道。
	n := hashDriveRead.Load()
	if rep := g.dups(c, "/", false); rep.n("unsure") != 0 || hashDriveRead.Load() != n {
		t.Fatalf("读过全文的应该记着：%v 又读了 %d", rep["unsure"], hashDriveRead.Load()-n)
	}
}

// 从两个路径看到的同一个文件不是重复：删掉“多余的”就全没了。
func TestDupsSameFileTwice(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "子")
	g.put("/甲/子", "只有一份.bin", "only one copy")
	g.storage("/别名", "alias", map[string]any{"paths": "/甲/子", "read_only": true})
	g.storage("/重叠", "local", map[string]any{"root": filepath.Join(g.dir, "a", "子")})
	if err := os.Link(filepath.Join(g.dir, "a", "子", "只有一份.bin"), filepath.Join(g.dir, "a", "硬链接.bin")); err != nil {
		t.Skip(err)
	}
	if rep := g.dups(c, "/", false); rep.groups() != "" {
		t.Fatalf("同一个文件被当成了重复：%s", rep.groups())
	}
	g.put("/乙", "真的副本.bin", "only one copy")
	if rep := g.dups(c, "/", false); rep.groups() != "/乙/真的副本.bin /甲/子/只有一份.bin" {
		t.Fatalf("结果不对：%s", rep.groups())
	}
}

func TestDupsRemove(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	for _, n := range []string{"1.bin", "2.bin", "3.bin"} {
		g.put("/甲", n, "same content")
	}
	g.put("/乙", "4.bin", "same content")
	g.put("/乙", "别的.bin", "something else")
	if rep := g.dups(c, "/", false); rep.groups() != "/乙/4.bin /甲/1.bin /甲/2.bin /甲/3.bin" {
		t.Fatalf("结果不对：%s", rep.groups())
	}
	if msg, _ := g.dupsRemove(c, "/", "/乙/4.bin", "/甲/1.bin", "/甲/2.bin", "/甲/3.bin"); !strings.Contains(msg, "没有找到要留下的那一份") || !g.exists("/甲/1.bin") || !g.exists("/乙/4.bin") {
		t.Fatalf("不能把一组全删掉：%s", msg)
	}
	if msg, _ := g.dupsRemove(c, "/", "/乙/别的.bin"); !strings.Contains(msg, "结果里没有这个文件") || !g.exists("/乙/别的.bin") {
		t.Fatalf("不在结果里的不能从这里删：%s", msg)
	}
	if msg, n := g.dupsRemove(c, "/", "/甲/2.bin"); msg != "" || n != 1 || g.exists("/甲/2.bin") {
		t.Fatalf("删除失败：%q %d", msg, n)
	}
	if rep := g.dupsOf(c, "/"); rep.groups() != "/乙/4.bin /甲/1.bin /甲/3.bin" {
		t.Fatalf("删除之后结果没有更新：%s", rep.groups())
	}
	// 查找之后要留下的那一份没了、要删的改过了：都不删。
	os.WriteFile(filepath.Join(g.dir, "a", "3.bin"), []byte("changed!!!!!"), 0o644)
	os.Chtimes(filepath.Join(g.dir, "a", "3.bin"), time.Unix(1600000000, 0), time.Unix(1600000000, 0))
	if msg, _ := g.dupsRemove(c, "/", "/甲/3.bin"); !strings.Contains(msg, "改过") || !g.exists("/甲/3.bin") {
		t.Fatalf("改过的不能删：%s", msg)
	}
	os.Remove(filepath.Join(g.dir, "b", "4.bin"))
	if msg, _ := g.dupsRemove(c, "/", "/甲/1.bin"); !strings.Contains(msg, "没有找到要留下的那一份") || !g.exists("/甲/1.bin") {
		t.Fatalf("最后一份不能删：%s", msg)
	}
}

// 查不到不能读的文件；结果只给自己看；没有删除权限的不能从这里删。
func TestDupsRespectsAccess(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/乙", "allow", access.List, access.Read, access.Delete)
	g.rule("/甲/只能看名字", "deny", access.Read)
	for _, d := range []string{"只能看名字", "锁", "藏"} {
		g.fs.Mkdir(g.ctx, "/甲", d)
		g.put("/甲/"+d, "x.bin", "same content")
	}
	g.put("/甲", "x.bin", "same content")
	g.put("/乙", "x.bin", "same content")
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.metas.Save(meta.Meta{Path: "/甲", Hide: &meta.Field[[]string]{Value: []string{"藏"}}}, auth.HashPassword)
	bob, admin := g.login("bob"), g.login("admin")
	if rep := g.dups(bob, "/", false); rep.groups() != "/乙/x.bin /甲/x.bin" || rep.n("skipped") != 1 {
		t.Fatalf("看到了不该看到的：%s", rep.groups())
	}
	if _, out := admin.do("GET", "/api/v1/fs/duplicates?path=/", nil); out["report"] != nil {
		t.Fatal("结果只给查的人看")
	}
	if msg, _ := g.dupsRemove(bob, "/", "/甲/x.bin"); msg == "" || !g.exists("/甲/x.bin") {
		t.Fatal("没有删除权限也删掉了")
	}
	g.rule("/甲/x.bin", "deny", access.List, access.Read)
	if rep := g.dupsOf(bob, "/"); rep.groups() != "" {
		t.Fatalf("收回权限之后还看得到：%s", rep.groups())
	}
	if code, _ := newClient(t, g.ts.URL).do("POST", "/api/v1/fs/duplicates", map[string]any{"path": "/"}); code != 401 {
		t.Fatalf("访客不能查重：%d", code)
	}
}
