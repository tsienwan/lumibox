package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/task"
)

const (
	offlineAPI = "/api/v1/fs/offline"
	receiptAPI = offlineAPI + "/receipt"
	oneLink    = `{"urls":["https://example.com/a"],"dst":"/甲","place":{"kind":"movie","name":"雾港"}}`
	oneTorrent = "d4:infod4:name1:xee"
)

func requestKey() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func receiptGW(t *testing.T) (*gwEnv, string, *keepTool) {
	t.Helper()
	g := newGW(t)
	tool := &keepTool{files: []string{"a.mkv"}, states: []offline.State{offline.Done}}
	_, tools := offlineDir(t, g.env, tool)
	g.xfer.RegisterOffline(g.tasks, 1, tools)
	noErr(t, g.srv.Settings.SetOffline(settings.Offline{Enabled: map[string]bool{"http": true, "qbittorrent": true}}))
	tok, _, err := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "下载", Paths: []string{"/"}})
	noErr(t, err)
	return g, tok, tool
}

type receiptReply struct {
	Task      int64   `json:"task"`
	Tasks     []int64 `json:"tasks"`
	CreatedAt int64   `json:"created_at"`
}

// 按真实令牌走网关。并发调用时不在子协程里中止整个测试。
func (g *gwEnv) receiptCall(want int, tok, method, path, body string, keys ...string) task.Receipt {
	g.t.Helper()
	req, err := http.NewRequest(method, g.ts.URL+path, strings.NewReader(body))
	if err != nil {
		g.t.Error(err)
		return task.Receipt{}
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for _, k := range keys {
		req.Header.Add("Idempotency-Key", k)
	}
	resp, err := g.ts.Client().Do(req)
	if err != nil {
		g.t.Error(err)
		return task.Receipt{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		g.t.Errorf("%s %s：状态码 %d，应为 %d", method, path, resp.StatusCode, want)
	}
	if want != 200 {
		// 恢复端只有收到 410 和 receipt_gone 才能认定任务已经清理。
		if code := map[int]string{404: "not_found", 409: "idempotency_conflict", 410: "receipt_gone"}[want]; code != "" {
			var out struct {
				Error struct{ Code string }
			}
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Error.Code != code {
				g.t.Errorf("%s %s：错误码 %q，应为 %q：%v", method, path, out.Error.Code, code, err)
			}
		}
		return task.Receipt{}
	}
	var out receiptReply
	d := json.NewDecoder(resp.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		g.t.Error(err)
		return task.Receipt{}
	}
	if method == "POST" {
		if len(out.Tasks) != 1 || out.Task != 0 {
			g.t.Errorf("链接提交返回格式不对：%+v", out)
			return task.Receipt{}
		}
		out.Task = out.Tasks[0]
	} else if len(out.Tasks) != 0 {
		g.t.Error("种子和查询只应返回一个任务")
	}
	if out.Task <= 0 || (len(keys) == 0) != (out.CreatedAt == 0) {
		g.t.Errorf("回执内容不对：%+v", out)
	}
	return task.Receipt{Task: out.Task, CreatedAt: out.CreatedAt}
}

func TestOfflineReceiptReplay(t *testing.T) {
	torrent := offlineAPI + "/torrent?" + url.Values{"dst": {"/甲"}, "name": {"a.torrent"}}.Encode()
	for _, c := range []struct{ method, path, body string }{{"POST", offlineAPI, oneLink}, {"PUT", torrent, oneTorrent}} {
		t.Run(c.method, func(t *testing.T) {
			g, tok, tool := receiptGW(t)
			key := requestKey()
			other, _, err := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "新令牌", Paths: []string{"/甲"}})
			noErr(t, err)
			g.receiptCall(404, tok, "GET", receiptAPI, "", key)
			var wg sync.WaitGroup
			start := make(chan struct{})
			results := make([]task.Receipt, 8)
			for i := range results {
				wg.Go(func() {
					<-start
					results[i] = g.receiptCall(200, tok, c.method, c.path, c.body, key)
				})
			}
			close(start)
			wg.Wait()
			if t.Failed() {
				return
			}
			first := g.wait(results[0].Task)
			if first.State != task.Succeeded {
				t.Fatalf("下载失败：%s", first.Error)
			}
			check := func(r task.Receipt) {
				t.Helper()
				if r.Task != first.ID || r.CreatedAt != first.CreatedAt {
					t.Fatalf("不是原任务：%+v", r)
				}
			}
			for _, r := range results {
				check(r)
			}
			// 客户端没有收到响应，换同账号的令牌找回，期间下载工具已经停用。
			noErr(t, g.srv.Settings.SetOffline(settings.Offline{Enabled: map[string]bool{"http": false, "qbittorrent": false}}))
			check(g.receiptCall(200, other, "GET", receiptAPI, "", key))
			check(g.receiptCall(200, other, "GET", receiptAPI+"?dst="+url.QueryEscape("/甲"), "", key))
			g.receiptCall(404, other, "GET", receiptAPI+"?dst="+url.QueryEscape("/甲/别处"), "", key)
			check(g.receiptCall(200, other, c.method, c.path, c.body, key))
			g.receiptCall(400, tok, c.method, c.path, c.body, requestKey())
			if c.method == "POST" {
				check(g.receiptCall(200, tok, c.method, c.path, strings.Replace(oneLink, "雾港", " 雾港 ", 1), key))
				for _, body := range []string{
					strings.Replace(oneLink, "/a", "/b", 1), strings.Replace(oneLink, "/甲", "/乙", 1),
					strings.Replace(oneLink, "雾港", "别名", 1), strings.Replace(oneLink, `"dst"`, `"tool":"http","dst"`, 1),
				} {
					g.receiptCall(409, tok, c.method, c.path, body, key)
				}
				g.receiptCall(409, tok, "PUT", torrent, oneTorrent, key)
			} else {
				g.receiptCall(409, tok, "PUT", torrent, strings.Replace(oneTorrent, "x", "y", 1), key)
				g.receiptCall(409, tok, "PUT", strings.Replace(torrent, "a.torrent", "b.torrent", 1), oneTorrent, key)
				g.receiptCall(409, tok, "POST", offlineAPI, oneLink, key)
			}
			tool.mu.Lock()
			added := tool.added
			tool.mu.Unlock()
			if tasks, err := g.tasks.List(g.admin.ID); err != nil || len(tasks) != 1 || added != 1 {
				t.Fatalf("任务 %d 个，交给下载工具 %d 次：%v", len(tasks), added, err)
			}
			if c.method == "POST" {
				noErr(t, g.tasks.Delete(first.ID))
			} else {
				noErr(t, g.tasks.ClearFinished(g.admin.ID))
			}
			g.receiptCall(410, tok, "GET", receiptAPI, "", key)
			g.receiptCall(410, tok, c.method, c.path, c.body, key)
		})
	}
}

