package sftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/tsienwan/lumibox/internal/driver"
)

type testEnv struct{ cfg Config }

func (e testEnv) Config(dst any) error {
	b, _ := json.Marshal(e.cfg)
	return json.Unmarshal(b, dst)
}
func (testEnv) SaveSecret(string, string) error { return nil }
func (testEnv) HTTP() *http.Client              { return http.DefaultClient }
func (testEnv) Logger() *slog.Logger            { return slog.Default() }
func (testEnv) Limits() driver.Limits           { return driver.Limits{UploadConcurrency: 1} }

func TestJoinRoot(t *testing.T) {
	for _, c := range []struct{ root, in, want string }{
		{"/srv/data", "/", "/srv/data"},
		{"/srv/data", "", "/srv/data"},
		{"/srv/data", "/a/b", "/srv/data/a/b"},
		{"/srv/data", "/../../etc/passwd", "/srv/data/etc/passwd"},
		{"/srv/data", `..\..\etc`, "/srv/data/etc"},
		{"/", "/a/../b", "/b"},
	} {
		if got := joinRoot(c.root, c.in); got != c.want {
			t.Errorf("joinRoot(%q, %q) = %q，应该是 %q", c.root, c.in, got, c.want)
		}
	}
	if !isRoot("/..") || !isRoot("") || isRoot("/a") {
		t.Error("isRoot 不对")
	}
}

func TestFingerprint(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := ssh.NewPublicKey(pub)
	fp := ssh.FingerprintSHA256(key)
	for _, in := range []string{fp, " " + fp + "= ", "256 " + fp + " root@host (ED25519)"} {
		got, err := normFingerprint(in)
		if err != nil || got != fp {
			t.Errorf("normFingerprint(%q) = %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "MD5:aa:bb", "SHA256:short", strings.TrimPrefix(fp, "SHA256:")} {
		if _, err := normFingerprint(bad); err == nil {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
	if err := checkFingerprint(fp)("", nil, key); err != nil {
		t.Fatal(err)
	}
	pub2, _, _ := ed25519.GenerateKey(rand.Reader)
	key2, _ := ssh.NewPublicKey(pub2)
	if err := checkFingerprint(fp)("", nil, key2); err == nil {
		t.Fatal("指纹不同应该拒绝")
	}
}

func TestAuthMethods(t *testing.T) {
	if _, err := authMethods("", "", ""); err == nil {
		t.Fatal("密码和私钥都没有时应该报错")
	}
	if _, err := authMethods("", "not a key", ""); err == nil {
		t.Fatal("坏私钥应该报错")
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte("phrase"))
	if err != nil {
		t.Fatal(err)
	}
	enc := string(pem.EncodeToMemory(blk))
	if _, err := authMethods("", enc, ""); err == nil || !strings.Contains(err.Error(), "口令") {
		t.Fatalf("有口令的私钥没填口令应该提示：%v", err)
	}
	if _, err := authMethods("", enc, "wrong"); err == nil {
		t.Fatal("口令错误应该报错")
	}
	if m, err := authMethods("pw", enc, "phrase"); err != nil || len(m) != 3 {
		t.Fatalf("私钥加密码应该有三种方式：%v %v", len(m), err)
	}
}

func TestMapErr(t *testing.T) {
	if !errors.Is(mapErr(&fs.PathError{Op: "stat", Path: "x", Err: fs.ErrNotExist}), driver.ErrNotFound) {
		t.Error("不存在应该映射成 ErrNotFound")
	}
	if !errors.Is(mapErr(fs.ErrExist), driver.ErrExists) {
		t.Error("已存在应该映射成 ErrExists")
	}
	if !isConnErr(io.EOF) || !isConnErr(sftp.ErrSSHFxConnectionLost) || isConnErr(fs.ErrNotExist) || isConnErr(nil) {
		t.Error("isConnErr 不对")
	}
}

// testServer 是进程内的 SSH + SFTP 服务端，服务真实文件系统；kill 断开所有连接，用来测重连。
type testServer struct {
	addr string
	fp   string
	mu   sync.Mutex
	nets []net.Conn
}

func (s *testServer) kill() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.nets {
		c.Close()
	}
	s.nets = nil
}

// newServer 起一个服务端。给了 h 时用它代替真实的文件系统。
func newServer(t *testing.T, password string, h ...sftp.Handlers) *testServer {
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) == password {
			return nil, nil
		}
		return nil, errors.New("bad password")
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	srv := &testServer{addr: ln.Addr().String(), fp: ssh.FingerprintSHA256(signer.PublicKey())}
	t.Cleanup(srv.kill)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			srv.mu.Lock()
			srv.nets = append(srv.nets, nc)
			srv.mu.Unlock()
			go serveConn(nc, cfg, h)
		}
	}()
	return srv
}

