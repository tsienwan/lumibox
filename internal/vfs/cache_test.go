package vfs

import (
	"fmt"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 过期的目录没人再看也要清掉：建一次索引会把每个目录都放进缓存，不清的话内存一直占到重启。
func TestDirCacheSweep(t *testing.T) {
	ents := []driver.Entry{{Name: "a.txt"}}
	fill := func() *dirCache {
		c := newDirCache()
		for i := range 1000 {
			c.put(fmt.Sprintf("1:/old/%d", i), ents, -time.Second) // 放进去就已经过期
		}
		c.put("1:/live", ents, time.Hour)
		c.swept = time.Now().Add(-2 * sweepEvery)
		return c
	}
	check := func(c *dirCache, want int) {
		t.Helper()
		if len(c.m) != want {
			t.Errorf("还留着 %d 个目录，应该是 %d", len(c.m), want)
		}
		if _, ok := c.get("1:/live"); !ok {
			t.Error("没过期的目录也被清掉了")
		}
	}

	c := fill()
	c.put("1:/new", ents, time.Hour)
	check(c, 2)

	// 之后只有读、没有新的放进来，也会清。
	c = fill()
	c.get("1:/别的")
	check(c, 1)

	// 刚清过就不再遍历一遍：每次列目录都会走到这里。
	c = fill()
	c.swept = time.Now()
	c.put("1:/new", ents, time.Hour)
	check(c, 1002)
}