func TestOfflineReceiptCleanup(t *testing.T) {
	g, tok, _ := receiptGW(t)
	var fk int
	noErr(t, g.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk))
	if fk != 1 {
		t.Fatal("任务数据库应开启外键")
	}
	key := requestKey()
	first := g.receiptCall(200, tok, "POST", offlineAPI, oneLink, key)
	g.wait(first.Task)
	exec := func(q string) {
		t.Helper()
		_, err := g.db.Exec(q)
		noErr(t, err)
	}
	// 写回执失败必须让删除也失败，不能让仍有原任务的客户端收到 410。
	exec(`CREATE TRIGGER refuse BEFORE UPDATE OF task_id ON task_receipts WHEN NEW.task_id IS NULL
		BEGIN SELECT RAISE(ABORT, '不能更新回执'); END`)
	if err := g.tasks.Delete(first.Task); err == nil {
		t.Fatal("回执不能更新，任务不应被清除")
	}
	exec(`DROP TRIGGER refuse`)
	if got := g.receiptCall(200, tok, "GET", receiptAPI, "", key); got.Task != first.Task {
		t.Fatal("清理失败后原任务应该仍在")
	}
	// 模拟数据库里任务身份异常。任务号虽有关联，不能认领、误报已清理或重新创建。
	exec(`UPDATE tasks SET created_at=created_at+1`)
	g.receiptCall(404, tok, "GET", receiptAPI, "", key)
	g.receiptCall(409, tok, "POST", offlineAPI, oneLink, key)
	exec(`UPDATE tasks SET created_at=created_at-1`)
	noErr(t, g.tasks.Delete(first.Task))
	g.receiptCall(410, tok, "GET", receiptAPI, "", key)
	g.receiptCall(410, tok, "POST", offlineAPI, oneLink, key)
}

