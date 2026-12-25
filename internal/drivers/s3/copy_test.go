package s3

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/s3/s3test"
)

// open 连上测试服务，并把分段的大小调小：超过 once 字节的分段复制，每段 part 字节。
func open(t *testing.T, srv *s3test.Server, once, part int64) *S3 {
	t.Helper()
	o, p, r := copyOnce, copyPart, minio.MaxRetry
	copyOnce, copyPart, minio.MaxRetry = once, part, 1
	t.Cleanup(func() { copyOnce, copyPart, minio.MaxRetry = o, p, r })
	s := &S3{}
	if err := s.Init(context.Background(), mapEnv{"endpoint": srv.URL, "region": "us-east-1", "bucket": "files", "access_key": "AK", "secret_key": "SK", "path_style": true}); err != nil {
		t.Fatal(err)
	}
	return s
}

func ref(p string) driver.Ref { return driver.Ref{Path: p} }

func wantKeys(t *testing.T, srv *s3test.Server, want string) {
	t.Helper()
	if got := srv.Keys(); got != want {
		t.Fatalf("存储桶里应该是\n%s\n实际是\n%s", want, got)
	}
	if n := srv.Uploads(); n != 0 {
		t.Fatalf("留下了 %d 个没做完的分段上传", n)
	}
}

const big = "0123456789abcdefghijklmnopqrstuvwxyz" // 36 字节

func TestLargeObjectCopiedInParts(t *testing.T) {
	ctx, srv := context.Background(), s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.MaxCopy = 20 // 和真的服务一样：太大的不能一次复制
	if _, err := s.client.PutObject(ctx, "files", "群星渡口.mkv", strings.NewReader(big), int64(len(big)),
		minio.PutObjectOptions{ContentType: "video/x-matroska", UserMetadata: map[string]string{"From": "x"}}); err != nil {
		t.Fatal(err)
	}
	if e, err := s.Rename(ctx, ref("/群星渡口.mkv"), "灯塔 (2021).mkv"); err != nil || e.Name != "灯塔 (2021).mkv" || e.Size != 36 {
		t.Fatalf("改名没成功：%+v %v", e, err)
	}
	wantKeys(t, srv, "灯塔 (2021).mkv")
	o, _ := srv.Get("灯塔 (2021).mkv")
	if string(o.Body) != big || o.Type != "video/x-matroska" || o.Meta.Get("X-Amz-Meta-From") != "x" {
		t.Fatalf("内容、类型或附加信息不对：%+v", o)
	}
	if n := srv.Calls("UploadPartCopy"); n != 4 || srv.Calls("GetObject") != 0 {
		t.Fatalf("应该分 4 段在服务端复制：%d 段，下载 %d 次", n, srv.Calls("GetObject"))
	}
	s.Mkdir(ctx, ref("/"), "电影")
	if _, err := s.Copy(ctx, ref("/灯塔 (2021).mkv"), ref("/电影")); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, srv, "灯塔 (2021).mkv 电影/ 电影/灯塔 (2021).mkv")
	if _, err := s.Move(ctx, ref("/灯塔 (2021).mkv"), ref("/电影")); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("目标已经有了，不能覆盖：%v", err)
	}
	// 不超过上限的还是一次复制完。
	srv.Set("小.txt", strings.Repeat("a", 20))
	if _, err := s.Rename(ctx, ref("/小.txt"), "短.txt"); err != nil || srv.Calls("CopyObject") != 1 {
		t.Fatalf("20 字节应该一次复制：%v", err)
	}
}

// 分段复制中途失败：旧的还在，新的没有，也不留下没做完的上传；再来一次就能成。
func TestPartCopyFailureLeavesNothing(t *testing.T) {
	ctx := context.Background()
	for _, op := range []string{"UploadPartCopy", "CompleteMultipartUpload"} {
		srv := s3test.New(t)
		s := open(t, srv, 20, 10)
		srv.Set("旧/a.mkv", big)
		srv.Set("旧/b.mkv", big)
		n := 0
		srv.Fail = func(o, key string) string {
			if o == op && strings.HasSuffix(key, "b.mkv") {
				if n++; n == 1 {
					return "AccessDenied"
				}
			}
			return ""
		}
		_, err := s.Rename(ctx, ref("/旧"), "新")
		if err == nil || !strings.Contains(err.Error(), "AccessDenied") || errors.Is(err, driver.ErrPartial) {
			t.Fatalf("%s：应该报错，而且已经收拾干净：%v", op, err)
		}
		wantKeys(t, srv, "旧/a.mkv 旧/b.mkv")
		if _, err := s.Rename(ctx, ref("/旧"), "新"); err != nil {
			t.Fatalf("%s：再试一次应该能成：%v", op, err)
		}
		wantKeys(t, srv, "新/a.mkv 新/b.mkv")
	}
}

