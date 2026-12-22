package app

import (
	"fmt"
	"testing"

	"github.com/tsienwan/lumibox/internal/vfs"
)

func (e *env) found(q string) int {
	e.t.Helper()
	hits, err := e.idx.Search(e.ctx, q, "/", 100, func(string) bool { return true })
	if err != nil {
		e.t.Fatal(err)
	}
	return len(hits)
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
