package transfer

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const gb, mb = 1 << 30, 1 << 20

func ptr(n int) *int { return &n }

// got 把“路径 大小”写成下好的文件，大小的单位是 MB，不写是 1000。
func got(list ...string) []gotFile {
	var out []gotFile
	for _, s := range list {
		p, size, ok := strings.Cut(s, " = ")
		n := 1000
		if ok {
			n, _ = strconv.Atoi(size)
		}
		out = append(out, gotFile{p, int64(n) * mb})
	}
	return out
}

func eps(n int, format string) (out []string) {
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

func TestArrange(t *testing.T) {
	movie := &Place{Kind: "movie", Name: "雾港来信 (2021)", Label: "2160p"}
	series := func(season, to, ep int) *Place {
		p := &Place{Kind: "series", Name: "群星渡口"}
		if season >= 0 {
			p.Season = ptr(season)
		}
		if to >= 0 {
			p.SeasonTo = ptr(to)
		}
		if ep >= 0 {
			p.Episode = ptr(ep)
		}
		return p
	}
	anime := func(season, ep int) *Place {
		p := series(season, -1, ep)
		p.Name = "纸鸢物语"
		return p
	}
	labelled := func(p *Place, label string) *Place { p.Label = label; return p }
	for _, c := range []struct {
		name  string
		p     *Place
		files []gotFile
		want  []string
		taken map[string][]string
	}{
		{name: "例1 电影", p: movie, files: got("Fog.Harbor.Letters.2021/Fog.Harbor.Letters.2021.1080p.mkv = 8000", "Fog.Harbor.Letters.2021/Fog.Harbor.Letters.2021.1080p.chs.srt", "Fog.Harbor.Letters.2021/info.txt"),
			want: []string{"雾港来信 (2021).mkv", "雾港来信 (2021).chs.srt", "info.txt"}},
		{name: "例1 只有一个文件", p: movie, files: got("fog.MKV"), want: []string{"雾港来信 (2021).MKV"}},
		{name: "电影的主片说不准", p: movie, files: got("雾港来信/上.mkv = 2000", "雾港来信/下.mkv = 1800", "雾港来信/上.srt", "雾港来信/预告.mp4 = 10"),
			want: []string{"上.mkv", "下.mkv", "上.srt", "预告.mp4"}},
		{name: "电影旁边有个小的", p: movie, files: got("雾港来信/正片.mkv = 8000", "雾港来信/访谈.mkv = 3000"), want: []string{"雾港来信 (2021).mkv", "访谈.mkv"}},
		{name: "例2 剧，单集", p: series(1, -1, 7), files: got("Ferry.of.Stars.S01E07.mkv"), want: []string{"Season 01/群星渡口 S01E07.mkv"}},
		{name: "只有一个视频时照提交的", p: series(2, -1, 3), files: got("Ferry/Ferry.of.Stars.S01E07.mkv", "Ferry/Ferry.of.Stars.S01E07.ass"), want: []string{"Season 02/群星渡口 S02E03.mkv", "Season 02/群星渡口 S02E03.ass"}},
		{name: "只有一个视频，集数按文件里的", p: series(1, -1, -1), files: got("第05集.mp4"), want: []string{"Season 01/群星渡口 S01E05.mp4"}},
		{name: "例3 整季包", p: series(1, -1, -1), files: got(eps(8, "群星渡口 第一季/第%02d集.mp4")...), want: eps(8, "Season 01/群星渡口 S01E%02d.mp4")},
		{name: "例4 没写季的整套", p: series(1, -1, -1), files: got(eps(40, "群星渡口/%02d.mp4")...), want: eps(40, "Season 01/群星渡口 S01E%02d.mp4")},
		{name: "例5 多季包", p: series(1, 2, -1), files: got("Ferry.of.Stars/S01/Ferry.of.Stars.S01E01.mkv", "Ferry.of.Stars/S02/01.mkv", "Ferry.of.Stars/特辑.mkv"),
			want: []string{"Season 01/群星渡口 S01E01.mkv", "Season 02/群星渡口 S02E01.mkv", "特辑.mkv"}},
		{name: "多季包里没写季的", p: series(1, 2, -1), files: got("群星渡口/01.mkv", "群星渡口/02.mkv"), want: []string{"01.mkv", "02.mkv"}},
		{name: "没写季，按文件里的", p: series(-1, -1, -1), files: got("S02/01.mkv", "S02/02.mkv"), want: []string{"Season 02/群星渡口 S02E01.mkv", "Season 02/群星渡口 S02E02.mkv"}},
		{name: "说定了第 3 季，文件写的是另一种编法", p: series(3, -1, -1), files: got("F/F.S01E01.mkv", "F/F.S01E02.mkv"), want: []string{"Season 03/群星渡口 S03E01.mkv", "Season 03/群星渡口 S03E02.mkv"}},
		{name: "当成第 1 季，其实有两季", p: series(1, -1, -1), files: got("F/F.S01E01.mkv", "F/F.S02E01.mkv", "F/F.S00E01.mkv"),
			want: []string{"Season 01/群星渡口 S01E01.mkv", "Season 02/群星渡口 S02E01.mkv", "Season 00/群星渡口 S00E01.mkv"}},
		{name: "例6 动漫", p: anime(2, 5), files: got("[某字幕组] 纸鸢物语 S2 - 05 [1080p].mkv", "[某字幕组] 纸鸢物语 S2 - 05 [1080p].sc.ass"), want: []string{"Season 02/纸鸢物语 S02E05.mkv", "Season 02/纸鸢物语 S02E05.sc.ass"}},
		{name: "例7 动漫整季包", p: anime(1, -1), files: got(append(eps(12, "[DMK][纸鸢物语]/[DMK][纸鸢物语][%02d][1080P].mkv"), "[DMK][纸鸢物语]/[DMK][纸鸢物语][NCOP].mkv = 100", "[DMK][纸鸢物语]/[DMK][纸鸢物语][SP01].mkv", "[DMK][纸鸢物语]/SPs/01.mkv", "[DMK][纸鸢物语]/PV/02.mkv = 20")...),
			want: append(eps(12, "Season 01/纸鸢物语 S01E%02d.mkv"), "Other/[DMK][纸鸢物语][NCOP].mkv", "[DMK][纸鸢物语][SP01].mkv", "SPs/01.mkv", "PV/02.mkv")},
		{name: "例8 双集", p: series(1, -1, -1), files: got("F/Ferry.of.Stars.S01E01-E02.mkv", "F/Ferry.of.Stars.S01E03.mkv"), want: []string{"Season 01/群星渡口 S01E01-E02.mkv", "Season 01/群星渡口 S01E03.mkv"}},
		{name: "例9 特别篇", p: series(1, -1, -1), files: got("F/F.S01E01.mkv", "F/F.S00E01.mkv", "F/群星渡口 番外 01.mkv", "F/群星渡口 OVA.mkv"),
			want: []string{"Season 01/群星渡口 S01E01.mkv", "Season 00/群星渡口 S00E01.mkv", "群星渡口 番外 01.mkv", "群星渡口 OVA.mkv"}},
		{name: "例10 剧场版", p: &Place{Kind: "movie", Name: "纸鸢物语 剧场版 归途 (2022)"}, files: got("纸鸢物语 剧场版 归途 2022.mkv"), want: []string{"纸鸢物语 剧场版 归途 (2022).mkv"}},
		{name: "例11 花絮、样片", p: movie, files: got("F/Fog.Harbor.mkv = 8000", "F/sample.mkv = 60", "F/预告.mp4 = 90", "F/Extras/trailer.mkv = 50"),
			want: []string{"雾港来信 (2021).mkv", "Other/sample.mkv", "Other/预告.mp4", "Extras/trailer.mkv"}},
		{name: "片名里有 Trailer 的主片", p: &Place{Kind: "movie", Name: "Trailer Park Nights (2019)"}, files: got("T/Trailer.Park.Nights.2019.mkv = 8000", "T/Trailer.Park.Nights.sample.mkv = 60"),
			want: []string{"Trailer Park Nights (2019).mkv", "Other/Trailer.Park.Nights.sample.mkv"}},
		{name: "片名里有 Trailer 的剧", p: series(1, -1, -1), files: got("T/Trailer.Park.01.mkv", "T/Trailer.Park.02.mkv = 900"), want: []string{"Season 01/群星渡口 S01E01.mkv", "Season 01/群星渡口 S01E02.mkv"}},
		{name: "某一集的预告不顶替那一集", p: series(1, -1, -1), files: got("G/第03集.mp4", "G/第04集.mp4", "G/第03集预告.mp4 = 30"),
			want: []string{"Season 01/群星渡口 S01E03.mp4", "Season 01/群星渡口 S01E04.mp4", "Other/第03集预告.mp4"}},
		{name: "例12 蓝光原盘", p: movie, files: got("FOG_HARBOR/BDMV/index.bdmv", "FOG_HARBOR/BDMV/STREAM/00001.m2ts = 40000", "FOG_HARBOR/CERTIFICATE/id.bdmv"),
			want: []string{"BDMV/index.bdmv", "BDMV/STREAM/00001.m2ts", "CERTIFICATE/id.bdmv"}},
		{name: "原盘外面没有文件夹", p: movie, files: got("BDMV/index.bdmv", "BDMV/STREAM/00001.m2ts = 40000"), want: []string{"BDMV/index.bdmv", "BDMV/STREAM/00001.m2ts"}},
		{name: "DVD 原盘", p: movie, files: got("F/VIDEO_TS/VTS_01_1.VOB", "F/VIDEO_TS/x.mpg"), want: []string{"VIDEO_TS/VTS_01_1.VOB", "VIDEO_TS/x.mpg"}},
		{name: "单个 iso", p: movie, files: got("F/FOG.iso", "F/readme.txt"), want: []string{"雾港来信 (2021).iso", "readme.txt"}},
		{name: "例13 字幕", p: series(1, -1, -1), files: got("G/05.mkv", "G/05.5.mkv", "G/05.ass", "G/05.5.ass", "G/05.sc.srt", "G/Subs/05.srt", "G/别的.srt", "G/05.nfo", "G/05.jpg"),
			want: []string{"Season 01/群星渡口 S01E05.mkv", "05.5.mkv", "Season 01/群星渡口 S01E05.ass", "05.5.ass", "Season 01/群星渡口 S01E05.sc.srt", "Subs/05.srt", "别的.srt", "05.nfo", "05.jpg"}},
		{name: "例14 多版本", p: movie, files: got("F/Fog.mp4", "F/Fog.chs.srt"), taken: map[string][]string{"": {"雾港来信 (2021).mkv", "poster.jpg"}},
			want: []string{"雾港来信 (2021) - 2160p.mp4", "雾港来信 (2021) - 2160p.chs.srt"}},
		{name: "例14 加了清晰度还被占", p: movie, files: got("F/Fog.mp4", "F/Fog.chs.srt"), taken: map[string][]string{"": {"雾港来信 (2021).mkv", "雾港来信 (2021) - 2160P.mkv"}},
			want: []string{"雾港来信 (2021) - 2160p (2).mp4", "雾港来信 (2021) - 2160p (2).chs.srt"}},
		{name: "例14 剧集", p: labelled(series(1, -1, 7), "2160p"), files: got("Ferry.S01E07.mkv"), taken: map[string][]string{"Season 01": {"群星渡口 S01E07.mp4"}}, want: []string{"Season 01/群星渡口 S01E07 - 2160p.mkv"}},
		{name: "没写清晰度就看文件名", p: series(1, -1, 7), files: got("Ferry.S01E07.1080p.mkv"), taken: map[string][]string{"Season 01": {"群星渡口 S01E07.mkv"}}, want: []string{"Season 01/群星渡口 S01E07 - 1080p.mkv"}},
		{name: "认不出清晰度就编号", p: series(1, -1, 7), files: got("Ferry.S01E07.mkv"), taken: map[string][]string{"Season 01": {"群星渡口 S01E07.mkv", "群星渡口 S01E07 (2).mkv"}}, want: []string{"Season 01/群星渡口 S01E07 (3).mkv"}},
		{name: "只有字幕被占也整组换", p: movie, files: got("F/Fog.mkv", "F/Fog.chs.srt"), taken: map[string][]string{"": {"雾港来信 (2021).chs.srt"}},
			want: []string{"雾港来信 (2021) - 2160p.mkv", "雾港来信 (2021) - 2160p.chs.srt"}},
		{name: "例15 一个种子里两种清晰度", p: series(1, -1, -1), files: got("F/1080p/S01E01.mkv", "F/720p/S01E01.mkv", "F/720p/S01E01.srt"),
			want: []string{"Season 01/群星渡口 S01E01 - 1080p.mkv", "Season 01/群星渡口 S01E01 - 720p.mkv", "Season 01/群星渡口 S01E01 - 720p.srt"}},
		{name: "例15 分不清的都保持原样", p: series(1, -1, -1), files: got("F/甲/S01E01.mkv", "F/乙/S01E01.mkv", "F/甲/S01E02.mkv"),
			want: []string{"甲/S01E01.mkv", "乙/S01E01.mkv", "Season 01/群星渡口 S01E02.mkv"}},
		{name: "例19 按期、按日期的", p: &Place{Kind: "series", Name: "群星夜话"}, files: got("群星夜话 第5期 1080p.mp4", "群星夜话.2024.03.08.mp4"), want: []string{"群星夜话 第5期 1080p.mp4", "群星夜话.2024.03.08.mp4"}},
		{name: "其他，单个文件", p: &Place{Kind: "item", Name: "雾港手册"}, files: got("x.v2.pdf"), want: []string{"雾港手册.pdf"}},
		{name: "其他，压缩包", p: &Place{Kind: "item", Name: "雾港手册"}, files: got("x.v2.tar.gz"), want: []string{"雾港手册.tar.gz"}},
		{name: "其他，一个文件夹", p: &Place{Kind: "item", Name: "雾港原声带"}, files: got("OST/01.flac", "OST/CD2/02.flac"), want: []string{"雾港原声带/01.flac", "雾港原声带/CD2/02.flac"}},
		{name: "其他，几个散文件", p: &Place{Kind: "item", Name: "雾港原声带"}, files: got("01.flac", "图/封面.jpg"), want: []string{"雾港原声带/01.flac", "雾港原声带/图/封面.jpg"}},
		{name: "路径不合法、想跳出去的", p: series(1, -1, -1), files: got("", "../../etc/01.mkv", "a/.. /b.txt", " 空格 /c.txt ", "/绝对.txt"),
			want: []string{"", "Season 01/群星渡口 S01E01.mkv", "a/_/b.txt", "空格/c.txt", "绝对.txt"}},
		{name: "名字不动，只去掉外壳", p: &Place{Kind: "series", Name: "群星夜话", Keep: true}, files: got("群星夜话/S01E01.mkv", "群星夜话/花絮/a.mkv"), want: []string{"S01E01.mkv", "花絮/a.mkv"}},
		{name: "什么都没有", p: movie},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.p.Check(); err != nil {
				t.Fatal(err)
			}
			to, err := arrange(c.files, c.p, func(dir string) ([]string, error) { return c.taken[dir], nil })
			if err != nil || !slices.Equal(to, c.want) {
				t.Errorf("%v\n得到 %s\n应为 %s", err, strings.Join(to, "\n     "), strings.Join(c.want, "\n     "))
			}
		})
	}
	// 看不了目标目录时不能当成空的：会撞名。
	down := errors.New("连不上")
	if _, err := arrange(got("a.mkv"), movie, func(string) ([]string, error) { return nil, down }); err != down {
		t.Errorf("看不了目标目录时要报错：%v", err)
	}
}