// 合并其实做成了、回话时断了：算成功，不会报错又留下两份。
func TestCompleteReplyLost(t *testing.T) {
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("a.mkv", big)
	srv.After = func(op, _ string) bool { return op == "CompleteMultipartUpload" }
	if _, err := s.Rename(context.Background(), ref("/a.mkv"), "b.mkv"); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, srv, "b.mkv")
}

// 复制期间源文件被换掉：不能拼出一个一半新一半旧的，也不能删掉新存进来的。
func TestSourceChangedWhileCopying(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("a.mkv", big)
	once := false
	srv.After = func(op, _ string) bool {
		if op == "UploadPartCopy" && !once {
			once = true
			srv.Set("a.mkv", strings.ToUpper(big))
		}
		return false
	}
	if _, err := s.Rename(ctx, ref("/a.mkv"), "b.mkv"); !errors.Is(err, errChanged) {
		t.Fatalf("应该说源文件被改过：%v", err)
	}
	wantKeys(t, srv, "a.mkv")

	// 目录：搬的时候又存进来一个，不能跟着旧的一起删掉。
	srv = s3test.New(t)
	s = open(t, srv, 20, 10)
	srv.Set("旧/a.txt", "a")
	srv.After = func(op, _ string) bool {
		if op == "CopyObject" {
			srv.Set("旧/后来的.txt", "x")
		}
		return false
	}
	if _, err := s.Rename(ctx, ref("/旧"), "新"); !errors.Is(err, errAdded) || !errors.Is(err, driver.ErrPartial) {
		t.Fatalf("应该说明旧文件夹里还有东西：%v", err)
	}
	wantKeys(t, srv, "新/a.txt 旧/后来的.txt")
}

// 取消：已经复制过去的撤掉。
func TestCancelTakesCopiesBack(t *testing.T) {
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("旧/", "")
	srv.Set("旧/a.txt", "a")
	srv.Set("旧/b.txt", "b")
	ctx, cancel := context.WithCancel(context.Background())
	srv.After = func(op, key string) bool {
		if op == "CopyObject" && key == "新/b.txt" {
			cancel()
			return true
		}
		return false
	}
	if _, err := s.Rename(ctx, ref("/旧"), "新"); err == nil {
		t.Fatal("取消了应该返回错误")
	}
	wantKeys(t, srv, "旧/ 旧/a.txt 旧/b.txt")
}

// 新的已经齐了、旧的删不掉：不往回撤，两边都不丢，错误里说清楚。
func TestDeleteFailureKeepsNew(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("旧/a.txt", "a")
	srv.Set("b.txt", "b")
	srv.Fail = func(op, key string) string {
		if op == "DeleteObjects" || op == "DeleteObject" && key == "b.txt" {
			return "AccessDenied"
		}
		return ""
	}
	if _, err := s.Rename(ctx, ref("/旧"), "新"); !errors.Is(err, driver.ErrPartial) || !strings.Contains(err.Error(), "旧的可以删掉") {
		t.Fatalf("应该说明新的齐了、旧的没删掉：%v", err)
	}
	wantKeys(t, srv, "b.txt 新/a.txt 旧/a.txt")
	// 单个文件：旧的删不掉就把新的撤掉，和没动过一样。
	if _, err := s.Rename(ctx, ref("/b.txt"), "c.txt"); err == nil || errors.Is(err, driver.ErrPartial) {
		t.Fatalf("应该报错，而且已经收拾干净：%v", err)
	}
	wantKeys(t, srv, "b.txt 新/a.txt 旧/a.txt")
}

