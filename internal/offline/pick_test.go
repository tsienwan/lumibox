package offline

import (
	"strings"
	"testing"
)

func TestPick(t *testing.T) {
	magnet := Source{URL: "Magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}
	torrent := Source{Torrent: []byte("d4:infodee")}
	page := Source{URL: "https://example.com/a.iso"}
	odd := Source{URL: "https://example.com/100%"} // 不规范的地址也按普通网址算
	seed := Source{URL: "https://example.com/dl/A.TORRENT?key=1"}
	for _, c := range []struct {
		what, want, def, on string // on 是启用了的工具，空格分隔
		src                 Source
		pick, err           string
	}{
		{"默认的下得了就用默认的", "", "http", "http aria2", page, "http", ""},
		{"默认的下得了就用默认的", "", "transmission", "http aria2 qbittorrent transmission", magnet, "transmission", ""},
		{"内置下载下不了磁力链", "", "http", "http qbittorrent", magnet, "qbittorrent", ""},
		{"内置下载下不了种子文件", "", "http", "http transmission", torrent, "transmission", ""},
		{"BT 工具下不了普通网址", "", "qbittorrent", "http qbittorrent", page, "http", ""},
		{"BT 工具下不了普通网址", "", "transmission", "aria2 transmission", odd, "aria2", ""},
		{"种子的地址 BT 工具下得了", "", "qbittorrent", "http qbittorrent", seed, "qbittorrent", ""},
		{"种子的地址内置下载也下得了（存成种子文件）", "", "http", "http qbittorrent", seed, "http", ""},
		{"aria2 两种都行", "", "aria2", "http aria2 qbittorrent", magnet, "aria2", ""},
		{"没设默认的", "", "", "http qbittorrent", magnet, "qbittorrent", ""},
		{"默认的没启用", "", "qbittorrent", "http aria2", magnet, "aria2", ""},
		{"没有能下磁力链的", "", "http", "http", magnet, "", "启用 qBittorrent、aria2 或 Transmission"},
		{"没有能下种子文件的", "", "http", "http", torrent, "", "启用 qBittorrent、aria2 或 Transmission"},
		{"没有能下普通网址的", "", "qbittorrent", "qbittorrent transmission", page, "", "启用内置下载或 aria2"},
		{"一个都没启用", "", "", "", page, "", "启用内置下载或 aria2"},
		{"指明了的照指明的", "qbittorrent", "http", "http qbittorrent", page, "qbittorrent", ""},
		{"指明了的照指明的，下不了也不换", "http", "qbittorrent", "http qbittorrent", magnet, "http", ""},
		{"指明了但没启用", "aria2", "http", "http qbittorrent", magnet, "", "这个下载工具没有启用"},
		{"指明了不认识的", "wget", "http", "http wget", page, "", "不认识的下载工具"},
	} {
		on := map[string]bool{}
		for _, s := range strings.Fields(c.on) {
			on[s] = true
		}
		got, err := Pick(c.want, c.def, on, c.src)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s：应该报“%s”，得到 %q %v", c.what, c.err, got.Slug, err)
			}
			continue
		}
		if err != nil || got.Slug != c.pick {
			t.Errorf("%s：应该选 %s，得到 %q %v", c.what, c.pick, got.Slug, err)
		}
	}
}