func TestOfflineReceiptAccess(t *testing.T) {
	g, admin, _ := receiptGW(t)
	api, _ := g.token(g.admin, true, "/甲")
	if code, body := api("GET", "/token"); code != 200 || !strings.Contains(body, `"offline_receipt":1`) {
		t.Fatalf("令牌接口没有标明回执能力：%d", code)
	}
	key := requestKey()
	bob := g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Offline, access.Write)
	const name = "下载"
	tok, item, err := g.auth.CreateMCPToken(bob, auth.MCPTokenInput{Name: name, Paths: []string{"/甲"}})
	noErr(t, err)
	first := g.receiptCall(200, tok, "POST", offlineAPI, oneLink, key)
	g.wait(first.Task)
	g.receiptCall(401, "", "GET", receiptAPI, "", key)
	g.receiptCall(404, admin, "GET", receiptAPI, "", key)
	second := g.receiptCall(200, admin, "POST", offlineAPI, oneLink, key)
	g.wait(second.Task)
	if first.Task == second.Task {
		t.Fatal("不同账号不应共享回执")
	}
	for _, mode := range []struct {
		path string
		ro   bool
	}{{"/乙", false}, {"/甲", true}, {"/甲", false}} {
		_, _, err := g.auth.UpdateMCPToken(bob, item.ID, auth.MCPTokenUpdate{Name: name, Paths: []string{mode.path}, ReadOnly: &mode.ro})
		noErr(t, err)
		if mode.ro || mode.path == "/乙" {
			g.receiptCall(404, tok, "GET", receiptAPI, "", key)
			g.receiptCall(403, tok, "POST", offlineAPI, oneLink, key)
		} else if got := g.receiptCall(200, tok, "GET", receiptAPI, "", key); got.Task != first.Task {
			t.Fatal("恢复范围后没有查到原任务")
		}
	}
	g.rule("/甲", "deny", access.Offline)
	g.receiptCall(404, tok, "GET", receiptAPI, "", key)
	g.receiptCall(403, tok, "POST", offlineAPI, oneLink, key)
	noErr(t, g.auth.DeleteMCPToken(bob.ID, item.ID))
	g.receiptCall(401, tok, "GET", receiptAPI, "", key)
}

// 同一账号、令牌和请求编号。全局目标仍在权限范围内，但改根以后，同一写法已不再是那个目录。
func TestOfflineReceiptDestination(t *testing.T) {
	g, _, _ := receiptGW(t)
	bob := g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Offline, access.Write)
	tok, _, err := g.auth.CreateMCPToken(bob, auth.MCPTokenInput{Name: "下载", Paths: []string{"/甲"}})
	noErr(t, err)
	key := requestKey()
	dst := "/甲/影视 + 1"
	body := strings.Replace(oneLink, "/甲", dst, 1)
	first := g.receiptCall(200, tok, "POST", offlineAPI, body, key)
	g.wait(first.Task)
	query := receiptAPI + "?dst=" + url.QueryEscape(dst)
	g.receiptCall(200, tok, "GET", query, "", key)
	for _, q := range []string{"?dst=", "?dst=%zz", "?dst=../", "?dst=" + url.QueryEscape(dst) + "&dst=/"} {
		g.receiptCall(404, tok, "GET", receiptAPI+q, "", key)
	}
	_, err = g.auth.SaveUser(g.admin, bob.ID, auth.UserInput{Name: bob.Name, Role: auth.RoleUser, Root: "/甲"})
	noErr(t, err)
	g.receiptCall(404, tok, "GET", query, "", key)
	g.receiptCall(409, tok, "POST", offlineAPI, body, key)
	for _, p := range []string{receiptAPI, receiptAPI + "?dst=" + url.QueryEscape("/影视 + 1")} {
		if got := g.receiptCall(200, tok, "GET", p, "", key); got.Task != first.Task || got.CreatedAt != first.CreatedAt {
			t.Fatal("换根后没有找到原全局目录对应的回执")
		}
	}
}

func TestOfflineReceiptKey(t *testing.T) {
	g, tok, _ := receiptGW(t)
	key := requestKey()
	for _, keys := range [][]string{{""}, {key[:31]}, {key + "1"}, {strings.Repeat("F", 32)}, {strings.Repeat("g", 32)}, {key, key}} {
		g.receiptCall(400, tok, "GET", receiptAPI, "", keys...)
		g.receiptCall(400, tok, "POST", offlineAPI, oneLink, keys...)
		g.receiptCall(400, tok, "PUT", offlineAPI+"/torrent?dst=/", oneTorrent, keys...)
	}
	g.receiptCall(400, tok, "GET", receiptAPI, "")
	g.receiptCall(400, tok, "POST", offlineAPI, `{"urls":["https://example.com/a","https://example.com/b"],"dst":"/甲"}`, key)
	g.receiptCall(400, tok, "POST", offlineAPI, `{"urls":["  "],"dst":"/甲"}`, key)
	if list, err := g.tasks.List(g.admin.ID); err != nil || len(list) != 0 {
		t.Fatalf("无效编号不应创建任务：%d %v", len(list), err)
	}
	// 没带请求编号时仍然每次创建新任务，不增添响应字段。
	r := g.receiptCall(200, tok, "POST", offlineAPI, oneLink)
	r2 := g.receiptCall(200, tok, "POST", offlineAPI, oneLink)
	if r.Task == r2.Task {
		t.Fatal("旧客户端的两次独立下载被合并了")
	}
	g.wait(r2.Task)
}