// 重启时目标已经有一份副本。核对过程中任一边发生变化，或删除源失败，都不能撤掉它。
func TestResumePreservesExistingCopy(t *testing.T) {
	for _, c := range []struct {
		name, change, source, target string
	}{
		{"源被替换", "a", "乙", "甲"},
		{"目标被替换", "b", "甲", "乙"},
		{"删除源失败", "", "甲", "甲"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := s3test.New(t)
			s := open(t, srv, 20, 10)
			srv.Set("a", "甲")
			srv.Set("b", "甲")
			srv.After = func(op, key string) bool {
				if c.change != "" && op == "HeadObject" && key == "b" {
					srv.Set(c.change, "乙")
				}
				return false
			}
			srv.Fail = func(op, key string) string {
				if c.change == "" && op == "DeleteObject" && key == "a" {
					return "AccessDenied"
				}
				return ""
			}
			err := s.relocateFile(t.Context(), "a", "b", relocation{resume: true, move: true})
			if !errors.Is(err, driver.ErrPartial) {
				t.Fatalf("应该报告只做了一部分：%v", err)
			}
			wantKeys(t, srv, "a b")
			a, _ := srv.Get("a")
			b, _ := srv.Get("b")
			if string(a.Body) != c.source || string(b.Body) != c.target || srv.Calls("CopyObject") != 0 {
				t.Fatalf("不应改动已有内容，得到 %q 和 %q", a.Body, b.Body)
			}
		})
	}
}

// 文件夹连同里面的一起改：每个文件只复制一次。
func TestRenameInsideCopiesOnce(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	for _, k := range []string{"剧/旧/", "剧/旧/poster.jpg", "剧/旧/S1/", "剧/旧/S1/旧 01.mkv", "剧/旧/S1/旧 02.mkv"} {
		srv.Set(k, strings.TrimSuffix("x", k[len(k)-1:]))
	}
	inside := map[string]string{"S1": "Season 01", "S1/旧 01.mkv": "新 S01E01.mkv", "S1/旧 02.mkv": "新 S01E02.mkv"}
	if _, err := s.CopyRename(ctx, ref("/剧/旧"), "新 (2020)", inside, false); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, srv, "剧/新 (2020)/ 剧/新 (2020)/Season 01/ 剧/新 (2020)/Season 01/新 S01E01.mkv 剧/新 (2020)/Season 01/新 S01E02.mkv 剧/新 (2020)/poster.jpg")
	if n := srv.Calls("CopyObject"); n != 3 {
		t.Fatalf("3 个文件应该只复制 3 次，实际 %d 次", n)
	}
	// 两个改成同一个名字：不动手，不然会丢一个。
	srv.Set("重/a", "a")
	srv.Set("重/b", "b")
	if _, err := s.CopyRename(ctx, ref("/重"), "重2", map[string]string{"a": "b"}, false); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名应该拒绝：%v", err)
	}
	if o, _ := srv.Get("重/b"); string(o.Body) != "b" {
		t.Fatal("重名时动了文件")
	}
}

