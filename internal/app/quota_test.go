package app

import (
	"strconv"
	"testing"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 存储的额度设置：保存后能读回来；只换图标这类不带额度的修改不会把它清掉；用量接口只查设了“显示用量”的存储。
func TestStorageQuota(t *testing.T) {
	g := newGW(t)
	list, _ := g.fs.ListStorages()
	var id int64
	var st vfs.StorageView
	for _, s := range list {
		if s.MountPath == "/甲" {
			id, st = s.ID, s
		}
	}
	in := vfs.StorageInput{MountPath: st.MountPath, Driver: st.Driver, Config: st.Config, CacheTTL: 0,
		Quota: &vfs.Quota{Show: true, Capacity: 10 << 30, ClassA: -5}}
	v, err := g.fs.UpdateStorage(g.ctx, id, in)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Quota.Show || v.Quota.Capacity != 10<<30 || v.Quota.ClassA != 0 {
		t.Fatalf("额度没存对：%+v", v.Quota)
	}
	in.Quota, in.Icon = nil, "photo"
	if v, _ = g.fs.UpdateStorage(g.ctx, id, in); !v.Quota.Show || v.Quota.Capacity != 10<<30 {
		t.Fatalf("不带额度的修改不应该清掉额度：%+v", v.Quota)
	}

	admin := g.login("admin")
	code, out := admin.do("GET", "/api/v1/admin/storages/usage", nil)
	if code != 200 {
		t.Fatalf("查用量失败：%d", code)
	}
	if len(out) != 1 {
		t.Fatalf("只应该查设了显示用量的存储：%v", out)
	}
	rep, _ := out[strconv.FormatInt(id, 10)].(map[string]any)
	if rep == nil || rep["supported"] != false {
		t.Fatalf("本地存储不报告用量：%v", out)
	}
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	if code, _ := g.login("bob").do("GET", "/api/v1/admin/storages/usage", nil); code != 403 {
		t.Fatalf("普通用户不能查用量：%d", code)
	}
}
