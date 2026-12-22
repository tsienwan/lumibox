package app

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const testChunk = 8 << 20

// uploads 返回数据目录里还留着的分片目录数。
func (g *gwEnv) uploads() int {
	ents, _ := os.ReadDir(filepath.Join(g.dir, "data", "uploads"))
	return len(ents)
}

func (c *client) chunk(id string, i int, body string) int {
	req, _ := http.NewRequest("PUT", c.base+fmt.Sprintf("/api/v1/fs/upload/%s/%d", id, i), strings.NewReader(body))
	req.Header.Set("Origin", c.base)
	res, err := c.c.Do(req)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

// 同一个文件一边传分片，一边在另一个标签页重新开始（续传）；用 -race 跑能抓到会话上没加锁的读写。
func TestUploadResumeWhileUploading(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	init := map[string]any{"dir": "/甲", "name": "big.bin", "size": 3 * testChunk}
	_, out := c.do("POST", "/api/v1/fs/upload/init", init)
	id := out["id"].(string)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if _, out := c.do("POST", "/api/v1/fs/upload/init", init); out["id"] != id {
					t.Errorf("续传应该接上同一个会话：%v", out)
					return
				}
			}
		}
	}()
	body := strings.Repeat("x", testChunk)
	for i := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code := c.chunk(id, i, body); code != 200 {
				t.Errorf("分片 %d：%d", i, code)
			}
		}()
		if i == 0 {
			// 分片没收齐时提交要拒绝，不能写出半个文件。
			if code, _ := c.do("POST", "/api/v1/fs/upload/"+id+"/complete", nil); code != 400 {
				t.Errorf("没收齐就提交应该拒绝：%d", code)
			}
		}
	}
	for {
		if _, out := c.do("POST", "/api/v1/fs/upload/init", init); len(out["received"].([]any)) == 3 {
			break
		}
	}
	close(stop)
	wg.Wait()
	if code, out := c.do("POST", "/api/v1/fs/upload/"+id+"/complete", nil); code != 200 {
		t.Fatalf("提交失败：%d %v", code, out)
	}
	if it, err := g.fs.Stat(g.ctx, "/甲/big.bin"); err != nil || it.Size != 3*testChunk {
		t.Fatalf("文件不完整：%v %v", it.Size, err)
	}
	if g.uploads() != 0 {
		t.Fatal("写完以后分片应该删掉")
	}
}

// 同时提交两次只写一次；提交和取消撞在一起时，要么写成一个完整的文件，要么什么都没有，分片都清干净。
func TestUploadCompleteOnceAndAbort(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	body := strings.Repeat("y", testChunk)
	for round := range 6 {
		name := fmt.Sprintf("f%d.bin", round)
		_, out := c.do("POST", "/api/v1/fs/upload/init", map[string]any{"dir": "/甲", "name": name, "size": testChunk + 3})
		id := out["id"].(string)
		c.chunk(id, 0, body)
		c.chunk(id, 1, "end")
		var wg sync.WaitGroup
		codes := make([]int, 3)
		for i := range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if i == 2 && round%2 == 1 {
					codes[i], _ = c.do("DELETE", "/api/v1/fs/upload/"+id, nil)
					return
				}
				codes[i], _ = c.do("POST", "/api/v1/fs/upload/"+id+"/complete", nil)
			}()
		}
		wg.Wait()
		ok := 0
		for i, code := range codes {
			switch {
			case i == 2 && round%2 == 1:
				if code != 200 && code != 404 {
					t.Fatalf("取消：%d", code)
				}
			case code == 200:
				ok++
			case code != 404 && code != 409:
				t.Fatalf("第 %d 轮出现意外的状态码：%v", round, codes)
			}
		}
		it, err := g.fs.Stat(g.ctx, "/甲/"+name)
		if ok > 1 || (ok == 1) != (err == nil) || (err == nil && it.Size != testChunk+3) {
			t.Fatalf("第 %d 轮：写成 %d 次，文件 %d 字节 %v，状态码 %v", round, ok, it.Size, err, codes)
		}
		if round%2 == 0 && ok != 1 {
			t.Fatalf("没有取消时应该写成一次：%v", codes)
		}
		if g.uploads() != 0 {
			t.Fatalf("第 %d 轮：分片没有清掉", round)
		}
	}
	if _, out := c.do("GET", "/api/v1/fs/list?path=/%E7%94%B2", nil); strings.Contains(fmt.Sprint(out), "part") {
		t.Fatal("存储里不能留下临时文件")
	}
}
