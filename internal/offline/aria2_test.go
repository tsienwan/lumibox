package offline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// fakeAria2 是一个假的 aria2 JSON-RPC 服务端。
type fakeAria2 struct {
	t      *testing.T
	secret string
	mu     sync.Mutex
	tasks  map[string]map[string]any
	calls  []string
	added  []any // addUri / addTorrent 收到的参数
}

func (f *fakeAria2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string            `json:"id"`
		Method string            `json:"method"`
		Params []json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Errorf("请求不是 JSON：%v", err)
		return
	}
	reply := func(res any, errMsg string) {
		out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if errMsg != "" {
			w.WriteHeader(http.StatusBadRequest)
			out["error"] = map[string]any{"code": 1, "message": errMsg}
		} else {
			out["result"] = res
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	params := req.Params
	var tok string
	if len(params) > 0 {
		_ = json.Unmarshal(params[0], &tok)
	}
	if tok != "token:"+f.secret {
		reply(nil, "Unauthorized")
		return
	}
	params = params[1:]
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req.Method)
	str := func(i int) string {
		var s string
		_ = json.Unmarshal(params[i], &s)
		return s
	}
	switch req.Method {
	case "aria2.getVersion":
		reply(map[string]any{"version": "1.37.0"}, "")
	case "aria2.addUri":
		var uris []string
		var opts map[string]string
		_ = json.Unmarshal(params[0], &uris)
		_ = json.Unmarshal(params[1], &opts)
		f.added = append(f.added, uris, opts)
		reply("1000000000000001", "")
	case "aria2.addTorrent":
		var opts map[string]string
		_ = json.Unmarshal(params[2], &opts)
		f.added = append(f.added, str(0), opts)
		reply("2000000000000001", "")
	case "aria2.tellStatus":
		st, ok := f.tasks[str(0)]
		if !ok {
			reply(nil, "GID "+str(0)+" is not found")
			return
		}
		reply(st, "")
	case "aria2.forceRemove":
		if st, ok := f.tasks[str(0)]; ok {
			st["status"] = "removed"
		}
		reply(str(0), "")
	case "aria2.removeDownloadResult":
		delete(f.tasks, str(0))
		reply("OK", "")
	default:
		reply(nil, "No such method: "+req.Method)
	}
}

