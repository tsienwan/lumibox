package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

func (e *env) index(p search.IndexParams) *task.Task {
	e.t.Helper()
	p.V = 1
	id, err := e.tasks.Submit(search.KindIndex, e.admin.ID, "索引", p)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.wait(id)
}

func (e *env) found(q string) int {
	e.t.Helper()
	hits, err := e.idx.Search(e.ctx, q, "/", 100, func(string) bool { return true })
	if err != nil {
		e.t.Fatal(err)
	}
	return len(hits)
}

// 一个存储出错时记进失败项、接着索引别的；它原来的条目留着，恢复之后再对账。
func TestIndexSkipsBrokenStorage(t *testing.T) {
	e := newEnv(t)
	bad := filepath.Join(e.dir, "bad")
	os.MkdirAll(filepath.Join(bad, "子目录"), 0o755)
	e.storage("/0坏", "local", map[string]any{"root": bad})
	e.put("/0坏/子目录", "留着的.txt", "x")
	e.put("/甲", "alpha-one.txt", "x")
	if tk := e.index(search.IndexParams{}); tk.State != task.Succeeded {
		t.Fatalf("第一次建索引应该成功：%+v", tk)
	}

	os.Rename(bad, bad+"-掉线")
	e.fs.Reload(e.ctx)
	e.put("/乙", "beta-two.txt", "x")
	os.Remove(filepath.Join(e.dir, "a", "alpha-one.txt"))
	tk := e.index(search.IndexParams{})
	if tk.State != task.Failed || len(tk.Failures) != 1 || tk.Failures[0].Path != "/0坏" {
		t.Fatalf("应该只有掉线的存储记进失败项：%s %+v", tk.State, tk.Failures)
	}
	if e.found("beta-two") != 1 || e.found("alpha-one") != 0 {
		t.Fatal("别的存储应该照常对账：新文件搜得到，删掉的搜不到")
	}
	if e.found("留着的") != 1 {
		t.Fatal("掉线的存储原来的条目不能删")
	}

	os.Rename(bad+"-掉线", bad)
	os.Remove(filepath.Join(bad, "子目录", "留着的.txt"))
	e.fs.Reload(e.ctx)
	if tk := e.index(search.IndexParams{}); tk.State != task.Succeeded || e.found("留着的") != 0 {
		t.Fatalf("恢复之后应该重新对账：%+v", tk)
	}
}

// 挂在 / 的存储掉线、下面还挂着别的存储：目录打得开但内容不全，不能把没列出来的当成删掉了。
func TestIndexKeepsEntriesOfPartialListing(t *testing.T) {
	e := newEnv(t)
	root := filepath.Join(e.dir, "root")
	os.MkdirAll(root, 0o755)
	e.storage("/", "local", map[string]any{"root": root})
	e.put("/", "根上的文件.txt", "x")
	e.index(search.IndexParams{})
	os.Rename(root, root+"-掉线")
	e.fs.Reload(e.ctx)
	e.put("/甲", "gamma.txt", "x")
	if tk := e.index(search.IndexParams{}); len(tk.Failures) != 1 || e.found("根上的文件") != 1 || e.found("gamma") != 1 {
		t.Fatalf("根上的条目要留着，别的存储照常索引：%+v", tk.Failures)
	}
}

// 跳过的目录、超过深度的内容不进索引；原来在索引里的也清掉。没有上级目录记录的旧条目一样清得掉。
func TestIndexIgnoreDepthOrphans(t *testing.T) {
	e := newEnv(t)
	for _, d := range []string{"照片", "缓存"} {
		e.fs.Mkdir(e.ctx, "/甲", d)
		e.put("/甲/"+d, d+"里的.txt", "x")
	}
	e.index(search.IndexParams{})
	if e.found("缓存里的") != 1 {
		t.Fatal("没有跳过时应该搜得到")
	}
	e.idx.Upsert("/甲/没了/很久/孤儿.txt", false, 1, vfs.Item{}.ModTime)
	e.index(search.IndexParams{Ignore: []string{"甲/缓存/"}})
	if e.found("缓存") != 0 || e.found("照片里的") != 1 || e.found("孤儿") != 0 {
		t.Fatal("跳过的目录和孤儿条目应该清掉，别的留着")
	}
	e.index(search.IndexParams{Paths: []string{"/甲"}, Depth: 1})
	if e.found("照片里的") != 0 || e.found("照片") != 1 {
		t.Fatal("超过深度的内容不该在索引里")
	}
}

// 删除一个中文名字的目录，下面的文件也要从索引里消失；名字只是开头相同的兄弟目录不能受影响。
func TestIndexRemoveSubtree(t *testing.T) {
	e := newEnv(t)
	for i, p := range []string{"/甲/目录", "/甲/目录/里面.txt", "/甲/目录/更深/最里面.txt", "/甲/目录2", "/甲/目录2/别的.txt", "/甲/目录0.txt"} {
		e.idx.Upsert(p, i < 1, 1, vfs.Item{}.ModTime)
	}
	e.idx.Remove("/甲/目录")
	if n := e.idx.Count(); n != 3 {
		t.Fatalf("应该剩下 3 条，实际 %d", n)
	}
	if e.found("里面") != 0 || e.found("别的") != 1 {
		t.Fatal(fmt.Sprint("删错了：", e.found("里面"), e.found("别的")))
	}
}
