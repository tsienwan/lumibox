package offline

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// 手工构造的小种子：info 字典的原始字节单独写出来，期望的 infohash 直接对它算 sha1。
const testInfo = "d6:lengthi12e4:name8:demo.txt12:piece lengthi16384e6:pieces20:abcdefghijklmnopqrste"

func testTorrent() []byte {
	return []byte("d8:announce28:http://tracker.example.com/a10:created by4:test4:info" + testInfo + "e")
}

func TestTorrentInfoHash(t *testing.T) {
	want := sha1.Sum([]byte(testInfo))
	got, err := torrentInfoHash(testTorrent())
	if err != nil {
		t.Fatal(err)
	}
	if got != hex.EncodeToString(want[:]) {
		t.Fatalf("infohash = %s, want %x", got, want)
	}
	bad := []string{"", "d4:infoi1ee", "d4:info", "l4:spame", "d4:infod3:abc", "d4:infodee" + "x", "d3:abc99999:xe"}
	for _, b := range bad {
		if _, err := torrentInfoHash([]byte(b)); err == nil {
			t.Errorf("%q 应该解析失败", b)
		}
	}
}

func TestMagnetHash(t *testing.T) {
	hexHash := "0123456789abcdef0123456789abcdef01234567"
	cases := map[string]string{
		"magnet:?xt=urn:btih:" + strings.ToUpper(hexHash) + "&dn=x": hexHash,
		"magnet:?dn=x&xt=urn:btih:AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH": hexHash,
		"magnet:?xt=urn:btmh:1220abcd":                              "",
		"https://example.com/a.torrent":                             "",
	}
	for in, want := range cases {
		if got := magnetHash(in); got != want {
			t.Errorf("magnetHash(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, info := range Registry() {
		if seen[info.Slug] {
			t.Fatalf("重复的 slug %s", info.Slug)
		}
		seen[info.Slug] = true
		var cfg any
		switch info.Slug {
		case "http":
			cfg = HTTPConfig{}
		case "aria2":
			cfg = &Aria2Config{URL: "http://192.0.2.10:6800/jsonrpc"}
		case "qbittorrent":
			cfg = QbitConfig{URL: "http://192.0.2.10:8080"}
		case "transmission":
			cfg = TransmissionConfig{URL: "http://192.0.2.10:9091"}
		}
		tool, err := info.New(cfg, nil)
		if err != nil {
			t.Fatalf("%s: %v", info.Slug, err)
		}
		if tool.Slug() != info.Slug {
			t.Fatalf("Slug() = %s, want %s", tool.Slug(), info.Slug)
		}
		if _, err := info.New(struct{}{}, nil); !errors.Is(err, errBadConfig) {
			t.Fatalf("%s: 配置类型不对时应该报错，得到 %v", info.Slug, err)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("应该有 4 个工具，得到 %d", len(seen))
	}
	if _, err := NewAria2(Aria2Config{URL: "ftp://example.com"}, nil); !errors.Is(err, errBadURL) {
		t.Fatalf("非 http 地址应该报错，得到 %v", err)
	}
	tr, _ := NewTransmission(TransmissionConfig{URL: "http://192.0.2.10:9091/"}, nil)
	if tr.url != "http://192.0.2.10:9091/transmission/rpc" {
		t.Fatalf("Transmission 地址 = %s", tr.url)
	}
}

func TestCheckSource(t *testing.T) {
	ok := []Source{{URL: "https://example.com/a.iso"}, {URL: "magnet:?xt=urn:btih:x"}, {Torrent: []byte("d")}}
	for _, s := range ok {
		if err := checkSource(s, "/tmp/x"); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := []Source{{}, {URL: "file:///etc/passwd"}, {URL: "ftp://example.com/a"}, {URL: "http:///a"}}
	for _, s := range bad {
		if err := checkSource(s, "/tmp/x"); err == nil {
			t.Errorf("%+v 应该被拒绝", s)
		}
	}
	if err := checkSource(Source{URL: "https://example.com/"}, ""); !errors.Is(err, errNoDir) {
		t.Errorf("没有目录应该报错，得到 %v", err)
	}
}

func TestBlockedAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.8.9.10", "0.0.0.0", "0.1.2.3", "255.255.255.255",
		"10.1.2.3",        // hygiene:allow
		"172.16.0.1",      // hygiene:allow
		"172.31.255.255",  // hygiene:allow
		"192.168.1.1",     // hygiene:allow
		"169.254.169.254", // hygiene:allow
		"100.64.0.1",      // hygiene:allow
		"224.0.0.1",       // hygiene:allow
		"239.255.255.250", // hygiene:allow
		"::", "::1", "fe80::1", "fe80::1%eth0", "febf::1", "fc00::1", "fd12:3456::1", "ff02::1", "fec0::1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", // hygiene:allow
		"64:ff9b::a00:1", "2002:a00:1::1", "2002:7f00:1::1",
	}
	for _, s := range blocked {
		if !blockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s 应该被拦截", s)
		}
	}
	allowed := []string{"192.0.2.10", "198.51.100.7", "203.0.113.5", "2001:db8::1", "::ffff:203.0.113.5", "64:ff9b::cb00:7105"}
	for _, s := range allowed {
		if blockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s 不应该被拦截", s)
		}
	}
	if err := ssrfControl("tcp", "127.0.0.1:80", nil); !errors.Is(err, errBlockedAddr) {
		t.Errorf("连 127.0.0.1 应该被拒绝，得到 %v", err)
	}
	if err := ssrfControl("tcp6", "[fe80::1%eth0]:80", nil); !errors.Is(err, errBlockedAddr) {
		t.Errorf("连 fe80::1 应该被拒绝，得到 %v", err)
	}
}

// waitStatus 反复查询直到 cond 满足。
func waitStatus(t *testing.T, tool Tool, handle string, cond func(Status) bool) Status {
	t.Helper()
	ctx := context.Background()
	var st Status
	for i := 0; i < 500; i++ {
		var err error
		st, err = tool.Status(ctx, handle)
		if err != nil {
			t.Fatal(err)
		}
		if cond(st) {
			return st
		}
		sleepShort()
	}
	t.Fatalf("等待超时，最后的状态：%+v", st)
	return st
}

func sleepShort() { time.Sleep(10 * time.Millisecond) }
