package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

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

	// Windows 不允许移动驱动仍持有根句柄的目录。释放后模拟掉线，按原配置重新加载。
	e.fs.Close()
	noErr(t, os.Rename(bad, bad+"-掉线"))
	e.fs.Reload(e.ctx)
	e.put("/乙", "beta-two.txt", "x")
	noErr(t, os.Remove(filepath.Join(e.dir, "a", "alpha-one.txt")))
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

	noErr(t, os.Rename(bad+"-掉线", bad))
	noErr(t, os.Remove(filepath.Join(bad, "子目录", "留着的.txt")))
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
	e.fs.Close()
	noErr(t, os.Rename(root, root+"-掉线"))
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

// 浏览时顺带校正：没变的一条都不写；列目录之后才传上来的文件不能因为不在列表里就从索引里删掉。
func TestIndexSyncDirWritesOnlyChanges(t *testing.T) {
	e := newEnv(t)
	for i := range 30 {
		e.put("/甲", fmt.Sprintf("文件%02d.txt", i), "x")
	}
	e.index(search.IndexParams{})
	db, _ := OpenDB(filepath.Join(e.dir, "data"))
	defer db.Close()
	version := func() (n int64) { db.QueryRow(`PRAGMA data_version`).Scan(&n); return }
	items, _ := e.fs.List(e.ctx, "/甲", false)
	before := version()
	e.idx.SyncDir("/甲", items, time.Now())
	if version() != before {
		t.Fatal("内容没变时不该写数据库")
	}

	listed := time.Now().Add(-time.Second)
	items = slices.DeleteFunc(items, func(it vfs.Item) bool { return it.Name == "文件03.txt" })
	items[0].Size = 99
	e.put("/甲", "刚传上来.txt", "x")
	e.idx.Upsert("/甲/刚传上来.txt", false, 1, time.Now())
	db.Exec(`UPDATE search_nodes SET indexed_at = 1 WHERE name LIKE '文件%'`)
	e.idx.SyncDir("/甲", items, listed)
	var size int
	db.QueryRow(`SELECT size FROM search_nodes WHERE path = ?`, "/甲/"+items[0].Name).Scan(&size)
	if e.found("文件03") != 0 || e.found("刚传上来") != 1 || size != 99 {
		t.Fatalf("校正得不对：文件03=%d 刚传上来=%d 大小=%d", e.found("文件03"), e.found("刚传上来"), size)
	}
	// 全文索引和条目表要对得上。
	if _, err := db.Exec(`INSERT INTO search_fts(search_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
		t.Fatalf("全文索引和条目对不上：%v", err)
	}
}

// 只在某个目录里搜：别处匹配的再多，也不能把这个目录里的挤掉。
func TestSearchScopeNotCrowdedOut(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(filepath.Join(e.dir, "data"))
	defer db.Close()
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 6000)
		INSERT INTO search_nodes(path, parent, name, is_dir, size, mtime, indexed_at) SELECT '/甲/照片' || i, '/甲', '照片' || i, 0, 0, 0, 0 FROM n`); err != nil {
		t.Fatal(err)
	}
	e.idx.Upsert("/乙/这是一张名字很长的照片12345.jpg", false, 1, time.Now())
	for _, q := range []string{"照片", "照片1"} {
		hits, _ := e.idx.Search(e.ctx, q, "/乙", 100, func(string) bool { return true })
		if len(hits) != 1 {
			t.Fatalf("在 /乙 里搜“%s”应该找到 1 条，实际 %d", q, len(hits))
		}
	}
}

// 搜索还没结束时，别的请求照样能用数据库：索引大的时候一次要查上百毫秒，不能让登录校验、列目录都等着它。
func TestSearchDoesNotBlockOthers(t *testing.T) {
	e := newEnv(t)
	for i := range 20 {
		e.idx.Upsert(fmt.Sprintf("/甲/照片%02d.jpg", i), false, int64(i), time.Now())
	}
	asked := 0
	hits, _, err := e.idx.Find(e.ctx, search.Query{Text: "照片", Scope: "/", Limit: 100}, func(p string) bool {
		if asked++; asked > 1 {
			return true
		}
		ctx, cancel := context.WithTimeout(e.ctx, time.Second)
		defer cancel()
		var n int
		if err := e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
			t.Errorf("搜索途中读不了数据库：%v", err)
		}
		// 写也一样；搜索看到的仍是它开始时的样子。
		if _, err := e.db.ExecContext(ctx, `DELETE FROM search_nodes WHERE name = '照片07.jpg'`); err != nil {
			t.Errorf("搜索途中写不了数据库：%v", err)
		}
		return true
	})
	if err != nil || len(hits) != 20 {
		t.Fatalf("应该搜到开始时的 20 条，实际 %d：%v", len(hits), err)
	}
	// 刚写进去的、刚删掉的，下一次搜索马上看得到。
	e.idx.Upsert("/甲/照片新的.jpg", false, 1, time.Now())
	if e.found("照片新的") != 1 || e.found("照片07") != 0 || e.found("照片") != 20 {
		t.Fatalf("刚改过的索引应该马上搜得到：新的 %d，删掉的 %d，一共 %d", e.found("照片新的"), e.found("照片07"), e.found("照片"))
	}
}
