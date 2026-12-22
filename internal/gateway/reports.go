package gateway

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// reportStore 保存后台统计的结果（占用分析、查重）：一份结果一个文件，放在数据目录的 cache/reports 下。
// 它只是缓存，丢了重新统计就行，所以不进数据库和备份；格式变了时换 V，旧的当作没有。
// 正在看的几份留在内存里，十分钟没人看就放掉。
type reportStore struct {
	mu  sync.Mutex
	mem map[string]*openReport
}

type openReport struct {
	v    any
	used time.Time
}

const (
	reportKeep  = 30 * 24 * time.Hour // 多久没更新就删
	reportFiles = 200                 // 一共最多留多少份
	reportIdle  = 10 * time.Minute
)

func (s *Server) reportDir() string {
	dir := s.cfg.DataDir
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "cache", "reports")
}

// reportKey 是某个人对某个目录的一份结果的名字。结果只给统计它的那个人看。
func reportKey(kind string, user int64, g string) string {
	h := sha256.Sum256([]byte(g))
	return kind + "-" + strconv.FormatInt(user, 10) + "-" + hex.EncodeToString(h[:16])
}

// saveReport 写入一份结果，顺带清掉过期的。
func (s *Server) saveReport(key string, v any) error {
	dir := s.reportDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "tmp-*")
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	err = errors.Join(json.NewEncoder(zw).Encode(v), zw.Close(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, key+".json.gz"))
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	c := &s.reports
	c.mu.Lock()
	c.keep(key, v)
	c.mu.Unlock()
	pruneReports(dir)
	return nil
}

// loadReport 取出一份结果；没有、读不出来或者 ok 不认时返回 nil。取出来的内容是共用的，不能改。
func loadReport[T any](s *Server, key string, ok func(*T) bool) *T {
	c := &s.reports
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.mem[key]; o != nil {
		if v, is := o.v.(*T); is {
			o.used = time.Now()
			return v
		}
	}
	f, err := os.Open(filepath.Join(s.reportDir(), key+".json.gz"))
	if err != nil {
		return nil
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil
	}
	v := new(T)
	if json.NewDecoder(zr).Decode(v) != nil || !ok(v) {
		return nil
	}
	c.keep(key, v)
	return v
}

// openReports 返回正在看的、种类是 kind 的结果。
func openReports[T any](s *Server, kind string) map[string]*T {
	s.reports.mu.Lock()
	defer s.reports.mu.Unlock()
	out := map[string]*T{}
	for k, o := range s.reports.mem {
		if v, ok := o.v.(*T); ok && strings.HasPrefix(k, kind+"-") {
			out[k] = v
		}
	}
	return out
}

// keep 把结果留在内存里。调用时持有锁。
func (c *reportStore) keep(key string, v any) {
	if c.mem == nil {
		c.mem = map[string]*openReport{}
	}
	fresh := c.mem[key] == nil
	c.mem[key] = &openReport{v, time.Now()}
	if fresh {
		time.AfterFunc(reportIdle, func() { c.drop(key) })
	}
}

func (c *reportStore) drop(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.mem[key]; o != nil {
		if left := reportIdle - time.Since(o.used); left > 0 {
			time.AfterFunc(left, func() { c.drop(key) })
			return
		}
		delete(c.mem, key)
	}
}

// pruneReports 删掉很久没更新的和多出来的。
func pruneReports(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var infos []fs.FileInfo
	for _, e := range ents {
		if i, err := e.Info(); err == nil && strings.HasSuffix(e.Name(), ".json.gz") {
			infos = append(infos, i)
		}
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].ModTime().After(infos[j].ModTime()) })
	for i, f := range infos {
		if i >= reportFiles || time.Since(f.ModTime()) > reportKeep {
			os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}