func serveConn(nc net.Conn, cfg *ssh.ServerConfig, h []sftp.Handlers) {
	_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		nc.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		if nch.ChannelType() != "session" {
			nch.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				ok := r.Type == "subsystem" && len(r.Payload) > 4 && string(r.Payload[4:]) == "sftp"
				r.Reply(ok, nil)
				if ok {
					go func() {
						if len(h) > 0 {
							sftp.NewRequestServer(ch, h[0]).Serve()
						} else if s, err := sftp.NewServer(ch); err == nil {
							s.Serve()
						}
						ch.Close()
					}()
				}
			}
		}()
	}
}

func TestSFTPRoundTrip(t *testing.T) {
	ctx := context.Background()
	srv := newServer(t, "pw-for-test")
	host, port, _ := net.SplitHostPort(srv.addr)
	pn, _ := strconv.Atoi(port)
	base := t.TempDir()
	root := filepath.Join(base, "root")
	os.Mkdir(root, 0o755)
	os.WriteFile(filepath.Join(base, "outside.txt"), []byte("secret"), 0o644)
	// 服务端把 Windows 盘符路径表示成 /C:/...，不加前缀会被当作相对路径。
	remoteRoot := "/" + strings.TrimPrefix(filepath.ToSlash(root), "/")
	cfg := Config{Host: host, Port: pn, Username: "u", Password: "pw-for-test", Root: remoteRoot, Fingerprint: srv.fp}

	// 指纹不对、密码不对都要连不上。
	bad := cfg
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewPublicKey(pub)
	bad.Fingerprint = ssh.FingerprintSHA256(k)
	if err := (&SFTP{}).Init(ctx, testEnv{bad}); err == nil || !strings.Contains(err.Error(), "指纹") {
		t.Fatalf("指纹不对应该拒绝：%v", err)
	}
	bad = cfg
	bad.Password = "wrong"
	if err := (&SFTP{}).Init(ctx, testEnv{bad}); err == nil || !strings.Contains(err.Error(), "登录失败") {
		t.Fatalf("密码不对应该失败：%v", err)
	}

	s := &SFTP{}
	if err := s.Init(ctx, testEnv{cfg}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.Mkdir(ctx, driver.Ref{Path: "/"}, "文档"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mkdir(ctx, driver.Ref{Path: "/"}, "文档"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重复建目录应该报已存在：%v", err)
	}
	content := "hello, sftp"
	if _, err := s.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "a.txt", Size: int64(len(content)), Reader: strings.NewReader(content)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "a.txt", Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该报已存在：%v", err)
	}
	if _, err := s.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "b.txt", Reader: strings.NewReader("old")}); err != nil {
		t.Fatal(err)
	}
	if e, err := s.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "b.txt", Overwrite: true, Reader: strings.NewReader("new!")}); err != nil || e.Size != 4 {
		t.Fatalf("覆盖上传失败：%+v %v", e, err)
	}
	ents, err := s.List(ctx, driver.Ref{Path: "/文档"})
	if err != nil || len(ents) != 2 {
		t.Fatalf("列目录不对（临时文件不该留下）：%+v %v", ents, err)
	}

	// 服务端断开所有连接后，下一次操作自动重连。
	srv.kill()
	link, err := s.Open(ctx, driver.Ref{Path: "/文档/a.txt"}, driver.OpenOptions{})
	if err != nil || link.Reader == nil || link.Size != int64(len(content)) {
		t.Fatalf("重连后打开文件失败：%+v %v", link, err)
	}
	rc, err := link.Reader.ReadRange(ctx, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "sftp" {
		t.Fatalf("按范围读取不对：%q", b)
	}

	if _, err := s.Rename(ctx, driver.Ref{Path: "/文档/a.txt"}, "b.txt"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改名到已存在的名字应该报已存在：%v", err)
	}
	if _, err := s.Rename(ctx, driver.Ref{Path: "/文档/a.txt"}, "c.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mkdir(ctx, driver.Ref{Path: "/"}, "归档"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Move(ctx, driver.Ref{Path: "/文档/c.txt"}, driver.Ref{Path: "/归档"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, driver.Ref{Path: "/归档/c.txt"}); err != nil {
		t.Fatal(err)
	}
	// .. 逃不出根路径。
	if _, err := s.Stat(ctx, driver.Ref{Path: "/../outside.txt"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不应该看到根路径外的文件：%v", err)
	}
	if err := s.Remove(ctx, driver.Ref{Path: "/.."}); err == nil {
		t.Fatal("不应该能删除根目录")
	}
	if err := s.Remove(ctx, driver.Ref{Path: "/文档"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, driver.Ref{Path: "/文档"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应该不存在：%v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "outside.txt")); err != nil {
		t.Fatal("根路径外的文件被动了")
	}
}

// atEOF 读完 r 之后调用 then，再报告读完：像取消和读到结尾赶在了一起。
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

// refuse 对 a.txt 拒绝一种操作。
type refuse struct {
	sftp.FileCmder
	method string
}

func (c refuse) Filecmd(r *sftp.Request) error {
	if r.Method == c.method && (r.Filepath == "/a.txt" || r.Target == "/a.txt") {
		return sftp.ErrSSHFxPermissionDenied
	}
	return c.FileCmder.Filecmd(r)
}

// 换文件的那几步里取消、出错：总要留下一份完整的内容，不完整的不能换上去。
func TestPutReplace(t *testing.T) {
	const tmp = ".lumibox-upload-"
	// 服务器不支持一步覆盖时，驱动要先删旧文件再改名。
	if err := sftp.SetSFTPExtensions(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sftp.SetSFTPExtensions("hardlink@openssh.com", "posix-rename@openssh.com", "statvfs@openssh.com")
	})
	for _, c := range []struct {
		name, refuse string
		eof          bool
		want         string // 最后目录里有什么，临时文件只看前缀
	}{
		{name: "正常", want: "a.txt=3"},
		{name: "读完时已经取消", eof: true, want: "a.txt=5"},
		{name: "不让删旧文件", refuse: "Remove", want: "a.txt=5"},
		{name: "改名被拒绝", refuse: "Rename", want: tmp + "=3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := sftp.InMemHandler()
			cmd := &refuse{FileCmder: h.FileCmd}
			h.FileCmd = cmd
			srv := newServer(t, "pw-for-test", h)
			host, port, _ := net.SplitHostPort(srv.addr)
			pn, _ := strconv.Atoi(port)
			s := &SFTP{}
			if err := s.Init(context.Background(), testEnv{Config{Host: host, Port: pn, Username: "u", Password: "pw-for-test", Root: "/", Fingerprint: srv.fp}}); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			dir := driver.Ref{Path: "/"}
			if _, err := s.Put(context.Background(), dir, driver.Upload{Name: "a.txt", Reader: strings.NewReader("old..")}); err != nil {
				t.Fatal(err)
			}
			cmd.method = c.refuse
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var body io.Reader = strings.NewReader("new")
			if c.eof {
				body = atEOF{body, cancel}
			}
			_, err := s.Put(ctx, dir, driver.Upload{Name: "a.txt", Size: -1, Reader: body, Overwrite: true})
			ents, lerr := s.List(context.Background(), dir)
			if lerr != nil {
				t.Fatal(lerr)
			}
			var got []string
			left := ""
			for _, e := range ents {
				show := e.Name
				if strings.HasPrefix(e.Name, tmp) {
					left, show = e.Name, tmp
				}
				got = append(got, fmt.Sprintf("%s=%d", show, e.Size))
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("目录里应该是 %q，得到 %q", c.want, got)
			}
			if (err == nil) != (c.name == "正常") || left != "" && !strings.Contains(err.Error(), left) {
				t.Errorf("留下的是 %q，错误是 %v", left, err)
			}
		})
	}
}
