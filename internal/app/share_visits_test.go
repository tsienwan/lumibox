package app

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/share"
)

// visits 返回访问记录（新的在前，写成“来源 动作 路径”）和最近一天的“访问/下载”次数。
func visits(c *client, id string) string {
	c.t.Helper()
	code, out := c.do("GET", "/api/v1/shares/"+id+"/visits", nil)
	if code != 200 {
		return fmt.Sprint(code)
	}
	var s []string
	for _, x := range out["items"].([]any) {
		m := x.(map[string]any)
		p, _ := m["path"].(string)
		s = append(s, strings.TrimSpace(fmt.Sprintf("%s %s %s", m["from"], m["action"], p)))
	}
	day := ""
	if ds := out["days"].([]any); len(ds) > 0 {
		m := ds[len(ds)-1].(map[string]any)
		day = fmt.Sprintf("%v/%v", m["visits"], m["downloads"])
		if m["day"] != out["today"] {
			c.t.Errorf("今天的合计应该记在今天：%v %v", m["day"], out["today"])
		}
	}
	return strings.Join(s, ",") + " | " + day
}

func TestShareVisits(t *testing.T) {
	g := newGW(t)
	g.fs.Mkdir(g.ctx, "/甲", "t")
	g.put("/甲/t", "看.txt", "hello world")
	g.put("/甲/t", "下.zip", "zip")
	var pic bytes.Buffer
	png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 40, 30)))
	g.put("/甲/t", "图.png", pic.String())
	g.rule("/甲", "allow", access.List, access.Read, access.Share)
	g.user("bob", "/甲")
	g.user("eve", "/甲")
	admin, bob, eve, anon := g.login("admin"), g.login("bob"), g.login("eve"), newClient(t, g.ts.URL)
	create := func(in map[string]any) string {
		t.Helper()
		code, out := bob.do("POST", "/api/v1/shares", in)
		if code != 200 {
			t.Fatalf("创建分享：%d %v", code, out)
		}
		return out["id"].(string)
	}
	id := create(map[string]any{"paths": []string{"/t"}, "allow_download": true, "allow_preview": true, "password": "share-pass-1"})
	if got := visits(bob, id); got != " | " {
		t.Fatalf("还没人来过：%q", got)
	}
	// 没输对密码只算打开过；要不到文件的不记。
	anon.do("GET", "/api/v1/s/"+id, nil)
	anon.do("GET", "/sd/"+id+"/t/看.txt", nil)
	if got := visits(bob, id); got != "self open | 1/0" {
		t.Fatalf("没输对密码：%q", got)
	}
	if code, out := anon.do("POST", "/api/v1/s/"+id+"/unlock", map[string]string{"password": "share-pass-1"}); code != 200 {
		t.Fatalf("解锁：%d %v", code, out)
	}
	for range 3 { // 反复取、分段取都只算一次
		anon.do("GET", "/sd/"+id+"/t/看.txt", nil)
		anon.do("GET", "/sd/"+id+"/t/下.zip?download=1", nil)
	}
	anon.do("GET", "/sd/"+id+"/t/没有.txt", nil)
	if code, _ := anon.do("GET", "/sd/"+id+"/t/图.png?thumb=1", nil); code != 200 {
		t.Errorf("分享里的图片应该有缩略图：%d", code)
	}
	if req, err := http.NewRequest("HEAD", anon.base+"/sd/"+id+"/t/看.txt?download=1", nil); err == nil {
		if res, err := anon.c.Do(req); err == nil {
			res.Body.Close()
		}
	}
	want := "self download /t/下.zip,self view /t/看.txt,self open | 1/1"
	if got := visits(bob, id); got != want {
		t.Fatalf("得到 %q\n应为 %q", got, want)
	}
	// 只有创建的人和管理员能看。
	if got := visits(admin, id); got != want {
		t.Errorf("管理员应该能看：%q", got)
	}
	if got := visits(eve, id); got != "404" {
		t.Errorf("别人的分享不能看：%q", got)
	}
	if got := visits(anon, id); got != "401" {
		t.Errorf("没登录不能看：%q", got)
	}

	// 地址归类：IPv6 只记到 /64；同一个地址段算一处。
	for ip, want := range map[string]string{
		"192.168.1.5":           "lan 192.168.1.5", // hygiene:allow（测试内网地址段的归类）
		"::ffff:10.0.0.8":       "lan 10.0.0.8",    // hygiene:allow（测试内网地址段的归类）
		"100.64.3.4":            "lan 100.64.3.4",  // hygiene:allow（测试内网地址段的归类）
		"203.0.113.7":           "wan 203.0.113.7",
		"2001:db8:1:2:aaaa::9":  "wan 2001:db8:1:2::/64",
		"fd00:1:2:3:4:5:6:7":    "lan fd00:1:2:3::/64",
		"::1":                   "self ::1",
		"fe80::1234:5678%eth0":  "lan fe80::/64",
		"看不懂的地址":                "wan 看不懂的地址",
		"2001:db8:1:2:bbbb::10": "", // 和上面那个是同一处，重复的不记
	} {
		if want == "" {
			continue
		}
		if err := g.shares.Log(id, ip, share.Viewed, "/"+ip); err != nil {
			t.Fatal(err)
		}
		list, _, _ := g.shares.Visits(id)
		if got := list[0].From + " " + list[0].IP; got != want {
			t.Errorf("%s 归成了 %s，应为 %s", ip, got, want)
		}
	}
	list, _, _ := g.shares.Visits(id)
	before := len(list)
	g.shares.Log(id, "2001:db8:1:2:bbbb::10", share.Viewed, "/2001:db8:1:2:aaaa::9")
	if list, _, _ = g.shares.Visits(id); len(list) != before {
		t.Error("同一段 IPv6 反复看同一个文件应该只算一次")
	}

	// 每个分享只留最近的一些；合计不受影响；别的分享不受影响。
	other := create(map[string]any{"paths": []string{"/t/看.txt"}, "allow_download": true})
	g.shares.Visit(other, "203.0.113.7")
	for i := range 520 {
		g.shares.Log(id, "203.0.113.7", share.Downloaded, fmt.Sprint("/", i))
	}
	list, days, _ := g.shares.Visits(id)
	if len(list) != 500 || list[0].Path != "/519" || days[0].Downloads != 521 {
		t.Errorf("只留最近 500 条：%d %+v %+v", len(list), list[0], days)
	}
	if got := visits(bob, other); got != "wan open | 1/0" {
		t.Errorf("另一个分享：%q", got)
	}
	// 跟着操作记录的保留期清理；删掉分享时一起删。
	g.db.Exec(`UPDATE share_log SET at = ? WHERE share_id = ?`, time.Now().AddDate(0, 0, -40).Unix(), id)
	g.db.Exec(`UPDATE share_days SET day = ? WHERE share_id = ?`, time.Now().AddDate(0, 0, -40).Format(time.DateOnly), id)
	g.shares.CleanLog(time.Now().AddDate(0, 0, -30))
	if got := visits(bob, id); got != " | " {
		t.Errorf("过期的应该清掉：%q", got)
	}
	if got := visits(bob, other); got != "wan open | 1/0" {
		t.Errorf("没过期的应该留着：%q", got)
	}
	bob.do("DELETE", "/api/v1/shares/"+other, nil)
	var n int
	g.db.QueryRow(`SELECT (SELECT COUNT(*) FROM share_log) + (SELECT COUNT(*) FROM share_days)`).Scan(&n)
	if n != 0 {
		t.Errorf("删掉分享后不应该留着访问记录：%d", n)
	}
}