func TestPlaceCheck(t *testing.T) {
	for _, p := range []Place{
		{}, {Kind: "tv", Name: "a"}, {Kind: "movie"}, {Kind: "movie", Name: "a/b"}, {Kind: "movie", Name: `a\b`}, {Kind: "movie", Name: ".."}, {Kind: "movie", Name: " a"}, {Kind: "movie", Name: "a\n"},
		{Kind: "movie", Name: strings.Repeat("雾", 67)}, {Kind: "movie", Name: "a", Label: "a/b"}, {Kind: "movie", Name: "a", Label: strings.Repeat("1", 21)}, {Kind: "movie", Name: "a\xff"},
		{Kind: "series", Name: "a", Season: ptr(-1)}, {Kind: "series", Name: "a", Season: ptr(100)}, {Kind: "series", Name: "a", Episode: ptr(10000)},
		{Kind: "series", Name: "a", SeasonTo: ptr(2)}, {Kind: "series", Name: "a", Season: ptr(3), SeasonTo: ptr(2)}, {Kind: "series", Name: "a", EpisodeTo: ptr(2)},
		{Kind: "comic", Name: "a", Author: "b/c"}, {Kind: "comic", Name: "a", Author: strings.Repeat("林", 14)}, {Kind: "comic", Name: "a", Season: ptr(10000)}, {Kind: "novel", Name: "a", Episode: ptr(10000)}, {Kind: "item", Name: "a", Keep: true},
	} {
		if p.Check() == nil {
			t.Errorf("应该拒绝：%+v", p)
		}
	}
	for _, p := range []Place{{Kind: "series", Name: "a", Season: ptr(0), Episode: ptr(0)}, {Kind: "series", Name: strings.Repeat("a", 200), Season: ptr(1), SeasonTo: ptr(99), Label: "2160p"},
		{Kind: "comic", Name: "a", Author: strings.Repeat("林", 13), Season: ptr(100), SeasonTo: ptr(9999)}, {Kind: "novel", Name: "a", Keep: true}} {
		if err := p.Check(); err != nil {
			t.Errorf("应该接受 %+v：%v", p, err)
		}
	}
}

