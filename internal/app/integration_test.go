package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/store"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// env 是一套真实组装的服务：两个本地存储、一个加密层。
type env struct {
	t     *testing.T
	ctx   context.Context
	dir   string
	db    *sql.DB
	fs    *vfs.Manager
	auth  *auth.Service
	acc   *access.Engine
	tasks *task.Manager
	sec   *secrets.Store
	admin *auth.User
	xfer  *transfer.Service
	idx   *search.Index
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ro, err := store.OpenRead(dbPath(filepath.Join(dir, "data")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	key, path, auto, err := secrets.LoadOrCreateKey("", filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	sec, _ := secrets.New(db, key, path, auto)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	e := &env{t: t, ctx: ctx, dir: dir, db: db, sec: sec}
	e.fs = vfs.New(db, sec, log)
	// 先停后台任务，再释放驱动持有的目录句柄，否则 Windows 不能回收测试临时目录。
	t.Cleanup(e.fs.Close)
	t.Cleanup(cancel)
	e.auth = auth.New(db)
	e.auth.SetSecrets(sec)
	e.acc, _ = access.New(db)
	e.admin, err = e.auth.CreateUser("admin", "password1", auth.RoleAdmin, "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"a", "b", "vault"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	e.storage("/甲", "local", map[string]any{"root": filepath.Join(dir, "a")})
	e.storage("/乙", "local", map[string]any{"root": filepath.Join(dir, "b")})
	e.storage("/密文", "local", map[string]any{"root": filepath.Join(dir, "vault")})
	e.storage("/私密", "crypt", map[string]any{"remote": "/密文", "password": "correct horse", "salt": "battery", "filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32"})
	e.tasks = task.New(ctx, db, log)
	e.xfer = &transfer.Service{FS: e.fs, Access: e.acc, Users: e.auth}
	e.xfer.Register(e.tasks, 2)
	e.xfer.RegisterDecompress(e.tasks, 1)
	e.idx = search.New(db, ro, e.fs)
	e.idx.Register(e.tasks)
	return e
}

func (e *env) storage(mount, drv string, cfg map[string]any) {
	v, err := e.fs.CreateStorage(e.ctx, vfs.StorageInput{MountPath: mount, Driver: drv, Config: cfg, CacheTTL: 0})
	if err != nil || v.Status != vfs.StatusOK {
		e.t.Fatalf("添加存储 %s 失败：%v %s", mount, err, v.Error)
	}
}

func (e *env) put(dir, name, content string) {
	if _, err := e.fs.Put(e.ctx, dir, driver.Upload{Name: name, Size: int64(len(content)), Reader: strings.NewReader(content)}); err != nil {
		e.t.Fatalf("上传 %s/%s 失败：%v", dir, name, err)
	}
}

func (e *env) read(p string) string {
	rc, _, _, err := e.fs.OpenReader(e.ctx, p)
	if err != nil {
		e.t.Fatalf("读取 %s 失败：%v", p, err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func (e *env) wait(id int64) *task.Task {
	for i := 0; i < 200; i++ {
		t, _ := e.tasks.Get(id)
		if t != nil && (t.State == task.Succeeded || t.State == task.Failed || t.State == task.Canceled) {
			return t
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatal("任务没有结束")
	return nil
}

func TestCryptLayerRoundTrip(t *testing.T) {
	e := newEnv(t)
	big := strings.Repeat("0123456789abcdef", 10000) // 跨多个 64 KiB 块
	e.fs.Mkdir(e.ctx, "/私密", "相册")
	e.put("/私密/相册", "日记.txt", "只有我能看")
	e.put("/私密", "大文件.bin", big)
	if got := e.read("/私密/相册/日记.txt"); got != "只有我能看" {
		t.Fatalf("解密后的内容不对：%q", got)
	}
	if got := e.read("/私密/大文件.bin"); got != big {
		t.Fatal("大文件解密后不一致")
	}
	// 按范围读取（拖动进度条）。
	rr, size, done, err := e.fs.RangeReaderFor(e.ctx, "/私密/大文件.bin")
	if err != nil || size != int64(len(big)) {
		t.Fatalf("取范围读取器失败：%v %d", err, size)
	}
	rc, _ := rr.ReadRange(e.ctx, 65530, 20)
	b, _ := io.ReadAll(rc)
	rc.Close()
	done()
	if string(b) != big[65530:65550] {
		t.Fatalf("跨块的范围读取不对：%q", b)
	}
	// 底层只能看到密文：名字不是明文，内容不含明文。
	items, _ := e.fs.List(e.ctx, "/密文", true)
	for _, it := range items {
		if strings.Contains(it.Name, "相册") || strings.Contains(it.Name, "大文件") {
			t.Fatalf("底层存储里出现了明文名字：%s", it.Name)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, "vault", findFile(t, filepath.Join(e.dir, "vault"))))
	if bytes.Contains(raw, []byte("只有我能看")) || bytes.Contains(raw, []byte("0123456789abcdef")) {
		t.Fatal("底层存储里出现了明文内容")
	}
	// 列表显示明文名字和明文大小。
	items, _ = e.fs.List(e.ctx, "/私密", true)
	found := map[string]int64{}
	for _, it := range items {
		found[it.Name] = it.Size
	}
	if _, ok := found["相册"]; !ok || found["大文件.bin"] != int64(len(big)) {
		t.Fatalf("加密层列表不对：%v", found)
	}
	if _, err := e.fs.Rename(e.ctx, "/私密/相册", "照片"); err != nil {
		t.Fatal(err)
	}
	if got := e.read("/私密/照片/日记.txt"); got != "只有我能看" {
		t.Fatal("改名后读取失败")
	}
	if err := e.fs.Remove(e.ctx, "/私密/照片"); err != nil {
		t.Fatal(err)
	}
}

func findFile(t *testing.T, dir string) string {
	var out string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Size() > 100000 {
			out, _ = filepath.Rel(dir, p)
		}
		return nil
	})
	if out == "" {
		t.Fatal("底层存储里找不到密文文件")
	}
	return out
}

func TestCrossStorageCopyMoveTask(t *testing.T) {
	e := newEnv(t)
	e.fs.Mkdir(e.ctx, "/甲", "项目")
	e.fs.Mkdir(e.ctx, "/甲/项目", "子目录")
	e.put("/甲/项目", "a.txt", "AAA")
	e.put("/甲/项目/子目录", "b.txt", "BBBB")
	// 跨存储复制
	id, _ := e.tasks.Submit(transfer.KindCopy, e.admin.ID, "复制", transfer.CopyParams{V: 1, Src: []string{"/甲/项目"}, Dst: "/乙", Conflict: "skip"})
	if tk := e.wait(id); tk.State != task.Succeeded || tk.DoneItems != 4 {
		t.Fatalf("复制任务没成功：%+v", tk)
	}
	if e.read("/乙/项目/子目录/b.txt") != "BBBB" {
		t.Fatal("复制后的内容不对")
	}
	// 跨存储复制到加密层，再移动回来。
	id, _ = e.tasks.Submit(transfer.KindMove, e.admin.ID, "移动", transfer.CopyParams{V: 1, Src: []string{"/乙/项目"}, Dst: "/私密", Conflict: "skip"})
	if tk := e.wait(id); tk.State != task.Succeeded {
		t.Fatalf("移动任务没成功：%+v", tk)
	}
	if e.read("/私密/项目/a.txt") != "AAA" {
		t.Fatal("移动到加密层后内容不对")
	}
	if _, err := e.fs.Stat(e.ctx, "/乙/项目"); err == nil {
		t.Fatal("跨存储移动后源应该被删除")
	}
	// 冲突策略：重命名
	e.put("/乙", "a.txt", "old")
	id, _ = e.tasks.Submit(transfer.KindCopy, e.admin.ID, "复制", transfer.CopyParams{V: 1, Src: []string{"/甲/项目/a.txt"}, Dst: "/乙", Conflict: "rename"})
	e.wait(id)
	if e.read("/乙/a.txt") != "old" || e.read("/乙/a (1).txt") != "AAA" {
		t.Fatal("冲突时应该另起名字")
	}
	// 跨存储移动单个文件。
	e.put("/甲", "单.txt", "ONE")
	id, _ = e.tasks.Submit(transfer.KindMove, e.admin.ID, "移动", transfer.CopyParams{V: 1, Src: []string{"/甲/单.txt"}, Dst: "/乙", Conflict: "skip"})
	if tk := e.wait(id); tk.State != task.Succeeded || e.read("/乙/单.txt") != "ONE" {
		t.Fatalf("跨存储移动单个文件失败：%+v", tk)
	}
	if _, err := e.fs.Stat(e.ctx, "/甲/单.txt"); err == nil {
		t.Fatal("移动单个文件后源应该被删除")
	}
	// 跨存储移动时因同名跳过的文件必须留在原处，不能随源目录一起删掉。
	e.fs.Mkdir(e.ctx, "/甲", "冲突")
	e.put("/甲/冲突", "x.txt", "NEW")
	e.put("/甲/冲突", "y.txt", "Y")
	e.fs.Mkdir(e.ctx, "/乙", "冲突")
	e.put("/乙/冲突", "x.txt", "EXISTING")
	id, _ = e.tasks.Submit(transfer.KindMove, e.admin.ID, "移动", transfer.CopyParams{V: 1, Src: []string{"/甲/冲突"}, Dst: "/乙", Conflict: "skip"})
	tk := e.wait(id)
	if e.read("/乙/冲突/x.txt") != "EXISTING" || e.read("/乙/冲突/y.txt") != "Y" {
		t.Fatalf("跳过时目标内容不对：%+v", tk)
	}
	if e.read("/甲/冲突/x.txt") != "NEW" {
		t.Fatal("因同名跳过的文件被删掉了")
	}
	if _, err := e.fs.Stat(e.ctx, "/甲/冲突/y.txt"); err == nil {
		t.Fatal("已经移过去的文件应该从源里删除")
	}
	if len(tk.Failures) == 0 {
		t.Fatalf("有文件留在原处时任务应该说明：%+v", tk)
	}
	// 没有权限的用户提交的任务会失败。
	bob, _ := e.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	id, _ = e.tasks.Submit(transfer.KindCopy, bob.ID, "复制", transfer.CopyParams{V: 1, Src: []string{"/甲/项目"}, Dst: "/乙", Conflict: "skip"})
	if tk := e.wait(id); tk.State != task.Failed {
		t.Fatalf("没有权限的任务应该失败：%+v", tk)
	}
}

func TestBatchRenameAndSearch(t *testing.T) {
	e := newEnv(t)
	for i := 1; i <= 3; i++ {
		e.put("/甲", fmt.Sprintf("IMG_%d.jpg", i), "x")
	}
	pairs := []transfer.Rename{{From: "IMG_1.jpg", To: "海边-01.jpg"}, {From: "IMG_2.jpg", To: "海边-02.jpg"}, {From: "IMG_3.jpg", To: "海边-03.jpg"}}
	id, _ := e.tasks.Submit(transfer.KindRename, e.admin.ID, "批量重命名", transfer.RenameParams{V: 1, Dir: "/甲", Pairs: pairs})
	if tk := e.wait(id); tk.State != task.Succeeded {
		t.Fatalf("批量重命名失败：%+v", tk)
	}
	id, _ = e.tasks.Submit(search.KindIndex, e.admin.ID, "索引", search.IndexParams{V: 1})
	if tk := e.wait(id); tk.State != task.Succeeded {
		t.Fatalf("建索引失败：%+v", tk)
	}
	hits, err := e.idx.Search(e.ctx, "海边", "/", 50, func(string) bool { return true })
	if err != nil || len(hits) != 3 {
		t.Fatalf("中文两个字的搜索应该找到 3 个：%v %v", hits, err)
	}
	hits, _ = e.idx.Search(e.ctx, "海边-02", "/", 50, func(string) bool { return true })
	if len(hits) != 1 || hits[0].Path != "/甲/海边-02.jpg" {
		t.Fatalf("全文搜索结果不对：%v", hits)
	}
	hits, _ = e.idx.Search(e.ctx, "海边", "/乙", 50, func(string) bool { return true })
	if len(hits) != 0 {
		t.Fatal("搜索范围没有生效")
	}
}

func TestBackupRoundTrip(t *testing.T) {
	e := newEnv(t)
	e.sec.Put("storage/99/token", []byte("秘密的令牌"))
	var buf bytes.Buffer
	db, _ := OpenDB(filepath.Join(e.dir, "data"))
	defer db.Close()
	if err := backup.Write(&buf, db, e.sec, "backup-passphrase-for-test", "test", e.dir); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("秘密的令牌")) {
		t.Fatal("备份里不应该有明文凭据")
	}
	target := filepath.Join(e.dir, "restore-target")
	if _, err := backup.Stage(bytes.NewReader(buf.Bytes()), int64(buf.Len()), "错误的口令", target); err == nil {
		t.Fatal("错误的口令应该被拒绝")
	}
	if _, err := backup.Stage(bytes.NewReader(buf.Bytes()), int64(buf.Len()), "backup-passphrase-for-test", target); err != nil {
		t.Fatal(err)
	}
	raw, err := backup.ApplyDB(target)
	if err != nil || raw == nil {
		t.Fatalf("应用还原失败：%v", err)
	}
	db2, err := OpenDB(target)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	key, p, auto, _ := secrets.LoadOrCreateKey("", target) // 新机器、新主密钥
	sec2, _ := secrets.New(db2, key, p, auto)
	if err := backup.ApplySecrets(target, raw, sec2); err != nil {
		t.Fatal(err)
	}
	v, err := sec2.Get("storage/99/token")
	if err != nil || string(v) != "秘密的令牌" {
		t.Fatalf("还原后的凭据不对：%v", err)
	}
	var n int
	db2.QueryRow(`SELECT COUNT(*) FROM storages`).Scan(&n)
	if n != 4 {
		t.Fatalf("还原后的存储数量不对：%d", n)
	}
	var cfg string
	db2.QueryRow(`SELECT config FROM storages WHERE mount_path = '/私密'`).Scan(&cfg)
	var m map[string]any
	json.Unmarshal([]byte(cfg), &m)
	if m["password"] != "ref:storage/4/password" {
		t.Fatalf("配置里应该只有凭据引用：%v", m["password"])
	}
}

// 存储的自定义图标：只收合法写法，保存后出现在管理页和根目录的挂载点上，清空后回到按类型显示。
func TestStorageIcon(t *testing.T) {
	e := newEnv(t)
	all, err := e.fs.ListStorages()
	if err != nil {
		t.Fatal(err)
	}
	var st vfs.StorageView
	for _, s := range all {
		if s.MountPath == "/甲" {
			st = s
		}
	}
	in := vfs.StorageInput{MountPath: st.MountPath, Config: st.Config, Remark: st.Remark, Order: st.Order}
	for _, bad := range []string{"Photo", "../x", "a/b/c", "photo/Green", "<svg>", strings.Repeat("a", 40)} {
		in.Icon = bad
		if _, err := e.fs.UpdateStorage(e.ctx, st.ID, in); err == nil {
			t.Fatalf("图标 %q 应该被拒绝", bad)
		}
	}
	in.Icon = "photo/green"
	v, err := e.fs.UpdateStorage(e.ctx, st.ID, in)
	if err != nil || v.Icon != "photo/green" {
		t.Fatalf("保存图标：%v %q", err, v.Icon)
	}
	items, err := e.fs.List(e.ctx, "/", false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range items {
		if it.Name == "甲" {
			found = it.Icon == "photo/green"
		}
	}
	if !found {
		t.Fatal("根目录里的挂载点没有带上图标")
	}
	in.Icon = ""
	if v, err = e.fs.UpdateStorage(e.ctx, st.ID, in); err != nil || v.Icon != "" {
		t.Fatalf("清空图标：%v %q", err, v.Icon)
	}
}

// 加密存储新建时盐留空会自动生成随机盐；编辑时留空保持原样，不能把已有数据的盐换掉。
func TestCryptSaltGenerated(t *testing.T) {
	e := newEnv(t)
	cfg := map[string]any{"remote": "/甲", "password": "correct horse", "filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32"}
	v, err := e.fs.CreateStorage(e.ctx, vfs.StorageInput{MountPath: "/保险箱", Driver: "crypt", Config: cfg})
	if err != nil || v.Status != vfs.StatusOK {
		t.Fatalf("添加加密存储：%v %s", err, v.Error)
	}
	name := fmt.Sprintf("storage/%d/salt", v.ID)
	salt, err := e.sec.Get(name)
	if err != nil || len(salt) < 20 {
		t.Fatalf("应该生成随机盐：%v %q", err, salt)
	}
	v2, err := e.fs.CreateStorage(e.ctx, vfs.StorageInput{MountPath: "/保险箱二", Driver: "crypt", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if salt2, _ := e.sec.Get(fmt.Sprintf("storage/%d/salt", v2.ID)); string(salt2) == string(salt) {
		t.Fatal("每个存储的盐应该不一样")
	}
	e.put("/保险箱", "a.txt", "机密")
	if _, err := e.fs.UpdateStorage(e.ctx, v.ID, vfs.StorageInput{MountPath: "/保险箱", Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if again, _ := e.sec.Get(name); string(again) != string(salt) {
		t.Fatal("编辑时盐不该变")
	}
	if got := e.read("/保险箱/a.txt"); got != "机密" {
		t.Fatalf("编辑后应该还能解密：%q", got)
	}
}
