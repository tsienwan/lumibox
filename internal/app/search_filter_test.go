package app

import (
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
)

// indexed 直接往索引里放一项，好指定大小和时间。
func (g *gwEnv) indexed(p string, isDir bool, size, mtime int64) {
	g.t.Helper()
	if _, err := g.db.Exec(`INSERT INTO search_nodes(path, parent, name, is_dir, size, mtime, indexed_at) VALUES (?, ?, ?, ?, ?, ?, 1)`,
		p, path.Dir(p), path.Base(p), isDir, size, mtime); err != nil {
		g.t.Fatal(err)
	}
}

// hits 搜索并返回路径，用逗号连起来；出错时返回状态码。
func hits(c *client, query string) string {
	c.t.Helper()
	v, _ := url.ParseQuery(query)
	if !v.Has("scope") {
		v.Set("scope", "/")
	}
	code, out := c.do("GET", "/api/v1/fs/search?"+v.Encode(), nil)
	if code != 200 {
		return errCode(out)
	}
	var s []string
	for _, x := range out["hits"].([]any) {
		s = append(s, x.(map[string]any)["path"].(string))
	}
	if out["more"] == true {
		s = append(s, "…")
	}
	return strings.Join(s, ",")
}

func TestSearchFilters(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	const day = 86400
	g.indexed("/甲/旅行", true, 0, 50*day)
	g.indexed("/甲/旅行/旅行视频.MP4", false, 3<<30, 40*day)
	g.indexed("/甲/旅行/a.b.旅行.jpg", false, 5<<20, 30*day)
	g.indexed("/甲/旅行/旅行.tar.gz", false, 200<<20, 20*day)
	g.indexed("/甲/旅行/旅行笔记", false, 10, 0) // 没有扩展名，网盘也没给时间
	g.indexed("/甲/旅行/mp4", false, 20, 10*day)
	g.indexed("/乙/旅行计划.docx", false, 1<<20, 60*day)
	g.indexed("/乙/旅行.go", false, 100, 5*day)

	for q, want := range map[string]string{
		// 相关度：名字以关键词开头的在前，其次是文件夹，再是短的。
		"q=旅行":                              "/甲/旅行,/甲/旅行/旅行笔记,/乙/旅行.go,/甲/旅行/旅行视频.MP4,/乙/旅行计划.docx,/甲/旅行/旅行.tar.gz,/甲/旅行/a.b.旅行.jpg",
		"q=旅行&type=video":                   "/甲/旅行/旅行视频.MP4",
		"type=video,image&sort=time":        "/甲/旅行/旅行视频.MP4,/甲/旅行/a.b.旅行.jpg",
		"q=旅行&type=archive":                 "/甲/旅行/旅行.tar.gz",
		"q=旅行&type=doc":                     "/乙/旅行计划.docx",
		"q=旅行&type=dir":                     "/甲/旅行",
		"type=other&sort=name":              "/甲/旅行/mp4,/乙/旅行.go,/甲/旅行/旅行笔记", // 没有点的“mp4”不是视频
		"min=104857600&sort=size":           "/甲/旅行/旅行视频.MP4,/甲/旅行/旅行.tar.gz",
		"q=旅行&max=1048576&sort=size":        "/乙/旅行.go,/甲/旅行/旅行笔记",
		"q=旅行&after=2592000&before=4320000": "/甲/旅行/旅行视频.MP4,/甲/旅行/a.b.旅行.jpg",
		"q=旅行&before=1000000&sort=time":     "/乙/旅行.go", // 没给时间的不算很久以前
		"q=旅行视频":                            "/甲/旅行/旅行视频.MP4",
		"q=旅行&scope=/乙&sort=time":           "/乙/旅行计划.docx,/乙/旅行.go",
		"q=旅行&scope=/甲/旅行&type=dir":         "", // 不含正在搜的目录自己
		"q=旅行&sort=time&limit=2":            "/乙/旅行计划.docx,/甲/旅行,…",
		"":                                  "bad_request",
		"q=旅行&type=电影":                      "bad_request",
		"q=旅行&min=x":                        "bad_request",
		"q=旅行&max=-1":                       "bad_request",
		"q=旅行&sort=随便":                      "bad_request",
	} {
		if got := hits(c, q); got != want {
			t.Errorf("%s：\n得到 %s\n应为 %s", q, got, want)
		}
	}
}

// 结果带着所在目录能做什么；看不到的照旧不出现，不管怎么筛。
func TestSearchFiltersRespectAccess(t *testing.T) {
	g := newGW(t)
	g.fs.Mkdir(g.ctx, "/甲", "公开")
	g.fs.Mkdir(g.ctx, "/甲/公开", "上锁")
	for _, p := range []string{"/甲/公开/一.mp4", "/甲/公开/藏.mp4", "/甲/公开/上锁/二.mp4", "/甲/私人.mp4", "/乙/三.mp4"} {
		g.put(path.Dir(p), path.Base(p), "x")
		g.indexed(p, false, 1, 1e9)
	}
	g.rule("/甲/公开", "allow", access.List, access.Read, access.Rename)
	for _, m := range []meta.Meta{
		{Path: "/甲/公开", Hide: &meta.Field[[]string]{Value: []string{"藏"}}},
		{Path: "/甲/公开/上锁", Password: &meta.Field[string]{Value: "door-pass"}},
	} {
		if err := g.metas.Save(m, auth.HashPassword); err != nil {
			t.Fatal(err)
		}
	}
	g.user("bob", "/甲/公开")
	bob, admin := g.login("bob"), g.login("admin")
	if got := hits(bob, "type=video&sort=name"); got != "/一.mp4" {
		t.Fatalf("只应该看到自己能看的：%s", got)
	}
	_, out := bob.do("GET", "/api/v1/fs/search?scope=/&type=video", nil)
	h := out["hits"].([]any)[0].(map[string]any)
	dir := out["dirs"].(map[string]any)["/"].(map[string]any)
	perms := []string{}
	for _, p := range dir["perms"].([]any) {
		perms = append(perms, p.(string))
	}
	if h["sign"] == nil || dir["write"] != false || strings.Join(perms, ",") != "rename,read" || len(out["dirs"].(map[string]any)) != 1 {
		t.Fatalf("权限不对：%v %v", h, out["dirs"])
	}
	if got := hits(admin, "type=video&sort=name&scope=/甲"); strings.Count(got, ",") != 3 {
		t.Fatalf("管理员应该都看得到：%s", got)
	}

	// 后台任务搬走、改名之后，索引跟着走，不用重建；文件名变了也搜得到。
	g.runTask(admin, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/公开/上锁"}, "dst": "/乙"})
	if got := hits(admin, "q=二.mp4"); got != "/乙/上锁/二.mp4" {
		t.Errorf("移动之后索引没跟上：%s", got)
	}
	g.runTask(admin, "/api/v1/fs/batch-rename", map[string]any{"dir": "/乙", "pairs": []map[string]string{{"from": "三.mp4", "to": "第三集.mp4"}}})
	if got := hits(admin, "q=第三集"); got != "/乙/第三集.mp4" {
		t.Errorf("改名之后搜不到新名字：%s", got)
	}
	if got := hits(admin, "q=三.mp4&scope=/乙"); got != "" {
		t.Errorf("旧名字应该搜不到了：%s", got)
	}
}
