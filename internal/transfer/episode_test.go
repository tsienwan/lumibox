package transfer

import (
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
)

// TestParseEpisode 逐条核对 testdata/episodes.txt。那张表和 Aleph 仓库里的一样，两边认的写法才一样；只有这边在意的写在 TestParseEpisodeMore。
func TestParseEpisode(t *testing.T) {
	raw, err := os.ReadFile("testdata/episodes.txt")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		in, want, ok := strings.Cut(line, "→")
		name, title, ok2 := strings.Cut(in, "|")
		season, ep, ok3 := strings.Cut(want, "|")
		if !ok || !ok2 || !ok3 {
			t.Fatalf("第 %d 行写法不对：%s", i+1, line)
		}
		name = strings.TrimSpace(name)
		checkEpisode(t, strings.TrimSuffix(name, path.Ext(name)), strings.TrimSpace(title), strings.TrimSpace(season), strings.TrimSpace(ep))
		n++
	}
	if n < 70 {
		t.Errorf("测试表只读到 %d 条", n)
	}
}

func checkEpisode(t *testing.T, name, title, season, ep string) {
	t.Helper()
	num := func(n int) string {
		if n < 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	m := parseEpisode(name, title)
	if !m.exact && (special(name, title) || hasWord(name, title, reExtra, reExtraCn)) { // 和 episodes 里一样
		m = epMark{season: -1, ep: -1, epTo: -1}
	}
	got := num(m.ep)
	if m.epTo >= 0 {
		got += "-" + num(m.epTo)
	}
	if ep == "" && got == "" { // 认不出第几集时，季不要紧
		return
	}
	if num(m.season) != season || got != ep {
		t.Errorf("%s | %s：读出来是第 %q 季第 %q 集，应该是 %q、%q", name, title, num(m.season), got, season, ep)
	}
}

func TestParseEpisodeMore(t *testing.T) {
	for _, c := range [][4]string{
		{"Ferry.of.Stars.S01E02.1080p.WEB-DL", "群星渡口", "1", "2"},
		{"Ferry.of.Stars.S01.E02.1080p", "群星渡口", "1", "2"},
		{"Ferry.of.Stars.S01EP02", "群星渡口", "1", "2"},
		{"Ferry of Stars [S01][E02]", "群星渡口", "1", "2"},
		{"Ferry.of.Stars.s1e2", "群星渡口", "1", "2"},
		{"S01E02", "群星渡口", "1", "2"},
		{"群星渡口S01E02", "群星渡口", "1", "2"},
		{"Ferry.of.Stars.1x02.HDTV.XviD", "群星渡口", "1", "2"},
		{"Ferry of Stars Season 1 Episode 2 720p", "群星渡口", "1", "2"},
		{"Ferry.of.Stars.S00E01.1080p", "群星渡口", "0", "1"},
		{"Ferry.of.Stars.S01E05v2.1080p", "群星渡口", "1", "5"},
		{"Ferry.of.Stars.S02E105.1080p", "群星渡口", "2", "105"},
		{"Ferry.of.Stars.S01E05.2.0ch.1080p", "群星渡口", "1", "5"},
		{"86.S01E02.1080p", "86", "1", "2"},
		{"Ferry.of.Stars.2023.S01E07.2160p.DDP5.1.H.265", "群星渡口", "1", "7"},
		{"Ferry.of.Stars.S01E01-E02.1080p", "群星渡口", "1", "1-2"},
		{"Ferry.of.Stars.S01E01E02.1080p", "群星渡口", "1", "1-2"},
		{"Ferry.of.Stars.S01E01-02.1080p", "群星渡口", "1", "1-2"},
		{"Ferry.of.Stars.S01E01-S01E02.1080p", "群星渡口", "1", "1-2"},
		{"Ferry.of.Stars.S01E05-1080p", "群星渡口", "1", "5"},
		{"群星渡口 第01-02集", "群星渡口", "", "1-2"},
		{"群星渡口.E05-E06.1080p", "群星渡口", "", "5-6"},
		{"群星渡口.第二季.第五集.1080p", "群星渡口", "2", "5"},
		{"群星渡口 第2季 第05集", "群星渡口", "2", "5"},
		{"群星渡口第二季05", "群星渡口", "2", "5"},
		{"[某字幕组] 纸鸢物语 第二季 / Paper Kite Story S2 - 05 [1080p]", "纸鸢物语", "2", "5"},
		{"Paper Kite Story 2nd Season - 05 [1080p]", "纸鸢物语", "2", "5"},
		{"Paper Kite Story S01 - 04", "纸鸢物语", "1", "4"},
		{"第01集", "群星渡口", "", "1"},
		{"第十二集", "群星渡口", "", "12"},
		{"第一百零三集", "群星渡口", "", "103"},
		{"第０５集", "群星渡口", "", "5"},
		{"紙鳶物語 第05話 繁體 1080p", "纸鸢物语", "", "5"},
		{"群星渡口 第5回", "群星渡口", "", "5"},
		{"群星渡口.第05集.2023.1080p", "群星渡口", "", "5"},
		{"群星渡口 第05集 全12集", "群星渡口", "", "5"},
		{"群星渡口.EP05.2023.HD1080P", "群星渡口", "", "5"},
		{"群星渡口.E05.1080p.国语中字", "群星渡口", "", "5"},
		{"[某字幕组] 纸鸢物语 - 05 [1080p][HEVC 10bit]", "纸鸢物语", "", "5"},
		{"[某字幕组] 海路漫漫 - 1085 [1080p]", "海路漫漫", "", "1085"},
		{"[ABC-Raws] Paper Kite Story - 12 END (BD 1920x1080 x265 FLAC)", "纸鸢物语", "", "12"},
		{"[DMK][纸鸢物语][05][1080P][GB]", "纸鸢物语", "", "5"},
		{"[DMK][纸鸢物语][05v2][1080P][MP4]", "纸鸢物语", "", "5"},
		{"【某字幕组】【纸鸢物语】【12 END】【1080P】【1A2B3C4D】", "纸鸢物语", "", "12"},
		{"05", "群星渡口", "", "5"},
		{"05v2", "群星渡口", "", "5"},
		{"105", "群星渡口", "", "105"},
		{"群星渡口05", "群星渡口", "", "5"},
		{"群星渡口.05.1080p.HEVC.10bit.AAC5.1", "群星渡口", "", "5"},
		{"群星渡口.2023.05.1080p", "群星渡口", "", "5"},
		{"05集", "群星渡口", "", "5"},
		{"05 雾起", "群星渡口", "", "5"},
		{"Route.9.Stories.05.1080p", "Route 9 Stories", "", "5"},
		{"海路2 05", "海路2", "", "5"},
		{"86 - 07 [1080p]", "86", "", "7"},
		{"07.5", "群星渡口", "", ""},
		{"[某字幕组] 纸鸢物语 - 07.5 [1080p]", "纸鸢物语", "", ""},
		{"群星渡口.E07.5.1080p", "群星渡口", "", ""},
		{"2021", "群星渡口", "", ""},
		{"[1080p]", "群星渡口", "", ""},
		{"1920x1080", "群星渡口", "", ""},
		{"群星渡口.1080p.WEB-DL.H.264", "群星渡口", "", ""},
		{"群星渡口.2021.2160p.HDR10.DTS-HD.MA.7.1", "群星渡口", "", ""},
		{"Route.9.Stories.05.1080p", "九号公路", "", ""},
		{"Ferry.of.Stars.S01E05.S01E07", "群星渡口", "", ""},
		{"[DMK][纸鸢物语][01-12][1080P]", "纸鸢物语", "", ""},
		{"Ferry.of.Stars.S01-S04.Complete", "群星渡口", "", ""},
		{"群星渡口 第1-3季", "群星渡口", "", ""},
		{"群星渡口 全12集", "群星渡口", "", ""},
		{"群星夜话 第5期 1080p", "群星夜话", "", ""},
		{"群星夜话.2024.03.08.1080p", "群星夜话", "", ""},
		{"群星夜话 20240308", "群星夜话", "", ""},
		{"S2特工", "群星渡口", "", ""},
		{"Ferry of Stars Disc 1", "群星渡口", "", ""},
		{"特辑", "群星渡口", "", ""},
	} {
		checkEpisode(t, c[0], c[1], c[2], c[3])
	}
	// 文件夹名也用它认季。
	for name, want := range map[string]int{"第二季": 2, "Season 01": 1, "S03": 3, "2nd Season": 2, "S00": 0, "特典": -1, "S1-S3": -1, "S2特工": -1} {
		if got := parseSeason(name); got != want {
			t.Errorf("%s 读出来是第 %d 季，应该是 %d", name, got, want)
		}
	}
}

func TestChineseNumber(t *testing.T) {
	for s, want := range map[string]int{"十": 10, "十二": 12, "二十": 20, "二十三": 23, "两百": 200, "一百零五": 105, "一百二十": 120, "二零": 20, "〇": 0, "百": 100, "05": 5, "": 0} {
		if got := cnAtoi(s); got != want {
			t.Errorf("%s = %d，应该是 %d", s, got, want)
		}
	}
}
