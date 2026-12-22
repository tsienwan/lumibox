package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 升级前的快照：要改数据库结构时，先把整个库原样存一份到数据目录的 snapshots/ 里，再执行迁移。
//
// 新版本改了结构却没能启动成功、又退回旧版本时，旧版本不认识新结构，本来会一直起不来；
// 这时用快照恢复。只在“没启动成功”时自动恢复：新版本一旦启动成功，之后写进去的东西快照里没有，
// 再退回旧版本就要由人来决定，不能悄悄把数据退回去。
const (
	snapshotDir   = "snapshots"
	snapshotKeep  = 3
	pendingFile   = "pending.json"
	snapshotStamp = "20060102-150405"
)

// pending 记着“刚按这份快照升级过结构，还没确认启动成功”。
type pending struct {
	Snapshot string `json:"snapshot"`
	From     int    `json:"from"`
	To       int    `json:"to"`
}

func snapshotsOf(dbPath string) string { return filepath.Join(filepath.Dir(dbPath), snapshotDir) }
func pendingPath(dbPath string) string { return filepath.Join(snapshotsOf(dbPath), pendingFile) }

// ClearPending 在服务启动成功之后调用：这次结构升级算成功，以后不再自动用快照恢复。
func ClearPending(dbPath string) { os.Remove(pendingPath(dbPath)) }

func readPending(dbPath string) (p pending, ok bool) {
	b, err := os.ReadFile(pendingPath(dbPath))
	if err != nil || json.Unmarshal(b, &p) != nil || p.Snapshot != filepath.Base(p.Snapshot) {
		return pending{}, false
	}
	_, err = os.Stat(filepath.Join(snapshotsOf(dbPath), p.Snapshot))
	return p, err == nil
}

// takeSnapshot 在升级结构之前存一份快照并记下“还没确认启动成功”。
// 上一次升级还没确认时（新版本反复重启）保留原来那份：它才是最后一次正常运行时的样子。
func takeSnapshot(db *sql.DB, dbPath string, from, to int) error {
	if _, ok := readPending(dbPath); ok {
		return nil
	}
	dir := snapshotsOf(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("schema-%d-%s.db", from, time.Now().UTC().Format(snapshotStamp))
	tmp := filepath.Join(dir, name+".tmp")
	os.Remove(tmp)
	if _, err := db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := syncFile(tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		os.Remove(tmp)
		return err
	}
	b, _ := json.Marshal(pending{Snapshot: name, From: from, To: to})
	if err := os.WriteFile(pendingPath(dbPath), b, 0o600); err != nil {
		return err
	}
	prune(dir)
	return nil
}

// syncFile 收紧权限并落盘：VACUUM INTO 不保证写完就在盘上。
func syncFile(p string) error {
	os.Chmod(p, 0o600)
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// snapshotTime 从文件名里取时间，用来排新旧；不是快照文件时返回空。
func snapshotTime(name string) string {
	rest, ok := strings.CutPrefix(name, "schema-")
	if !ok || !strings.HasSuffix(rest, ".db") {
		return ""
	}
	v, stamp, ok := strings.Cut(strings.TrimSuffix(rest, ".db"), "-")
	if _, err := strconv.Atoi(v); !ok || err != nil {
		return ""
	}
	return stamp
}

// prune 只留最近几份快照。
func prune(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range ents {
		if snapshotTime(e.Name()) != "" {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return snapshotTime(names[i]) > snapshotTime(names[j]) })
	for _, n := range names[min(snapshotKeep, len(names)):] {
		os.Remove(filepath.Join(dir, n))
	}
}

// recoverSnapshot 在数据库结构比程序新时调用（db 已经关闭）：上一个版本升级了结构却没启动成功时，
// 换回升级前的快照，原来的库改名留着。没有这样的快照就返回原因，不动数据库。
func recoverSnapshot(dbPath string, have int) error {
	newer := fmt.Errorf("数据库结构版本是 %d，比这个程序认识的 %d 新，请升级程序", have, len(migrations))
	p, ok := readPending(dbPath)
	if !ok || p.From > len(migrations) {
		if ents, _ := filepath.Glob(filepath.Join(snapshotsOf(dbPath), "schema-*.db")); len(ents) > 0 {
			return fmt.Errorf("%w；要退回旧版本，可以用 %s 里升级前的快照（之后的改动会丢）", newer, snapshotsOf(dbPath))
		}
		return newer
	}
	stamp := time.Now().UTC().Format(snapshotStamp)
	aside := dbPath + ".failed-" + stamp
	// 先把快照完整地复制到旁边，再替换：任何一步断电，数据库文件都在。
	tmp := dbPath + ".recover"
	if err := copyFile(filepath.Join(snapshotsOf(dbPath), p.Snapshot), tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%w；用升级前的快照恢复失败：%v", newer, err)
	}
	// 没合并进库的日志属于原来的库，留在原处会被套到恢复出来的库上。
	for _, s := range []string{"-wal", "-shm"} {
		if err := os.Rename(dbPath+s, aside+s); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w；用升级前的快照恢复失败：%v", newer, err)
		}
	}
	if err := os.Link(dbPath, aside); err != nil {
		if err := copyFile(dbPath, aside); err != nil { // 有的文件系统不支持硬链接
			return fmt.Errorf("%w；用升级前的快照恢复失败：%v", newer, err)
		}
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		return fmt.Errorf("%w；用升级前的快照恢复失败：%v", newer, err)
	}
	ClearPending(dbPath)
	slog.Warn("上一个版本升级了数据库结构但没有启动成功，已换回升级前的快照", "snapshot", p.Snapshot, "moved_to", filepath.Base(aside))
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
