package gateway

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/activity"
)

// 不写操作记录的写接口，和不写的理由。
var unlogged = map[string]string{
	"POST /api/v1/auth/passkey/begin":          "登录的第一步，做完由 finish 记",
	"POST /api/v1/auth/refresh":                "页面定期续登录",
	"POST /api/v1/auth/reauth":                 "只是再验证一次身份，没通过的由 verifyIdentity 记",
	"POST /api/v1/auth/reauth/passkey":         "同上",
	"POST /api/v1/admin/schedules/preview":     "只比较，不动任何文件",
	"POST /api/v1/auth/sudo":                   "只检查，不改东西",
	"POST /api/v1/me/totp/begin":               "绑定的第一步，做完由 finish 记",
	"POST /api/v1/me/passkeys/begin":           "同上",
	"PUT /api/v1/me/progress":                  "播放进度",
	"POST /api/v1/me/recent":                   "自己最近打开了什么，不改文件",
	"POST /api/v1/me/recent/remove":            "同上",
	"PUT /api/v1/me/recent":                    "同上",
	"DELETE /api/v1/me/recent":                 "同上",
	"POST /api/v1/me/favorites":                "自己的收藏，不改文件",
	"POST /api/v1/me/favorites/remove":         "同上",
	"PUT /api/v1/me/favorites/order":           "同上",
	"PUT /api/v1/me/avatar":                    "自己的头像",
	"DELETE /api/v1/me/avatar":                 "自己的头像",
	"POST /api/v1/fs/unlock":                   "只影响自己看不看得到，密码不对的会记",
	"POST /api/v1/fs/vault/unlock":             "同上",
	"POST /api/v1/fs/vault/passkey":            "同上",
	"POST /api/v1/fs/vault/lock":               "同上",
	"POST /api/v1/fs/vault/touch":              "同上",
	"POST /api/v1/fs/upload/init":              "分片上传，写完由 complete 记",
	"PUT /api/v1/fs/upload/{id}/{index}":       "同上",
	"DELETE /api/v1/fs/upload/{id}":            "没写完的上传，什么都没留下",
	"POST /api/v1/fs/zip":                      "打包下载，只读",
	"POST /api/v1/fs/usage":                    "占用分析，只读",
	"POST /api/v1/fs/hash":                     "算校验值，只读",
	"POST /api/v1/fs/links":                    "签下载链接，只读",
	"POST /api/v1/fs/duplicates":               "找重复文件，只读",
	"DELETE /api/v1/tasks/{id}":                "只清理任务列表",
	"POST /api/v1/tasks/clear":                 "同上",
	"POST /api/v1/s/{id}/unlock":               "访客输入分享密码，密码不对的会记",
	"POST /api/v1/r/{id}/unlock":               "访客输入收文件链接的密码，密码不对的会记",
	"POST /api/v1/r/{id}/uploads":              "分片上传，写完由 complete 记",
	"PUT /api/v1/r/{id}/uploads/{up}/{index}":  "同上",
	"DELETE /api/v1/r/{id}/uploads/{up}":       "没写完的上传，什么都没留下",
	"POST /api/v1/admin/update/check":          "只检查，不改东西",
	"POST /api/v1/admin/notify/{channel}/test": "只发一条测试通知，什么都不保存",
}

func TestEveryWriteIsLogged(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`m\.HandleFunc\("((?:POST|PUT|DELETE|PATCH) [^"]+)", (.*)\)`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 60 {
		t.Fatalf("只找到 %d 个写接口，路由表的写法变了？", len(routes))
	}
	logged := regexp.MustCompile(`s\.logged\("([^"]+)"`)
	actions, seen := map[string]bool{"auth.fail": true, "auth.oidc_link": true, "file.trash": true}, map[string]bool{}
	for _, r := range routes {
		seen[r[1]] = true
		m := logged.FindStringSubmatch(r[2])
		switch _, skip := unlogged[r[1]]; {
		case m == nil && !skip:
			t.Errorf("%s 会改东西，但没有写操作记录：用 s.logged 标上动作，或者写进豁免清单并说明理由", r[1])
		case m != nil && skip:
			t.Errorf("%s 已经写操作记录了，从豁免清单里去掉", r[1])
		case m != nil:
			actions[m[1]] = true
		}
	}
	for k := range unlogged {
		if !seen[k] {
			t.Errorf("豁免清单里的 %s 已经不存在", k)
		}
	}
	for name, tool := range mcpTools {
		if tool.act == "" && tool.kind != mcpRead && !slices.Contains([]string{"get_settings", "list_storages"}, name) {
			t.Errorf("AI 工具 %s 会改东西，但没有写操作记录", name)
		}
		if tool.act != "" {
			actions[tool.act] = true
		}
	}
	// 页面上每种动作都要有说明。
	page, err := os.ReadFile("../../web/src/pages/Activity.tsx")
	if err != nil {
		t.Fatal(err)
	}
	for a := range actions {
		group, _, _ := strings.Cut(a, ".")
		if !slices.Contains(activity.Groups, group) {
			t.Errorf("动作 %s 不属于任何一类", a)
		}
		if !strings.Contains(string(page), `"`+a+`":`) {
			t.Errorf("操作记录页面里没有动作 %s 的说明", a)
		}
	}
}

func TestSourcesOfKeepsHostOnly(t *testing.T) {
	got := sourcesOf([]string{"https://user:pw@files.example.com:8443/a?token=abc", " https://files.example.com/b", "magnet:?xt=urn:btih:abc&tr=http://t.example.com/key"})
	if got != "files.example.com, magnet" {
		t.Fatalf("来源只该留主机名：%q", got)
	}
}
