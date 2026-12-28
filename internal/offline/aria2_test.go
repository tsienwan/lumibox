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
	"slices"
	"sync"
	"testing"
)

// fakeAria2 是一个假的 aria2 JSON-RPC 服务端。
type fakeAria2 struct {
	t           *testing.T
	secret      string
	mu          sync.Mutex
	tasks       map[string]map[string]any
	calls       []string
	added       []any // addUri / addTorrent 收到的参数
	controls    []string
	removeFault string // 模拟删单失败、确认失败或一直没有停下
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
		if f.removeFault == "poll" && slices.Contains(f.calls, "aria2.forceRemove") {
			reply(nil, "private upstream response")
			return
		}
		st, ok := f.tasks[str(0)]
		if !ok {
			reply(nil, "GID "+str(0)+" is not found")
			return
		}
		reply(st, "")
	case "aria2.pause", "aria2.unpause":
		gid := str(0)
		f.controls = append(f.controls, req.Method+" "+gid)
		st, ok := f.tasks[gid]
		if !ok || len(params) != 1 {
			reply(nil, "GID "+gid+" is not found")
			return
		}
		st["status"] = "paused"
		if req.Method == "aria2.unpause" {
			st["status"] = "waiting"
		}
		reply(gid, "")
	case "aria2.forceRemove":
		switch f.removeFault {
		case "finished", "followed", "foreign":
			gid := str(0)
			st := f.tasks[gid]
			st["status"] = "complete"
			if f.removeFault != "finished" {
				next := randomID(8)
				dir := st["dir"].(string)
				if f.removeFault == "foreign" {
					dir = filepath.Join(dir, "other")
				}
				st["followedBy"] = []string{next}
				f.tasks[next] = map[string]any{"gid": next, "dir": dir, "status": "active", "following": gid}
			}
			f.removeFault = ""
			reply(nil, "Active Download not found for GID#"+gid)
			return
		}
		if f.removeFault == "method" {
			reply(nil, "Method aria2.forceRemove is not found")
			return
		}
		if f.removeFault == "force" {
			reply(nil, "private upstream response")
			return
		}
		if st, ok := f.tasks[str(0)]; ok && f.removeFault != "busy" {
			st["status"] = "removed"
		}
		reply(str(0), "")
	case "aria2.removeDownloadResult":
		if f.removeFault == "evicted" {
			delete(f.tasks, str(0))
			reply(nil, "Could not remove download result of GID#"+str(0))
			return
		}
		if f.removeFault == "result" {
			reply(nil, "private upstream response")
			return
		}
		delete(f.tasks, str(0))
		reply("OK", "")
	default:
		reply(nil, "No such method: "+req.Method)
	}
}

func TestAria2RemoveRaces(t *testing.T) {
	for _, race := range []string{"finished", "evicted", "followed", "foreign"} {
		t.Run(race, func(t *testing.T) {
			gid, dir := randomID(8), t.TempDir()
			f := &fakeAria2{t: t, secret: randomID(8), removeFault: race, tasks: map[string]map[string]any{
				gid: {"gid": gid, "dir": dir, "status": "active"},
			}}
			srv := httptest.NewServer(f)
			defer srv.Close()
			a, err := NewAria2(Aria2Config{URL: srv.URL, Secret: f.secret}, srv.Client())
			if err != nil {
				t.Fatal(err)
			}
			err = a.RemoveInDir(t.Context(), gid, dir, true)
			f.mu.Lock()
			defer f.mu.Unlock()
			if race == "foreign" {
				if !errors.Is(err, ErrTaskMismatch) || len(f.tasks) != 2 || slices.Contains(f.calls, "aria2.removeDownloadResult") {
					t.Fatalf("派生任务的目录不符，不能继续删除：%v %v", err, f.calls)
				}
				return
			}
			if err != nil || len(f.tasks) != 0 {
				t.Fatalf("任务状态发生变化后应核实并清理完整任务链：%v %v", err, f.calls)
			}
		})
	}
}

