package ftp

import (
	"errors"
	"io"
	"net"
	"net/textproto"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

func TestNormAddr(t *testing.T) {
	for in, want := range map[string][2]string{
		"ftp.example.com":         {"ftp.example.com:21", "ftp.example.com"},
		" ftp.example.com:2121 ":  {"ftp.example.com:2121", "ftp.example.com"},
		"ftp://192.0.2.10/":       {"192.0.2.10:21", "192.0.2.10"},
		"[2001:db8::1]:990":       {"[2001:db8::1]:990", "2001:db8::1"},
		"ftp.example.com:21":      {"ftp.example.com:21", "ftp.example.com"},
		"ftp://ftp.example.com:1": {"ftp.example.com:1", "ftp.example.com"},
	} {
		addr, host, err := normAddr(in)
		if err != nil || addr != want[0] || host != want[1] {
			t.Errorf("normAddr(%q) = %q %q %v", in, addr, host, err)
		}
	}
	for _, bad := range []string{"", "ftp.example.com:0", "ftp.example.com:99999", "user@ftp.example.com", "ftp.example.com/dir", "a b"} {
		if _, _, err := normAddr(bad); err == nil {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
}

func TestJoinRoot(t *testing.T) {
	for _, c := range []struct{ root, in, want string }{
		{"/pub", "/", "/pub"},
		{"/pub", "/a/b", "/pub/a/b"},
		{"/pub", "/../../etc", "/pub/etc"},
		{"/pub", `..\x`, "/pub/x"},
		{"/", "/a", "/a"},
	} {
		if got := joinRoot(c.root, c.in); got != c.want {
			t.Errorf("joinRoot(%q, %q) = %q，应该是 %q", c.root, c.in, got, c.want)
		}
	}
	if !isRoot("/../..") || isRoot("/a") {
		t.Error("isRoot 不对")
	}
}

func TestMapErr(t *testing.T) {
	if !errors.Is(mapErr(&textproto.Error{Code: 550, Msg: "No such file"}), driver.ErrNotFound) {
		t.Error("550 应该是不存在")
	}
	if !errors.Is(mapErr(&textproto.Error{Code: 450, Msg: "busy"}), driver.ErrNotFound) {
		t.Error("450 应该是不存在")
	}
	if err := mapErr(&textproto.Error{Code: 553, Msg: "bad name"}); err == nil || !strings.Contains(err.Error(), "553") {
		t.Errorf("其他应答码应该带上原文：%v", err)
	}
	if mapErr(nil) != nil {
		t.Error("nil 应该还是 nil")
	}
	if isConnErr(&textproto.Error{Code: 550}) || !isConnErr(&textproto.Error{Code: 421}) {
		t.Error("应答码 421 才算连接错误")
	}
	if !isConnErr(io.EOF) || !isConnErr(net.ErrClosed) || !isConnErr(errInvalid) || isConnErr(nil) {
		t.Error("isConnErr 不对")
	}
}

func TestValidName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a\r\nDELE x", "a\x00"} {
		if validName(bad) == nil {
			t.Errorf("%q 应该不合法", bad)
		}
	}
	if validName("报告 v1.txt") != nil {
		t.Error("正常名字应该合法")
	}
}
