package app

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
)

// nocase 是不分大小写的存储：和 SMB、OneDrive、Dropbox 一样，存着 a.txt 时问 A.txt 也有，就是它自己。
type nocase struct {
	*local.Local
	root string
}

func init() {
	driver.Register(driver.Info{Slug: "test-nocase", Name: "不分大小写的存储", Category: driver.CategoryLocal, Config: local.Config{}, Trash: driver.TrashMove, NoCache: true,
		New: func() driver.Driver { return &nocase{Local: &local.Local{}} }})
}

func (n *nocase) Init(ctx context.Context, env driver.Env) error {
	var c local.Config
	if err := env.Config(&c); err != nil {
		return err
	}
	n.root = c.Root
	return n.Local.Init(ctx, env)
}

// real 换成硬盘上真正的大小写写法；没有的部分原样留着。
func (n *nocase) real(r driver.Ref) driver.Ref {
	out := "/"
	for _, seg := range strings.Split(strings.Trim(r.Path, "/"), "/") {
		ents, _ := os.ReadDir(filepath.Join(n.root, filepath.FromSlash(out)))
		for _, e := range ents {
			if strings.EqualFold(e.Name(), seg) {
				seg = e.Name()
				break
			}
		}
		out = path.Join(out, seg)
	}
	r.Path = out
	return r
}

func (n *nocase) Stat(ctx context.Context, r driver.Ref) (driver.Entry, error) {
	return n.Local.Stat(ctx, n.real(r))
}
func (n *nocase) List(ctx context.Context, r driver.Ref) ([]driver.Entry, error) {
	return n.Local.List(ctx, n.real(r))
}
func (n *nocase) Open(ctx context.Context, r driver.Ref, o driver.OpenOptions) (*driver.Link, error) {
	return n.Local.Open(ctx, n.real(r), o)
}
func (n *nocase) Remove(ctx context.Context, r driver.Ref) error {
	return n.Local.Remove(ctx, n.real(r))
}
func (n *nocase) Rename(ctx context.Context, r driver.Ref, name string) (driver.Entry, error) {
	return n.Local.Rename(ctx, n.real(r), name)
}
func (n *nocase) Move(ctx context.Context, r, d driver.Ref) (driver.Entry, error) {
	return n.Local.Move(ctx, n.real(r), n.real(d))
}

// 改名时只差大小写：分大小写的存储上那是另一个文件，不能盖掉；不分的存储上就是它自己，不能当成别的先删掉。
func TestRenameCaseOnly(t *testing.T) {
	g := newGW(t)
	os.MkdirAll(filepath.Join(g.dir, "c"), 0o755)
	g.storage("/丙", "test-nocase", map[string]any{"root": filepath.Join(g.dir, "c")})
	app, _, err := g.auth.CreateAppPassword(g.admin, "dav", []string{"/"}, false)
	if err != nil {
		t.Fatal(err)
	}
	dav := func(method, from, to string, overwrite string) int {
		t.Helper()
		req, _ := http.NewRequest(method, g.ts.URL+"/dav"+(&url.URL{Path: from}).EscapedPath(), nil)
		req.Header.Set("Destination", g.ts.URL+"/dav"+(&url.URL{Path: to}).EscapedPath())
		if overwrite != "" {
			req.Header.Set("Overwrite", overwrite)
		}
		req.SetBasicAuth("admin", app)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	names := func(p string) string {
		t.Helper()
		its, err := g.fs.List(g.ctx, p, true)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range its {
			out = append(out, it.Name)
		}
		return strings.Join(out, " ")
	}
	admin := g.login("admin")

	// 分大小写：a.txt 和 A.txt 是两个文件。
	g.put("/甲", "a.txt", "lower")
	// 先查实际文件系统。Windows 上直接尝试再存一份会被正常的防覆盖检查拦下。
	if _, err := os.Stat(filepath.Join(g.dir, "a", "A.txt")); os.IsNotExist(err) {
		g.put("/甲", "A.txt", "upper")
		if code, out := admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/a.txt", "name": "A.txt"}); code != 409 {
			t.Errorf("已经有 A.txt 了，不该改得成：%d %v", code, out)
		}
		g.runTask(admin, "/api/v1/fs/batch-rename", map[string]any{"dir": "/甲", "pairs": []map[string]string{{"from": "a.txt", "to": "A.txt"}}})
		if code := dav("MOVE", "/甲/a.txt", "/甲/A.txt", "F"); code != 412 {
			t.Errorf("WebDAV 说了不要覆盖：%d", code)
		}
		if g.read("/甲/a.txt") != "lower" || g.read("/甲/A.txt") != "upper" {
			t.Fatal("A.txt 被 a.txt 盖掉了")
		}
		// 客户端说了要覆盖：旧的那个进回收站，不是直接没了。
		if code := dav("MOVE", "/甲/a.txt", "/甲/A.txt", "T"); code != 204 || g.read("/甲/A.txt") != "lower" || len(g.trash(admin)) != 1 {
			t.Fatalf("WebDAV 覆盖移动不对：%d %s", code, names("/甲"))
		}
	} else if err != nil {
		t.Fatal(err)
	} else {
		g.rename(admin, "/甲/a.txt", "A.txt")
		if names("/甲") != "A.txt" || g.read("/甲/A.txt") != "lower" {
			t.Fatalf("不分大小写时应该只改写法，保留内容：%s", names("/甲"))
		}
	}
	g.rename(admin, "/甲/A.txt", "a.TXT")
	if names("/甲") != "a.TXT" {
		t.Fatalf("只是换个大小写写法时应该改得成：%s", names("/甲"))
	}

	// 不分大小写：Doc.txt 就是 doc.txt 自己。
	before := len(g.trash(admin))
	g.dirs("/丙/Dir")
	g.put("/丙/Dir", "doc.txt", "keep")
	for _, c := range []struct {
		to, overwrite string
		code          int
		names         string
	}{{"Doc.txt", "", 201, "Doc.txt"}, {"DOC.txt", "T", 201, "DOC.txt"}, {"doc.txt", "F", 201, "doc.txt"}} {
		if code := dav("MOVE", "/丙/Dir/"+names("/丙/Dir"), "/丙/Dir/"+c.to, c.overwrite); code != c.code || names("/丙/Dir") != c.names || g.read("/丙/Dir/"+c.names) != "keep" {
			t.Fatalf("WebDAV 只改大小写成 %s：%d，目录里是 %q", c.to, code, names("/丙/Dir"))
		}
	}
	g.rename(admin, "/丙/Dir/doc.txt", "Doc.txt")
	// 复制到自己的另一种写法、上级目录换个写法：都是它自己，不能先把它删掉。
	if code := dav("COPY", "/丙/Dir/Doc.txt", "/丙/Dir/doc.TXT", "T"); code != 403 {
		t.Errorf("不能复制到自己身上：%d", code)
	}
	if code := dav("MOVE", "/丙/Dir/Doc.txt", "/丙/DIR/Doc.txt", "T"); code < 400 {
		t.Errorf("源和目标是同一个：%d", code)
	}
	if names("/丙/Dir") != "Doc.txt" || g.read("/丙/Dir/Doc.txt") != "keep" || len(g.trash(admin)) != before {
		t.Fatalf("文件不该动过：%q，回收站 %d 项", names("/丙/Dir"), len(g.trash(admin)))
	}
	if code := dav("MOVE", "/丙/Dir", "/丙/dir", "T"); code != 201 || names("/丙") != "dir" || g.read("/丙/dir/Doc.txt") != "keep" {
		t.Fatalf("WebDAV 只改目录的大小写：%d，%q", code, names("/丙"))
	}
}