func TestAria2RemoveMustConfirm(t *testing.T) {
	for _, fault := range []string{"force", "method", "poll", "busy", "result"} {
		t.Run(fault, func(t *testing.T) {
			parent, child := randomID(8), randomID(8)
			dir := t.TempDir()
			f := &fakeAria2{t: t, secret: randomID(8), removeFault: fault, tasks: map[string]map[string]any{
				parent: {"gid": parent, "dir": dir, "status": "complete", "followedBy": []string{child}},
				child:  {"gid": child, "dir": dir, "status": "paused", "following": parent},
			}}
			srv := httptest.NewServer(f)
			defer srv.Close()
			a, err := NewAria2(Aria2Config{URL: srv.URL, Secret: f.secret}, srv.Client())
			if err != nil {
				t.Fatal(err)
			}
			if err := a.RemoveInDir(t.Context(), parent, dir, true); !errors.Is(err, errNotConfirmed) {
				t.Fatalf("未确认清理，不能报成功或透传工具原文：%v", err)
			}
			f.mu.Lock()
			if len(f.tasks) != 2 || (fault != "result" && slices.Contains(f.calls, "aria2.removeDownloadResult")) {
				t.Error("未确认停止或清理失败时丢失了重试需要的任务链")
			}
			f.removeFault = ""
			f.mu.Unlock()
			if err := a.RemoveInDir(t.Context(), parent, dir, true); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.tasks) != 0 {
				t.Fatal("补删没能清干净")
			}
		})
	}
}

func TestAria2PauseResume(t *testing.T) {
	parent, child := randomID(8), randomID(8)
	info := map[string]any{"gid": parent, "status": "complete", "followedBy": []string{child}}
	task := map[string]any{"gid": child, "following": parent, "status": "active", "completedLength": "4", "totalLength": "10"}
	f := &fakeAria2{t: t, secret: randomID(8), tasks: map[string]map[string]any{parent: info, child: task}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a, err := NewAria2(Aria2Config{URL: srv.URL, Secret: f.secret}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for range 2 {
		if err := a.Pause(ctx, parent); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := a.Status(ctx, parent); err != nil || st.State != Paused || st.Done != 4 {
		t.Fatalf("暂停没有保留进度：%+v %v", st, err)
	}
	for range 2 {
		if err := a.Resume(ctx, parent); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := a.Status(ctx, parent); err != nil || st.State != Waiting || st.Done != 4 {
		t.Fatalf("继续应恢复排队：%+v %v", st, err)
	}
	f.mu.Lock()
	task["status"], task["completedLength"] = "paused", "10"
	f.mu.Unlock()
	if st, err := a.Status(ctx, parent); err != nil || st.State != Done {
		t.Fatalf("已下载完不应当成暂停：%+v %v", st, err)
	}
	if err := a.Resume(ctx, parent); err != nil {
		t.Fatal(err)
	}
	for _, chain := range [][]string{{parent}, {child[:4]}, {child, randomID(8)}, {child}} {
		f.mu.Lock()
		info["followedBy"], task["following"] = chain, randomID(8)
		f.mu.Unlock()
		if err := a.Pause(ctx, parent); !errors.Is(err, ErrTaskMismatch) {
			t.Fatalf("不应操作歧义任务链 %v：%v", chain, err)
		}
	}
	if err := a.Resume(ctx, parent[:8]); !errors.Is(err, ErrTaskMismatch) {
		t.Fatalf("不应接受部分 GID：%v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.controls, []string{"aria2.pause " + child, "aria2.unpause " + child}) {
		t.Fatalf("只能控制实际下载任务：%v", f.controls)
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
	if err := a.Pause(ctx, gid); !errors.Is(err, errNotConfirmed) {
		t.Fatalf("还没有实际任务，不能声称已经暂停：%v", err)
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
	if err := a.RemoveInDir(ctx, gid, t.TempDir(), true); !errors.Is(err, ErrTaskMismatch) {
		t.Fatalf("不能删除其他目录的任务链：%v", err)
	}
	if err := a.RemoveInDir(ctx, gid, dir, true); err != nil {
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
