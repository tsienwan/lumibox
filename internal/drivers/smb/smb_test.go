package smb

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/cloudsoda/go-smb2"

	"github.com/tsienwan/lumibox/internal/driver"
)

func TestNormAddr(t *testing.T) {
	for in, want := range map[string]string{
		"nas.example.com":         "nas.example.com:445",
		"192.0.2.10:1445":         "192.0.2.10:1445",
		`\\nas.example.com\`:      "nas.example.com:445",
		"smb://nas.example.com/":  "nas.example.com:445",
		"[2001:db8::2]":           "[2001:db8::2]:445",
		"[2001:db8::2]:445":       "[2001:db8::2]:445",
		" nas.example.com:139   ": "nas.example.com:139",
	} {
		if got, err := normAddr(in); err != nil || got != want {
			t.Errorf("normAddr(%q) = %q %v，应该是 %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "nas.example.com/share", "u@nas.example.com", "nas.example.com:0", "a b"} {
		if _, err := normAddr(bad); err == nil {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
}

func TestSharePath(t *testing.T) {
	for _, c := range []struct{ root, in, want string }{
		{"/", "/", ""},
		{"/", "", ""},
		{"/", "/a/b", "a/b"},
		{"/data", "/", "data"},
		{"/data", "/../../x", "data/x"},
		{"/data", `..\..\x`, "data/x"},
		{cleanPath(`\data\..\..\其他`), "/a", "其他/a"},
	} {
		if got := sharePath(c.root, c.in); got != c.want {
			t.Errorf("sharePath(%q, %q) = %q，应该是 %q", c.root, c.in, got, c.want)
		}
	}
}

func TestMapErr(t *testing.T) {
	if !errors.Is(mapErr(&os.PathError{Op: "stat", Path: "x", Err: os.ErrNotExist}), driver.ErrNotFound) {
		t.Error("不存在应该映射成 ErrNotFound")
	}
	if !errors.Is(mapErr(&os.PathError{Op: "mkdir", Path: "x", Err: os.ErrExist}), driver.ErrExists) {
		t.Error("已存在应该映射成 ErrExists")
	}
	if !errors.Is(mapErr(&os.LinkError{Op: "rename", Err: &smb2.ResponseError{Code: statusObjectNameCollide}}), driver.ErrExists) {
		t.Error("改名冲突应该映射成 ErrExists")
	}
	if err := mapErr(&smb2.ResponseError{Code: statusAccessDenied}); err == nil || !strings.Contains(err.Error(), "拒绝") {
		t.Errorf("没有权限应该有说明：%v", err)
	}
	// 库把“拒绝访问”换成了 fs.ErrPermission，覆盖只读的、正被别人打开的文件时就是它。
	if err := mapErr(&os.LinkError{Op: "rename", Err: os.ErrPermission}); err == nil || !strings.Contains(err.Error(), "拒绝") {
		t.Errorf("没有权限应该有说明：%v", err)
	}
	if !strings.Contains(loginErr(&smb2.ResponseError{Code: statusLogonFailure}).Error(), "用户名或密码") {
		t.Error("登录失败应该提示用户名或密码")
	}
	if mapErr(nil) != nil {
		t.Error("nil 应该还是 nil")
	}
	if isConnErr(&os.PathError{Err: fs.ErrNotExist}) || isConnErr(&smb2.ResponseError{Code: statusAccessDenied}) || isConnErr(nil) {
		t.Error("服务器的回答不算连接错误")
	}
	if !isConnErr(&smb2.TransportError{Err: io.EOF}) || !isConnErr(fmt.Errorf("x: %w", io.ErrUnexpectedEOF)) {
		t.Error("传输错误应该算连接错误")
	}
}

func TestValidName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b", "a\nb"} {
		if validName(bad) == nil {
			t.Errorf("%q 应该不合法", bad)
		}
	}
	if validName("报告.docx") != nil {
		t.Error("正常名字应该合法")
	}
}