func TestAria2(t *testing.T) {
	dir := t.TempDir()
	fake := &fakeAria2{t: t, secret: "s3cr3t", tasks: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	ctx := context.Background()

	a, err := NewAria2(Aria2Config{URL: srv.URL + "/jsonrpc", Secret: "s3cr3t"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Ready(ctx); err != nil {
		t.Fatal(err)
	}

	// 磁力链：先是元数据任务，下完后 followedBy 指向真正的任务。
	gid, err := a.Add(ctx, Source{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if gid != "1000000000000001" {
		t.Fatalf("gid = %s", gid)
	}
	if opts := fake.added[1].(map[string]string); opts["dir"] != dir {
		t.Fatalf("dir 选项 = %v", opts)
	}
	fake.mu.Lock()
	fake.tasks[gid] = map[string]any{
		"gid": gid, "status": "active", "totalLength": "0", "completedLength": "0", "downloadSpeed": "0", "dir": dir,
		"files": []map[string]string{{"path": "[METADATA]demo", "length": "0", "completedLength": "0", "selected": "true"}},
	}
	fake.mu.Unlock()
	st, err := a.Status(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != Downloading || st.Name != "demo" {
		t.Fatalf("元数据阶段的状态：%+v", st)
	}

	// 元数据下完了但还没有后续任务：不能算完成。
	fake.mu.Lock()
	fake.tasks[gid]["status"] = "complete"
	fake.mu.Unlock()
	if st, _ = a.Status(ctx, gid); st.State != Downloading {
		t.Fatalf("只有元数据时不能算完成：%+v", st)
	}

	// 生成了真正的任务，下载中。
	if err := os.MkdirAll(filepath.Join(dir, "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.bin", "b.bin"} {
		if err := os.WriteFile(filepath.Join(dir, "demo", n), []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.tasks[gid]["followedBy"] = []string{"1000000000000002"}
	fake.tasks["1000000000000002"] = map[string]any{
		"gid": "1000000000000002", "status": "active", "totalLength": "10", "completedLength": "5", "downloadSpeed": "100",
		"dir": dir, "bittorrent": map[string]any{"info": map[string]any{"name": "demo"}},
		"files": []map[string]string{
			{"path": filepath.Join(dir, "demo", "a.bin"), "length": "5", "completedLength": "5", "selected": "true"},
			{"path": filepath.Join(dir, "demo", "b.bin"), "length": "5", "completedLength": "0", "selected": "true"},
			{"path": filepath.Join(dir, "demo", "c.bin"), "length": "9", "completedLength": "0", "selected": "false"},
		},
	}
	fake.mu.Unlock()
	st, err = a.Status(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != Downloading || st.Total != 10 || st.Done != 5 || st.Speed != 100 || st.Name != "demo" || len(st.Files) != 0 {
		t.Fatalf("下载中的状态：%+v", st)
	}

	// 下载完成后做种。
	fake.mu.Lock()
	fake.tasks["1000000000000002"]["seeder"] = "true"
	fake.tasks["1000000000000002"]["completedLength"] = "10"
	fake.mu.Unlock()
	st, _ = a.Status(ctx, gid)
	if st.State != Seeding || len(st.Files) != 2 || st.Files[0].Path != "demo/a.bin" || st.Files[1].Size != 5 || st.Dir != dir {
		t.Fatalf("做种时的状态：%+v", st)
	}

	// 完成。
	fake.mu.Lock()
	fake.tasks["1000000000000002"]["status"] = "complete"
	fake.mu.Unlock()
	if st, _ = a.Status(ctx, gid); st.State != Done || len(st.Files) != 2 {
		t.Fatalf("完成后的状态：%+v", st)
	}

	// 删除整条链并删除文件。
	if err := a.Remove(ctx, gid, true); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	left := len(fake.tasks)
	fake.mu.Unlock()
	if left != 0 {
		t.Fatalf("还剩 %d 个任务没删", left)
	}
	// aria2 自己不删文件，由调用方清空任务目录。这里不按 aria2 说的路径去删：它说的不一定是真的，也可能经过链接走到外面。
	for _, n := range []string{"a.bin", "b.bin"} {
		if _, err := os.Stat(filepath.Join(dir, "demo", n)); err != nil {
			t.Fatalf("不能按 aria2 报告的路径删文件：%v", err)
		}
	}
	if _, err := a.Status(ctx, gid); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应该找不到，得到 %v", err)
	}

	// 种子文件用 addTorrent，内容是 base64。
	h, err := a.Add(ctx, Source{Torrent: testTorrent()}, dir)
	if err != nil || h != "2000000000000001" {
		t.Fatalf("addTorrent：%s %v", h, err)
	}
	if b, _ := base64.StdEncoding.DecodeString(fake.added[2].(string)); string(b) != string(testTorrent()) {
		t.Fatal("种子内容不对")
	}
	// 出错的任务。
	fake.mu.Lock()
	fake.tasks[h] = map[string]any{"gid": h, "status": "error", "errorCode": "3", "errorMessage": "Resource not found"}
	fake.mu.Unlock()
	if st, _ = a.Status(ctx, h); st.State != Failed || st.Error != "Resource not found" {
		t.Fatalf("出错的状态：%+v", st)
	}

	// 不支持的来源。
	if _, err := a.Add(ctx, Source{URL: "file:///etc/passwd"}, dir); err == nil {
		t.Fatal("file:// 应该被拒绝")
	}

	// 密钥不对。
	bad, _ := NewAria2(Aria2Config{URL: srv.URL + "/jsonrpc", Secret: "wrong"}, srv.Client())
	if err := bad.Ready(ctx); !errors.Is(err, ErrAuth) {
		t.Fatalf("密钥不对应该是 ErrAuth，得到 %v", err)
	}
	if _, err := bad.Add(ctx, Source{URL: "https://example.com/a.iso"}, dir); !errors.Is(err, ErrAuth) {
		t.Fatalf("密钥不对应该是 ErrAuth，得到 %v", err)
	}
}
