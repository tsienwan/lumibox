package app

import (
	"net/url"
	"path"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/photo"
)

type photosReply struct {
	raw   map[string]any
	taken map[string]float64 // 路径 → 拍摄时间，没有时是 0
}

func (r photosReply) names() []string {
	out := []string{}
	for p := range r.taken {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// photos 一直问到走完目录、读完拍摄时间，再取一份完整的。
func (g *gwEnv) photos(c *client, dir, extra string) photosReply {
	g.t.Helper()
	q := "/api/v1/fs/photos?path=" + url.QueryEscape(dir)
	for range 200 {
		code, r := c.do("GET", q+extra, nil)
		if code != 200 {
			g.t.Fatalf("取照片失败：%d %v", code, r)
		}
		extra = ""
		if r["scanning"] == false && r["reading"] == 0.0 && r["items"] != nil {
			out := photosReply{r, map[string]float64{}}
			dirs := r["dirs"].([]any)
			for _, x := range r["items"].([]any) {
				if it, ok := x.([]any); ok {
					out.taken[path.Join(dir, dirs[int(it[0].(float64))].(string), it[1].(string))] = it[4].(float64)
				}
			}
			return out
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.t.Fatal("照片一直没有读完")
	return photosReply{}
}

func TestPhotos(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Delete)
	g.rule("/甲/只能看", "deny", access.Read)
	g.rule("/甲/不给看", "deny", access.List, access.Read)
	for _, d := range []string{"家人", "家人/2023", "只能看", "不给看", "锁", ".thumbs"} {
		g.fs.Mkdir(g.ctx, path.Dir("/甲/"+d), path.Base(d))
		g.put("/甲/"+d, "a.jpg", photoFile("2023:05:01 08:00:00"))
	}
	g.put("/甲", "说明.txt", "文字")
	g.put("/甲", "截图.png", "没有拍摄时间")
	g.put("/甲", "片子.mp4", "认不出")
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.metas.Save(meta.Meta{Path: "/甲/家人/2023", Hide: &meta.Field[[]string]{Value: []string{"^b"}}}, auth.HashPassword)
	g.put("/甲/家人/2023", "b.jpg", photoFile("2023:06:01 08:00:00"))

	bob, admin := g.login("bob"), g.login("admin")
	at := float64(time.Date(2023, 5, 1, 8, 0, 0, 0, time.UTC).Unix())
	r := g.photos(bob, "/甲", "")
	want := map[string]float64{"/甲/家人/a.jpg": at, "/甲/家人/2023/a.jpg": at, "/甲/只能看/a.jpg": 0, "/甲/截图.png": 0, "/甲/片子.mp4": 0}
	if len(r.taken) != len(want) {
		t.Fatalf("内容不对：%v", r.names())
	}
	for p, v := range want {
		if got, ok := r.taken[p]; !ok || got != v {
			t.Fatalf("%s 的拍摄时间应该是 %v：%v %v", p, v, got, ok)
		}
	}
	// 管理员能看到更多，结果各存各的。
	if n := len(g.photos(admin, "/甲", "").taken); n != 8 {
		t.Fatalf("管理员应该看到 8 个：%d", n)
	}

	// 带着上次的号来问，只给新的。
	q := "/api/v1/fs/photos?path=" + url.QueryEscape("/甲") + "&gen=" + strconv.Itoa(int(r.raw["gen"].(float64)))
	if code, x := bob.do("GET", q+"&seq=0", nil); code != 200 || x["items"] != nil || len(x["taken"].([]any)) != 2 {
		t.Fatalf("应该只给新读到的 2 张：%d %v", code, x)
	}
	if code, x := bob.do("GET", q+"&seq=999", nil); code != 200 || len(x["taken"].([]any)) != 0 {
		t.Fatalf("没有新的了：%d %v", code, x)
	}

	// 权限收回之后，已经有的结果里也马上看不到。
	g.rule("/甲/家人/2023", "deny", access.List)
	if r := g.photos(bob, "/甲", ""); slices.Contains(r.names(), "/甲/家人/2023/a.jpg") {
		t.Fatal("没有权限的不能再出现")
	}

	// 删掉一个，正在看的结果里就没有了；刷新能看到新放进来的。
	if code, x := bob.do("POST", "/api/v1/fs/remove", map[string]any{"paths": []string{"/甲/截图.png"}}); code != 200 {
		t.Fatalf("删除失败：%d %v", code, x)
	}
	if r := g.photos(bob, "/甲", ""); slices.Contains(r.names(), "/甲/截图.png") {
		t.Fatal("删掉的还在")
	}
	g.put("/甲/家人", "c.jpg", photoFile("2024:01:01 00:00:00"))
	if r := g.photos(bob, "/甲", "&refresh=1"); r.taken["/甲/家人/c.jpg"] == 0 {
		t.Fatalf("刷新后应该有新的：%v", r.names())
	}

	for p, code := range map[string]int{"/乙": 403, "/甲/锁": 403, "/甲/说明.txt": 400, "/甲/没有": 404} {
		if got, _ := bob.do("GET", "/api/v1/fs/photos?path="+url.QueryEscape(p), nil); got != code {
			t.Fatalf("%s 应该是 %d：%d", p, code, got)
		}
	}
	if code, _ := newClient(t, g.ts.URL).do("GET", "/api/v1/fs/photos?path=/", nil); code != 401 {
		t.Fatalf("没登录应该是 401：%d", code)
	}
}

func TestPhotoTimes(t *testing.T) {
	db, err := OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ts := photo.Times{DB: db}
	keys, in := []photo.Key{}, map[photo.Key]photo.Time{}
	for i := range 1000 {
		k := photo.KeyOf("/甲/"+strconv.Itoa(i), int64(i), 1)
		keys = append(keys, k)
		if i%2 == 0 {
			in[k] = photo.Time{Sec: int64(i), Wall: i%4 == 0}
		}
	}
	if err := ts.Put(in); err != nil {
		t.Fatal(err)
	}
	db.Exec(`UPDATE photo_times SET seen = 1 WHERE taken < 100`)
	ts.Prune()
	got, err := ts.Get(keys)
	if err != nil || len(got) != 450 || got[keys[200]] != (photo.Time{Sec: 200, Wall: true}) || got[keys[202]].Wall {
		t.Fatalf("取出来的不对：%d %v", len(got), err)
	}
}
