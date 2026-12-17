package vfs

import (
	"testing"
	"time"
)

// 授权结果只能用一次、只能给同一种存储用、过期作废；合并时覆盖表单里的同名字段。
func TestApplyAuth(t *testing.T) {
	m := &Manager{}
	m.auths.m = map[string]pendingAuth{
		"h1":  {driver: "quark-open", fields: map[string]string{"refresh_token": "rt", "device_id": "dev"}, expires: time.Now().Add(time.Minute)},
		"old": {driver: "quark-open", fields: map[string]string{"refresh_token": "rt"}, expires: time.Now().Add(-time.Second)},
	}
	if got, err := m.applyAuth("quark-open", "", map[string]any{"a": "b"}); err != nil || got["a"] != "b" {
		t.Fatalf("没有授权编号时原样返回：%v %v", got, err)
	}
	if _, err := m.applyAuth("baidu", "h1", nil); err == nil {
		t.Fatal("换了存储类型不能用")
	}
	if _, err := m.applyAuth("quark-open", "h1", nil); err == nil {
		t.Fatal("试过一次（哪怕失败）就作废")
	}
	m.auths.m["h2"] = pendingAuth{driver: "quark-open", fields: map[string]string{"refresh_token": "rt", "device_id": "dev"}, expires: time.Now().Add(time.Minute)}
	got, err := m.applyAuth("quark-open", "h2", map[string]any{"app_id": "x", "refresh_token": ""})
	if err != nil || got["refresh_token"] != "rt" || got["device_id"] != "dev" || got["app_id"] != "x" {
		t.Fatalf("应该合并进配置：%v %v", got, err)
	}
	if _, err := m.applyAuth("quark-open", "h2", nil); err == nil {
		t.Fatal("只能用一次")
	}
	if _, err := m.applyAuth("quark-open", "old", nil); err == nil {
		t.Fatal("过期的不能用")
	}
}
