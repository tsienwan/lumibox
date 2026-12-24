package ftp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/textproto"
	"os"
	"path"
	"slices"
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

// fakeServer 是一个只够上传、覆盖、列目录用的 FTP 服务器，文件放在内存里。on 在收到 DELE、RNTO 时先调用（可以为空），
// 返回值不为空时照它回答、什么也不做；返回 hangUp 时做完了不回答，直接断开。
type fakeServer struct {
	mu    sync.Mutex
	files map[string]string
	on    func(verb, name string) string
}

const hangUp = "断开"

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
		reply := ""
		if s.on != nil && (verb == "DELE" || verb == "RNTO") {
			if reply = s.on(verb, path.Base(arg)); reply != "" && reply != hangUp {
				say(reply)
				continue
			}
		}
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
			s.mu.Lock()
			_, had := s.files[path.Base(arg)]
			delete(s.files, path.Base(arg))
			s.mu.Unlock()
			if !had {
				say("550 not found")
				continue
			}
			if reply == hangUp {
				return
			}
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

// atEOF 读完 r 之后调用 then，再报告读完。
type atEOF struct {
	r    io.Reader
	then func()
}

func (a atEOF) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if err == io.EOF {
		a.then()
	}
	return n, err
}

// 换文件的那几步里取消、出错：总要留下一份完整的内容，不完整的不能换上去。
func TestPutReplace(t *testing.T) {
	const tmp = ".lumibox-upload-"
	for _, c := range []struct {
		name string
		old  bool                                    // 目录里原来有 a.txt
		on   func(verb string, cancel func()) string // 对 a.txt 的 DELE、RNTO 怎么回答
		eof  func(s *fakeServer, cancel func())      // 读到结尾的时候做什么
		want string                                  // 最后目录里有什么，临时文件只看前缀
		err  func(err error, tmp string) (ok bool)   // 为空表示应该成功
	}{
		{name: "删旧文件时取消", old: true, want: "a.txt=new", on: func(verb string, cancel func()) string {
			if verb == "DELE" {
				cancel()
			}
			return ""
		}},
		{name: "改名时取消", old: true, want: "a.txt=new", on: func(verb string, cancel func()) string {
			if verb == "RNTO" {
				cancel()
			}
			return ""
		}},
		{name: "读完时已经取消", old: true, eof: func(_ *fakeServer, cancel func()) { cancel() }, want: "a.txt=old", err: func(err error, tmp string) bool { return tmp == "" }},
		{name: "改名被拒绝", old: true, want: tmp + "=new", on: func(verb string, _ func()) string {
			if verb == "RNTO" {
				return "550 no"
			}
			return ""
		}, err: named},
		{name: "删旧文件没等到回答", old: true, want: tmp + "=new", on: func(verb string, _ func()) string { return hangUp }, err: named},
		{name: "旧文件先被别人删了，改名被拒绝", old: true, eof: func(s *fakeServer, _ func()) {
			s.mu.Lock()
			delete(s.files, "a.txt")
			s.mu.Unlock()
		}, want: tmp + "=new", on: func(verb string, _ func()) string {
			if verb == "RNTO" {
				return "550 no"
			}
			return ""
		}, err: named},
		{name: "不让删旧文件，回答和不存在一样", old: true, want: "a.txt=old", on: func(string, func()) string { return "550 no" }, err: func(err error, tmp string) bool { return tmp == "" }},
		{name: "不让删旧文件", old: true, want: "a.txt=old", on: func(string, func()) string { return "553 no" }, err: func(err error, tmp string) bool { return tmp == "" }},
		{name: "没有旧文件，改名被拒绝", want: "", on: func(string, func()) string { return "553 no" }, err: func(err error, tmp string) bool { return tmp == "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &fakeServer{files: map[string]string{}, on: func(verb, name string) string {
				if c.on == nil || name != "a.txt" {
					return ""
				}
				return c.on(verb, cancel)
			}}
			if c.old {
				s.files["a.txt"] = "old"
			}
			conf, _ := json.Marshal(map[string]any{"address": s.serve(t), "root": "/"})
			f := &FTP{}
			if err := f.Init(context.Background(), testEnv{conf: conf}); err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var body io.Reader = strings.NewReader("new")
			if c.eof != nil {
				body = atEOF{body, func() { c.eof(s, cancel) }}
			}
			_, err := f.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "a.txt", Size: -1, Reader: body, Overwrite: true})
			s.mu.Lock()
			defer s.mu.Unlock()
			var got []string
			left := ""
			for _, name := range slices.Sorted(maps.Keys(s.files)) {
				show := name
				if strings.HasPrefix(name, tmp) {
					left, show = name, tmp
				}
				got = append(got, show+"="+s.files[name])
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("目录里应该是 %q，得到 %q", c.want, s.files)
			}
			if c.err == nil && err != nil {
				t.Errorf("已经换好了，不该报错：%v", err)
			}
			if c.err != nil && (err == nil || !c.err(err, left)) {
				t.Errorf("留下的是 %q，错误是 %v", left, err)
			}
		})
	}
}

// named 要求错误里写明新内容留在哪个名字下。
func named(err error, tmp string) bool { return tmp != "" && strings.Contains(err.Error(), tmp) }