// 不管下到什么，结果都和文件一一对应、互不重名、不跳出目标目录、每一段首尾没有空格。
func FuzzArrange(f *testing.F) {
	f.Add("a/S01E01.mkv\na/../S01E01.mkv\n../x\n.. /y\n  ", uint8(0), uint8(1))
	f.Add("1080p/S01E01.mkv\n720p/S01E01.mkv\n720p/S01E01.srt\nA.txt\na.txt", uint8(1), uint8(2))
	f.Add("BDMV/x\nsample.mkv\nOther/sample.mkv\nb.mkv", uint8(2), uint8(3))
	f.Add(".mkv\n.mkv", uint8(1), uint8(2))
	f.Add("x/第01卷/001.jpg\nx/第01卷/番外/1.jpg\nx/第01卷.cbz\nx/第02卷 上.cbz\nx/03.cbz\nx/a/b.txt", uint8(3), uint8(1))
	f.Add("x/长夜行.txt\nx/说明.txt\nx/a/说明.txt\nx/epub/长夜行.epub\nx/Other/说明.txt", uint8(4), uint8(1))
	f.Add("1.jpg\n2.jpg\n3.jpg\n4.jpg\n第1话/1.jpg\n第1话/1.JPG\n.jpg\n /.cbz", uint8(3), uint8(9))
	f.Fuzz(func(t *testing.T, list string, kind, seed uint8) {
		var files []gotFile
		for i, p := range strings.Split(list, "\n") {
			files = append(files, gotFile{p, int64(uint8(i)*seed) * mb})
		}
		p := &Place{Kind: []string{"movie", "series", "item", "comic", "novel"}[kind%5], Name: "群星渡口", Season: ptr(1), Keep: kind%5 > 2 && kind > 200}
		if p.book() {
			p.Author, p.SeasonTo = "林某", ptr(int(seed)+1)
		}
		to, err := arrange(files, p, func(string) ([]string, error) {
			return []string{"群星渡口.mkv", "群星渡口 S01E01.mkv", "群星渡口 Vol.01.cbz", "群星渡口 (林某)"}, nil
		})
		if err != nil || len(to) != len(files) {
			t.Fatalf("%v：%d 个文件，%d 个结果", err, len(files), len(to))
		}
		seen := map[string]bool{}
		for i, x := range to {
			if x == "" {
				if path.Clean("/"+files[i].path) != "/" {
					t.Fatalf("%q 没有位置", files[i].path)
				}
				continue
			}
			if seen[strings.ToLower(x)] || path.Clean("/"+x) != "/"+x {
				t.Fatalf("%q → %q：重名或者不是规整的相对路径", files[i].path, x)
			}
			seen[strings.ToLower(x)] = true
			for _, s := range strings.Split(x, "/") {
				if s != strings.TrimSpace(s) || s == ".." {
					t.Fatalf("%q → %q", files[i].path, x)
				}
			}
		}
	})
}
