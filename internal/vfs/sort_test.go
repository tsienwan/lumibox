package vfs

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

// sortTestItems 造一批名字：中英文、大小写、带数字的混在一起，还有只差大小写的（考验先后不变）和完全同名的。
// Size 记着原来排第几，好看出同名的几项有没有换位置。
func sortTestItems(n int, seed uint64) []Item {
	r := rand.New(rand.NewPCG(seed, 7))
	parts := []string{"IMG_", "img_", "照片", "Résumé", "ÉCOLE", "İstanbul", "Straße", "周报", "a", "B", "", "z", "ß", "Ａ", "ａ", "\xff坏的"}
	out := make([]Item, n)
	for i := range out {
		name := parts[r.IntN(len(parts))] + parts[r.IntN(len(parts))]
		if r.IntN(3) > 0 {
			name += fmt.Sprint(r.IntN(n))
		}
		out[i] = Item{Entry: driver.Entry{Name: name, IsDir: r.IntN(5) == 0, Size: int64(i)}}
	}
	return out
}

// sortSlow 是最直白的写法：每比较一次都转一次小写。SortItems 的结果必须和它一模一样。
func sortSlow(items []Item) {
	sort.SliceStable(items, func(a, b int) bool {
		if items[a].IsDir != items[b].IsDir {
			return items[a].IsDir
		}
		return strings.ToLower(items[a].Name) < strings.ToLower(items[b].Name)
	})
}

func TestSortItemsSameOrder(t *testing.T) {
	key := func(items []Item) (out []string) {
		for _, it := range items {
			out = append(out, fmt.Sprintf("%v %q %d", it.IsDir, it.Name, it.Size))
		}
		return out
	}
	for seed := range uint64(40) {
		for _, n := range []int{0, 1, 2, 13, 300, 3000} {
			a := sortTestItems(n, seed)
			b := slices.Clone(a)
			SortItems(a)
			sortSlow(b)
			if !slices.Equal(key(a), key(b)) {
				t.Fatalf("%d 项（种子 %d）排出来的顺序变了", n, seed)
			}
		}
	}
}

// 每项的名字只转一次小写：上万项的目录里，比较的次数是项数的十几倍，每次都转会多花一百多毫秒。
func TestSortItemsAllocs(t *testing.T) {
	const n = 5000
	src, buf := make([]Item, n), make([]Item, n)
	for i := range src {
		src[i].Name = fmt.Sprintf("IMG_%05d.JPG", i*7919%n)
	}
	got := testing.AllocsPerRun(3, func() { copy(buf, src); SortItems(buf) })
	if got > n+20 {
		t.Fatalf("排 %d 项分配了 %.0f 次内存，说明名字反复转了小写", n, got)
	}
}

func BenchmarkSortItems(b *testing.B) {
	src := make([]Item, 20000)
	for i := range src {
		src[i].Name = fmt.Sprintf("IMG_%05d.JPG", i*7919%len(src))
	}
	buf := make([]Item, len(src))
	b.ReportAllocs()
	for b.Loop() {
		copy(buf, src)
		SortItems(buf)
	}
}
