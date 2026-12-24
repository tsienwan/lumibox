package ftp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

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

// fakeServer 是一个只够上传、覆盖、列目录用的 FTP 服务器，文件放在内存里。onDelete 在收到 DELE 时先调用。
type fakeServer struct {
	mu       sync.Mutex
	files    map[string]string
	onDelete func(name string)
}

func (s *fakeServer) serve(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.talk(c)
		}
	}()
	return l.Addr().String()
}

func (s *fakeServer) talk(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(line string) { fmt.Fprintf(c, "%s\r\n", line) }
	var data net.Listener
	var from string
	say("220 ok")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch verb {
		case "USER":
			say("331 ok")
		case "PASS":
			say("230 ok")
		case "FEAT":
			say("211-Features:\r\n MLST type*;size*;modify*;\r\n211 End")
		case "PWD":
			say(`257 "/"`)
		case "CWD":
			say("250 ok")
		case "EPSV":
			if data, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
				return
			}
			_, port, _ := net.SplitHostPort(data.Addr().String())
			say("229 ok (|||" + port + "|)")
		case "MLSD", "STOR":
			say("150 ok")
			d, err := data.Accept()
			data.Close()
			if err != nil {
				return
			}
			if verb == "STOR" {
				b, _ := io.ReadAll(d)
				s.mu.Lock()
				s.files[path.Base(arg)] = string(b)
				s.mu.Unlock()
			} else {
				s.mu.Lock()
				for name, body := range s.files {
					fmt.Fprintf(d, "type=file;size=%d;modify=20260101000000; %s\r\n", len(body), name)
				}
				s.mu.Unlock()
			}
			d.Close()
			say("226 ok")
		case "DELE":
			if s.onDelete != nil {
				s.onDelete(path.Base(arg))
			}
			s.mu.Lock()
			delete(s.files, path.Base(arg))
			s.mu.Unlock()
			// 取消时要是会断开连接，这时就断了：等一小会儿，让断开先发生。
			c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			if _, err := r.Peek(1); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
				return
			}
			c.SetReadDeadline(time.Time{})
			say("250 ok")
		case "RNFR":
			from = path.Base(arg)
			say("350 ok")
		case "RNTO":
			s.mu.Lock()
			s.files[path.Base(arg)] = s.files[from]
			delete(s.files, from)
			s.mu.Unlock()
			say("250 ok")
		case "QUIT":
			say("221 ok")
			return
		default:
			say("200 ok")
		}
	}
}

// testEnv 只提供配置，别的用不到。
type testEnv struct {
	driver.Env
	conf []byte
}

func (e testEnv) Config(dst any) error { return json.Unmarshal(e.conf, dst) }

// 覆盖上传时，在删掉旧文件和改名之间取消：要换完，不能新旧两份都没有，也不能留下临时文件。
func TestPutCancelWhileReplacing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &fakeServer{files: map[string]string{"a.txt": "old"}, onDelete: func(name string) {
		if name == "a.txt" {
			cancel()
		}
	}}
	conf, _ := json.Marshal(map[string]any{"address": s.serve(t), "root": "/"})
	f := &FTP{}
	if err := f.Init(context.Background(), testEnv{conf: conf}); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "a.txt", Size: 3, Reader: strings.NewReader("new"), Overwrite: true})
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.files) != 1 || s.files["a.txt"] != "new" {
		t.Fatalf("目录里应该只有换好的 a.txt：%q", s.files)
	}
}

// 登录到一半服务器断开的，要报错，不能崩溃：取消之后换一条新连接清理临时文件时也会走到这里。
func TestLoginHangUp(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if c, err := l.Accept(); err == nil {
			fmt.Fprint(c, "220 ok\r\n")
			bufio.NewReader(c).ReadString('\n')
			c.Close()
		}
	}()
	conf, _ := json.Marshal(map[string]any{"address": l.Addr().String()})
	if err := (&FTP{}).Init(context.Background(), testEnv{conf: conf}); err == nil {
		t.Error("应该登录失败")
	}
}