// 程序被强行结束之后接着做：不管断在复制还是删除，最后都只剩新的一份。
func TestResume(t *testing.T) {
	ctx := context.Background()
	for name, have := range map[string][]string{
		"还没开始":   {"旧/a", "旧/b", "旧/c"},
		"断在复制":   {"旧/a", "旧/b", "旧/c", "新/a2"},
		"复制完没删":  {"旧/a", "旧/b", "旧/c", "新/a2", "新/b", "新/c"},
		"断在删除":   {"旧/c", "新/a2", "新/b", "新/c"},
		"其实已经做完": {"新/a2", "新/b", "新/c"},
	} {
		srv := s3test.New(t)
		s := open(t, srv, 20, 10)
		for _, k := range have {
			srv.Set(k, strings.Repeat(strings.TrimSuffix(k[strings.Index(k, "/")+1:], "2"), 30))
		}
		if name == "断在复制" { // 还有一个没做完的分段上传
			if _, err := (minio.Core{Client: s.client}).NewMultipartUpload(ctx, "files", "新/b", minio.PutObjectOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.CopyRename(ctx, ref("/旧"), "新", map[string]string{"a": "a2"}, true); err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		wantKeys(t, srv, "新/a2 新/b 新/c")
		if o, _ := srv.Get("新/a2"); string(o.Body) != strings.Repeat("a", 30) {
			t.Fatalf("%s：内容不对", name)
		}
	}
	// 新位置上有不一样的东西：不覆盖。
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("旧/a", "a")
	srv.Set("新/a", "别人的")
	if _, err := s.CopyRename(ctx, ref("/旧"), "新", nil, true); !errors.Is(err, errInUse) {
		t.Fatalf("不一样的不能当成自己复制过去的：%v", err)
	}
	wantKeys(t, srv, "新/a 旧/a")
	// 接着做时又失败、而旧的已经删了一部分：新位置上的不能撤掉，那是唯一的一份。
	srv = s3test.New(t)
	s = open(t, srv, 20, 10)
	srv.Set("旧/b", "b")
	srv.Set("新/a", "a")
	srv.Fail = func(op, _ string) string {
		if op == "CopyObject" {
			return "AccessDenied"
		}
		return ""
	}
	if _, err := s.CopyRename(ctx, ref("/旧"), "新", nil, true); !errors.Is(err, driver.ErrPartial) {
		t.Fatalf("应该注明做了一半：%v", err)
	}
	wantKeys(t, srv, "新/a 旧/b")
}

// 目录和同名文件是两个不同的键。不能把新位置上的文件当成目录，往它下面搬完后删掉原目录。
func TestResumeObjectKindConflict(t *testing.T) {
	for _, keys := range [][]string{{"旧/a", "新"}, {"旧", "新/a"}, {"新"}} {
		srv := s3test.New(t)
		s := open(t, srv, 20, 10)
		for _, k := range keys {
			srv.Set(k, "内容")
		}
		before := srv.Keys()
		var inside map[string]string
		if len(keys) == 1 {
			inside = map[string]string{"a": "b"}
		}
		if _, err := s.CopyRename(t.Context(), ref("/旧"), "新", inside, true); !errors.Is(err, errInUse) {
			t.Fatalf("文件和目录不能混用，存储桶里有 %v，得到 %v", keys, err)
		}
		wantKeys(t, srv, before)
	}
}

// 续做目录改名，复制第二个文件时有人换掉了第一个文件的副本，不能因为大小没变就删掉原件。
func TestResumeDirectoryTargetReplaced(t *testing.T) {
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("旧/a", "甲")
	srv.Set("新/a", "甲")
	srv.Set("旧/b", "乙")
	srv.After = func(op, key string) bool {
		if op == "CopyObject" && key == "新/b" {
			srv.Set("新/a", "丙")
		}
		return false
	}
	_, err := s.CopyRename(t.Context(), ref("/旧"), "新", nil, true)
	if !errors.Is(err, driver.ErrPartial) || !errors.Is(err, errInUse) {
		t.Fatalf("目标变了应该停下，保留两边：%v", err)
	}
	wantKeys(t, srv, "新/a 新/b 旧/a 旧/b")
	old, _ := srv.Get("旧/a")
	now, _ := srv.Get("新/a")
	if string(old.Body) != "甲" || string(now.Body) != "丙" {
		t.Fatalf("不能改动两边的内容：%q %q", old.Body, now.Body)
	}
}

// 目录和单个文件都要核对 ETag。目标与源同样大小不代表是同一份，不能删掉任一边。
func TestResumeEqualSizeConflict(t *testing.T) {
	for _, folder := range []bool{false, true} {
		srv := s3test.New(t)
		s := open(t, srv, 20, 10)
		from, to := "旧", "新"
		if folder {
			srv.Set("旧/a", "同")
			srv.Set("新/a", "同")
			from, to = "旧/b", "新/b"
		}
		srv.Set(from, "甲")
		srv.Set(to, "乙")
		if _, err := s.CopyRename(t.Context(), ref("/旧"), "新", nil, true); !errors.Is(err, errInUse) {
			t.Fatalf("同名同大小、内容不同时必须停下：%v", err)
		}
		x, _ := srv.Get(from)
		y, _ := srv.Get(to)
		if string(x.Body) != "甲" || string(y.Body) != "乙" {
			t.Fatalf("两边都应保留，读到 %q 和 %q", x.Body, y.Body)
		}
		if folder {
			wantKeys(t, srv, "新/a 新/b 旧/a 旧/b")
		}
	}
}

func TestMoveIntoItself(t *testing.T) {
	srv := s3test.New(t)
	s := open(t, srv, 20, 10)
	srv.Set("a/x", "x")
	srv.Set("a/b/y", "y")
	for _, to := range []string{"/a", "/a/b"} {
		if _, err := s.Move(context.Background(), ref("/a"), ref(to)); err == nil {
			t.Fatalf("搬到自己里面 %s 应该拒绝", to)
		}
	}
	wantKeys(t, srv, "a/b/y a/x")
}

// 对着真的 S3 服务再走一遍（例如本机的 MinIO）。没给地址就跳过；存储桶要先建好，测试只动 s3-copy-test 这个目录。
func TestRealServer(t *testing.T) {
	addr := os.Getenv("LUMIBOX_TEST_S3")
	if addr == "" {
		t.Skip("没有设置 LUMIBOX_TEST_S3")
	}
	ctx := context.Background()
	o, p := copyOnce, copyPart
	copyOnce, copyPart = 6<<20, 5<<20
	defer func() { copyOnce, copyPart = o, p }()
	s := &S3{}
	if err := s.Init(ctx, mapEnv{"endpoint": addr, "region": "us-east-1", "bucket": cmp.Or(os.Getenv("LUMIBOX_TEST_S3_BUCKET"), "files"), "prefix": "s3-copy-test",
		"access_key": os.Getenv("LUMIBOX_TEST_S3_KEY"), "secret_key": os.Getenv("LUMIBOX_TEST_S3_SECRET"), "path_style": true}); err != nil {
		t.Fatal(err)
	}
	defer s.removePrefix(ctx, s.prefix)
	keys := func() string {
		objs, err := s.list(ctx, s.prefix)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, ob := range objs {
			if !strings.HasSuffix(ob.Key, "/") {
				out = append(out, strings.TrimPrefix(ob.Key, s.prefix))
			}
		}
		return strings.Join(out, "|")
	}
	unfinished := func() (n int) {
		for u := range s.client.ListIncompleteUploads(ctx, s.cfg.Bucket, s.prefix, true) {
			if u.Err != nil {
				t.Fatal(u.Err)
			}
			n++
		}
		return n
	}
	body := strings.Repeat("0123456789abcdef", 13<<16) // 13 MiB
	if _, err := s.Mkdir(ctx, ref("/"), "旧 +&名"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"大 01.mkv", "小.txt"} {
		c := body
		if n == "小.txt" {
			c = "小"
		}
		if _, err := s.Put(ctx, ref("/旧 +&名"), driver.Upload{Name: n, Size: int64(len(c)), Reader: strings.NewReader(c)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CopyRename(ctx, ref("/旧 +&名"), "新 (2020)", map[string]string{"大 01.mkv": "新 S01E01.mkv"}, false); err != nil {
		t.Fatal(err)
	}
	if got := keys(); got != "新 (2020)/小.txt|新 (2020)/新 S01E01.mkv" {
		t.Fatalf("改名之后不对：%s", got)
	}
	if _, err := s.Stat(ctx, ref("/旧 +&名")); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("旧文件夹应该没有了：%v", err)
	}
	l, err := s.Open(ctx, ref("/新 (2020)/新 S01E01.mkv"), driver.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := l.Reader.ReadRange(ctx, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var sb strings.Builder
	if _, err := io.Copy(&sb, rc); err != nil || sb.String() != body {
		t.Fatalf("分段复制出来的内容不对：%d 字节 %v", sb.Len(), err)
	}
	// 单个文件移动、复制，目标已经有了的不覆盖。
	if _, err := s.Copy(ctx, ref("/新 (2020)/新 S01E01.mkv"), ref("/")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Move(ctx, ref("/新 (2020)/新 S01E01.mkv"), ref("/")); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不能覆盖：%v", err)
	}
	// 源在复制前就没了：分段上传不留下来。
	if err := s.copyParts(ctx, s.prefix+"没有", s.prefix+"也没有"); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("应该说不存在：%v", err)
	}
	// 取消：不留垃圾，旧的都在。
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.CopyRename(cctx, ref("/新 (2020)"), "再改", nil, false); err == nil {
		t.Fatal("取消了应该返回错误")
	}
	if got := keys(); got != "新 (2020)/小.txt|新 (2020)/新 S01E01.mkv|新 S01E01.mkv" || unfinished() != 0 {
		t.Fatalf("取消之后不对：%s，没做完的上传 %d 个", got, unfinished())
	}
}
