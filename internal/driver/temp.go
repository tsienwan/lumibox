package driver

import (
	"errors"
	"fmt"
	"os"
)

// Temp 是上传前先落盘的临时文件：有的网盘要先知道大小或者哈希。关闭时删除。
// 写的时候看着磁盘：剩得不多了就停下来，不把服务器的盘占满（数据库多半也在上面）。
type Temp struct {
	f       *os.File
	checked int64 // 再写这么多字节之后看一次剩余空间
}

const (
	tempKeep  = 1 << 30  // 至少给别的程序留这么多
	tempCheck = 32 << 20 // 每写这么多看一次
)

var errTempFull = errors.New("服务器放临时文件的磁盘快满了，放不下这个文件")

// NewTemp 建一个临时文件。
func NewTemp() (*Temp, error) {
	f, err := os.CreateTemp("", "lumibox-upload-*")
	if err != nil {
		return nil, fmt.Errorf("创建临时文件失败：%w", err)
	}
	return &Temp{f: f}, nil
}

func (t *Temp) Write(p []byte) (int, error) {
	if t.checked <= 0 {
		if free, ok := diskFree(os.TempDir()); ok && free < tempKeep {
			return 0, errTempFull
		}
		t.checked = tempCheck
	}
	n, err := t.f.Write(p)
	t.checked -= int64(n)
	return n, err
}

// ReadAt 读取一段。
func (t *Temp) ReadAt(p []byte, off int64) (int, error) { return t.f.ReadAt(p, off) }

// Close 关闭并删除。
func (t *Temp) Close() error {
	err := t.f.Close()
	os.Remove(t.f.Name())
	return err
}
