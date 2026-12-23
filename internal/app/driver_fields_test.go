package app

import (
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 表单按字段类型画控件：类型写错了只会退回普通文本框，页面上看不出来，所以在这里拦住。
// 要填网盘里的目录的字段必须是能在目录树里选的类型。
func TestDriverFieldTypes(t *testing.T) {
	known := map[string]bool{"string": true, "number": true, "bool": true, "select": true, "text": true, "dir": true, "dirs": true}
	got := map[string]string{}
	for _, d := range driver.All() {
		for _, f := range driver.Fields(d.Config) {
			if !known[f.Type] {
				t.Errorf("%s 的 %s：表单不认识类型 %q", d.Slug, f.Name, f.Type)
			}
			if f.Type == "dir" || f.Type == "dirs" {
				got[d.Slug+"."+f.Name] = f.Type
			}
		}
	}
	if len(got) != 2 || got["crypt.remote"] != "dir" || got["alias.paths"] != "dirs" {
		t.Errorf("在目录树里选的字段不对：%v", got)
	}
}
