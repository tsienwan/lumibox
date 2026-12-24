package transfer

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// some 按编号写出几个名字。
func some(format string, nums ...int) (out []string) {
	for _, n := range nums {
		out = append(out, fmt.Sprintf(format, n))
	}
	return out
}

func TestArrangeBook(t *testing.T) {
	// 卷和话写成一段：vol(1, 12)；只有一个数字就是单独一卷。
	type opt func(*Place)
	set := func(from, to **int, n []int) {
		*from = ptr(n[0])
		if len(n) > 1 {
			*to = ptr(n[1])
		}
	}
	vol := func(n ...int) opt { return func(p *Place) { set(&p.Season, &p.SeasonTo, n) } }
	ch := func(n ...int) opt { return func(p *Place) { set(&p.Episode, &p.EpisodeTo, n) } }
	keep := func(p *Place) { p.Keep = true }
	place := func(kind, name, author string, list []opt) *Place {
		p := &Place{Kind: kind, Name: name, Author: author}
		for _, f := range list {
			f(p)
		}
		return p
	}
	comic := func(author string, list ...opt) *Place { return place("comic", "星港漫游", author, list) }
	novel := func(author string, list ...opt) *Place { return place("novel", "长夜行", author, list) }
	named := func(name string, p *Place) *Place { p.Name = name; return p }

	for _, c := range []struct {
		name  string
		p     *Place
		files []string
		want  []string
		taken []string
	}{
		// 方案里的例子
		{name: "例1 整套", p: comic("林某", vol(1, 12)), files: append(eps(12, "星港漫游/第%02d卷.cbz"), "星港漫游/招募.jpg"), want: append(eps(12, "星港漫游 Vol.%02d.cbz"), "招募.jpg")},
		{name: "例2 单话", p: comic("林某", ch(101)), files: []string{"[某汉化组][星港漫游][第101话].zip"}, want: []string{"星港漫游 Ch.101.zip"}},
		{name: "例2 单话，以弹窗里的为准", p: comic("林某", ch(101)), files: []string{"x/第1话.zip", "x/说明.txt"}, want: []string{"星港漫游 Ch.101.zip", "说明.txt"}},
		{name: "例3 书名加数字", p: comic("林某", vol(1, 12)), files: eps(12, "[林某][星港漫游]/星港漫游 %02d.cbz"), want: eps(12, "星港漫游 Vol.%02d.cbz")},
		{name: "例3 方括号里的数字", p: comic("林某", vol(1, 12)), files: eps(12, "x/[林某][星港漫游][%02d].cbz"), want: eps(12, "星港漫游 Vol.%02d.cbz")},
		{name: "例4 不知道是卷还是话", p: comic(""), files: eps(12, "x/%02d.cbz"), want: eps(12, "%02d.cbz")},
		{name: "例4 在弹窗里填了 1-12", p: comic("", vol(1, 12)), files: eps(12, "x/%02d.cbz"), want: eps(12, "星港漫游 Vol.%02d.cbz")},
		{name: "例5 图片文件夹", p: comic("林某", ch(1, 2)), files: []string{"星港漫游/第01话/001.jpg", "星港漫游/第01话/002.jpg", "星港漫游/第02话/001.jpg", "星港漫游/招募.jpg"},
			want: []string{"星港漫游 Ch.001/001.jpg", "星港漫游 Ch.001/002.jpg", "星港漫游 Ch.002/001.jpg", "招募.jpg"}},
		{name: "例6 卷里分话，还有番外", p: comic("林某", vol(1, 2)), files: []string{"x/第01卷/第001话/1.jpg", "x/第01卷/第002话/1.jpg", "x/第01卷/番外/1.jpg", "x/第02卷/第001话/1.jpg"},
			want: []string{"星港漫游 Vol.01 Ch.001/1.jpg", "星港漫游 Vol.01 Ch.002/1.jpg", "星港漫游 Vol.01 番外/1.jpg", "星港漫游 Vol.02 Ch.001/1.jpg"}},
		{name: "例7 散图，写了第 3 卷", p: comic("林某", vol(3)), files: eps(40, "x/%03d.jpg"), want: eps(40, "星港漫游 Vol.03/%03d.jpg")},
		{name: "例7 散图，没写", p: named("星港来信", comic("林某")), files: eps(4, "x/%03d.jpg"), want: eps(4, "星港来信 (林某)/%03d.jpg")},
		{name: "例8 番外、小册子", p: comic("", vol(12)), files: []string{"x/第12卷.cbz", "x/第12卷 番外小册子.cbz", "x/番外 第01话.cbz", "x/第7.5话 番外.cbz"},
			want: []string{"星港漫游 Vol.12.cbz", "第12卷 番外小册子.cbz", "番外 第01话.cbz", "星港漫游 Vol.12 Ch.007.5.cbz"}},
		{name: "例9 正传加外传", p: comic("林某", vol(3, 5)), files: append(some("x/星港漫游 第%02d卷.cbz", 3, 4, 5), some("x/星港漫游外传 第%02d卷.cbz", 1, 2)...),
			want: append(some("星港漫游 Vol.%02d.cbz", 3, 4, 5), some("星港漫游外传 第%02d卷.cbz", 1, 2)...)},
		{name: "例10 特装版", p: comic("", vol(12)), files: []string{"x/第12卷.cbz", "x/第12卷 特装版.cbz", "x/第12卷 首刷限定版.cbz"},
			want: []string{"星港漫游 Vol.12.cbz", "星港漫游 Vol.12 特装版.cbz", "星港漫游 Vol.12 首刷限定版.cbz"}},
		{name: "例11 完全版", p: named("星港漫游 完全版", comic("林某", vol(1, 5))), files: eps(5, "[星港漫游][林某][完全版]/[星港漫游][林某][完全版][第%02d卷].cbz"), want: eps(5, "星港漫游 完全版 Vol.%02d.cbz")},
		{name: "例12 第二季", p: named("星港漫游 第二季", comic("", ch(1, 30))), files: eps(30, "[某汉化组][星港漫游][第二季]/第%02d话.zip"), want: eps(30, "星港漫游 第二季 Ch.%03d.zip")},
		{name: "例13 英文漫画", p: named("Star Harbor", comic("", vol(1, 12))), files: append(some("x/Star Harbor v%02d (2019) (Digital) (GRP).cbz", 1, 2), "x/Star Harbor 013 (2021) (Digital) (GRP).cbz"),
			want: []string{"Star Harbor Vol.01.cbz", "Star Harbor Vol.02.cbz", "Star Harbor Ch.013.cbz"}},
		{name: "例14 打不开的格式", p: comic("林某", vol(3)), files: []string{"星港漫游 第03卷.cbr"}, want: []string{"星港漫游 Vol.03.cbr"}},
		{name: "例15 小说，单本", p: novel("某某"), files: []string{"《长夜行》（精校版全本）作者：某某.txt"}, want: []string{"长夜行 (某某).txt"}},
		{name: "例16 多种格式加说明", p: novel("某某"), files: []string{"长夜行/epub/长夜行.epub", "长夜行/mobi/长夜行.mobi", "长夜行/txt/长夜行 精校版.txt", "长夜行/使用说明.txt", "长夜行/更多资源.url"},
			want: []string{"长夜行 (某某).epub", "长夜行 (某某).mobi", "长夜行 (某某).txt", "Other/使用说明.txt", "更多资源.url"}},
		{name: "例17 小说，分卷", p: novel("某某", vol(1, 5)), files: []string{"x/长夜行 第一卷 雾起.epub", "x/长夜行 第二卷 渡口.epub", "x/长夜行 第十卷 归途.epub"},
			want: []string{"长夜行 Vol.01.epub", "长夜行 Vol.02.epub", "长夜行 Vol.10.epub"}},
		{name: "例18 正文加番外", p: novel("某某"), files: []string{"x/长夜行.txt", "x/长夜行 番外.txt"}, want: []string{"长夜行 (某某).txt", "长夜行 番外.txt"}},
		{name: "例18 上下册", p: novel("某某"), files: []string{"x/长夜行（上）.epub", "x/长夜行（下）.epub"}, want: []string{"长夜行（上）.epub", "长夜行（下）.epub"}},
		{name: "例19 按章", p: novel(""), files: eps(30, "x/第%03d章 雾起.txt"), want: eps(30, "长夜行 Ch.%03d.txt")},
		{name: "例19 一个文件写着 1-1200 章", p: novel("某某", ch(1, 1200)), files: []string{"长夜行 1-1200章.txt"}, want: []string{"长夜行 (某某).txt"}},
		{name: "例19 分成几个文件", p: novel(""), files: []string{"x/长夜行 1-600章.txt", "x/长夜行 601-1200章.txt"}, want: []string{"长夜行 Ch.001-600.txt", "长夜行 Ch.601-1200.txt"}},
		{name: "例20 一包好几本", p: named("某某作品集", novel("")), files: []string{"x/长夜行.epub", "x/渡口.epub"}, want: []string{"长夜行.epub", "渡口.epub"}},
		{name: "例21 追新话", p: comic("", ch(101)), files: []string{"第101话.cbz"}, taken: []string{"第99话.cbz", "第100话.cbz"}, want: []string{"星港漫游 Ch.101.cbz"}},
		{name: "例22 撞名", p: comic("", vol(3)), files: []string{"第3卷.cbz"}, taken: []string{"星港漫游 vol.03.CBZ"}, want: []string{"星港漫游 Vol.03 (2).cbz"}},
		{name: "例22 别的格式不算撞名", p: comic("", vol(3)), files: []string{"第3卷.cbz"}, taken: []string{"星港漫游 Vol.03.pdf", "星港漫游 Vol.03"}, want: []string{"星港漫游 Vol.03.cbz"}},
		{name: "例22 图片文件夹整个换名", p: comic("", ch(1, 2)), files: []string{"x/第01话/1.jpg", "x/第01话/2.jpg", "x/第02话/1.jpg", "x/番外/1.jpg"}, taken: []string{"星港漫游 Ch.001", "星港漫游 Ch.001 (2)", "番外"},
			want: []string{"星港漫游 Ch.001 (3)/1.jpg", "星港漫游 Ch.001 (3)/2.jpg", "星港漫游 Ch.002/1.jpg", "番外 (2)/1.jpg"}},

		// 推过的文件结构
		{name: "两部作品", p: comic("林某", vol(1, 3)), files: []string{"x/星港漫游 第01卷.cbz", "x/星港漫游 第02卷.cbz", "x/山中来信 第03卷.cbz"}, want: []string{"星港漫游 Vol.01.cbz", "星港漫游 Vol.02.cbz", "山中来信 第03卷.cbz"}},
		{name: "两部作品，写在方括号里", p: comic("", vol(1, 3)), files: []string{"x/[甲组][星港漫游][第01卷].cbz", "x/[甲组][山中来信][第02卷].cbz"}, want: []string{"星港漫游 Vol.01.cbz", "[甲组][山中来信][第02卷].cbz"}},
		{name: "两部作品，写在文件夹上", p: comic("", vol(1, 3)), files: []string{"x/星港漫游/第01卷.cbz", "x/山中来信/第02卷.cbz"}, want: []string{"星港漫游 Vol.01.cbz", "山中来信 第02卷.cbz"}},
		{name: "两季，写在文件夹上", p: comic("", ch(1, 30)), files: []string{"x/第一季/第01话.zip", "x/第二季/第02话.zip"}, want: []string{"第一季 第01话.zip", "第二季 第02话.zip"}},
		{name: "番外单独编号", p: comic("林某", ch(101, 102)), files: append(some("x/第%d话/1.jpg", 101, 102), "x/番外 第01话/1.jpg", "x/番外/第02话/1.jpg"),
			want: append(some("星港漫游 Ch.%d/1.jpg", 101, 102), "番外 第01话/1.jpg", "番外 第02话/1.jpg")},
		{name: "卷里直接放图，另有番外文件夹", p: comic("林某", vol(1, 12)), files: []string{"x/第01卷/1.jpg", "x/第01卷/番外/1.jpg"}, want: []string{"星港漫游 Vol.01/1.jpg", "星港漫游 Vol.01 番外/1.jpg"}},
		{name: "番外放在子文件夹", p: comic("林某", vol(1, 12)), files: []string{"x/单行本/第01卷.cbz", "x/番外/番外一.cbz", "x/番外/番外二.cbz"}, want: []string{"星港漫游 Vol.01.cbz", "番外 番外一.cbz", "番外 番外二.cbz"}},
		{name: "单独一卷，里面从第 1 话数起", p: comic("林某", vol(3)), files: []string{"x/第01话/1.jpg", "x/第02话/1.jpg"}, want: []string{"星港漫游 Vol.03 Ch.001/1.jpg", "星港漫游 Vol.03 Ch.002/1.jpg"}},
		{name: "单独一卷，里面的数字不是卷", p: comic("", vol(3)), files: []string{"x/01.cbz", "x/02.cbz"}, want: []string{"01.cbz", "02.cbz"}},
		{name: "同一话上下", p: comic("", ch(12, 13)), files: []string{"x/第12话 上.cbz", "x/第12话 下.cbz", "x/第13话.cbz"}, want: []string{"第12话 上.cbz", "第12话 下.cbz", "星港漫游 Ch.013.cbz"}},
		{name: "只有上半话", p: comic("", ch(12, 13)), files: []string{"x/第12话（上）.cbz", "x/第13话.cbz"}, want: []string{"第12话（上）.cbz", "星港漫游 Ch.013.cbz"}},
		{name: "同一卷两份", p: comic("", vol(1, 2)), files: []string{"x/高清/第01卷.cbz", "x/普通/第01卷.cbz", "x/高清/第02卷.cbz"}, want: []string{"星港漫游 Vol.01.cbz", "普通 第01卷.cbz", "星港漫游 Vol.02.cbz"}},
		{name: "分不清的同一卷", p: comic("", vol(1, 2)), files: []string{"x/第1卷.cbz", "x/a/第01卷.cbz", "x/第一卷.cbz", "x/第02卷.cbz"}, want: []string{"第1卷.cbz", "a 第01卷.cbz", "第一卷.cbz", "星港漫游 Vol.02.cbz"}},
		{name: "同一卷 cbz 和 pdf", p: comic("", vol(1)), files: []string{"x/第01卷.cbz", "x/第01卷.pdf"}, want: []string{"星港漫游 Vol.01.cbz", "星港漫游 Vol.01.pdf"}},
		{name: "一卷一个文件夹、按章", p: novel(""), files: []string{"x/第一卷/第001章 雾起.txt", "x/第一卷/第002章.txt", "x/第二卷/第003章.txt"},
			want: []string{"长夜行 Vol.01 Ch.001.txt", "长夜行 Vol.01 Ch.002.txt", "长夜行 Vol.02 Ch.003.txt"}},

		// 别的
		{name: "文件里写的是外文名", p: comic("", vol(1, 3)), files: eps(3, "x/[GRP] Star Harbor v%02d.cbz"), want: eps(3, "星港漫游 Vol.%02d.cbz")},
		{name: "繁体书名，不带空格", p: comic("", vol(1, 3)), files: eps(3, "x/星港漫遊%02d.cbz"), want: eps(3, "星港漫游 Vol.%02d.cbz")},
		{name: "只有数字的超出了写明的范围", p: comic("", vol(5, 12)), files: eps(8, "x/%02d.cbz"), want: eps(8, "%02d.cbz")},
		{name: "只有数字的话，有第 0 话和小数", p: comic("", ch(1, 10)), files: []string{"x/00/1.jpg", "x/01/1.jpg", "x/7.5/1.jpg"}, want: []string{"星港漫游 Ch.000/1.jpg", "星港漫游 Ch.001/1.jpg", "星港漫游 Ch.007.5/1.jpg"}},
		{name: "卷文件夹里的数字不是卷", p: comic("", vol(1, 2)), files: []string{"x/第01卷/001.cbz", "x/第02卷/001.cbz"}, want: []string{"星港漫游 Vol.01 001.cbz", "星港漫游 Vol.02 001.cbz"}},
		{name: "卷文件夹里装着只写了书名的", p: comic("", vol(1, 2)), files: []string{"x/第01卷/星港漫游.cbz", "x/第02卷/星港漫游.cbz", "x/第02卷/彩页/1.jpg"}, want: []string{"星港漫游 Vol.01.cbz", "星港漫游 Vol.02.cbz", "星港漫游 Vol.02 彩页/1.jpg"}},
		{name: "卷文件夹是另一部的", p: comic("", vol(1, 2)), files: []string{"x/星港漫游 第01卷/1.jpg", "x/山中来信 第01卷/彩页/1.jpg"}, want: []string{"星港漫游 Vol.01/1.jpg", "山中来信 第01卷 彩页/1.jpg"}},
		{name: "整卷的范围不当成一卷", p: comic("", vol(1, 12)), files: []string{"x/第1-6卷/第01卷.cbz", "x/第7-12卷/第07卷.cbz", "x/第7-12卷/彩页.cbz"}, want: []string{"星港漫游 Vol.01.cbz", "星港漫游 Vol.07.cbz", "第7-12卷 彩页.cbz"}},
		{name: "一个文件，自己写着其中一卷", p: comic("", vol(1, 12)), files: []string{"x/第03卷.cbz"}, want: []string{"星港漫游 Vol.03.cbz"}},
		{name: "一个文件装着全部", p: comic("", vol(1, 12)), files: []string{"x/星港漫游.zip"}, want: []string{"星港漫游 Vol.01-12.zip"}},
		{name: "写了第 3 卷，旁边有图集", p: comic("林某", vol(3)), files: append(eps(5, "x/图集/%d.jpg"), "x/星港漫游.cbz"), want: append(eps(5, "图集/%d.jpg"), "星港漫游 Vol.03.cbz")},
		{name: "单行的番外", p: comic("林某"), files: []string{"[某汉化组] 星港漫游 番外 第01话.zip"}, want: []string{"[某汉化组] 星港漫游 番外 第01话.zip"}},
		{name: "短篇，一个文件", p: named("星港来信", comic("林某")), files: []string{"(C99) [某社 (林某)] 星港来信.zip"}, want: []string{"星港来信 (林某).zip"}},
		{name: "短篇，两种格式", p: named("星港来信", comic("林某")), files: []string{"x/星港来信.cbz", "x/星港来信.pdf"}, want: []string{"星港来信 (林某).cbz", "星港来信 (林某).pdf"}},
		{name: "小说只有上册", p: novel("某某"), files: []string{"长夜行（上）.epub"}, want: []string{"长夜行（上）.epub"}},
		{name: "小说的外文名", p: novel("某某"), files: []string{"x/The Long Night.epub", "x/The Long Night.mobi"}, want: []string{"长夜行 (某某).epub", "长夜行 (某某).mobi"}},
		{name: "小说的续作不当成同一本", p: novel("某某"), files: []string{"x/长夜行.epub", "x/长夜行2.epub"}, want: []string{"长夜行 (某某).epub", "长夜行2.epub"}},
		{name: "分卷旁边的说明", p: novel(""), files: []string{"x/第1卷.txt", "x/第2卷.txt", "x/说明/必读.txt"}, want: []string{"长夜行 Vol.01.txt", "长夜行 Vol.02.txt", "Other/必读.txt"}},
		{name: "书名里有说明", p: named("雾港说明书", novel("")), files: []string{"雾港说明书.txt"}, want: []string{"雾港说明书.txt"}},
		{name: "小说的插图留在原来的文件夹里", p: novel(""), files: []string{"x/长夜行.epub", "x/插图/1.jpg"}, want: []string{"长夜行.epub", "插图/1.jpg"}},
		{name: "漫画的说明也放最外面，不留空的一话", p: comic("", vol(1, 2)), files: []string{"x/单行本/第01卷.cbz", "x/单行本/第02卷.cbz", "x/单行本/说明.txt", "x/单行本/封面.jpg", "x/别的/网址.url"},
			want: []string{"星港漫游 Vol.01.cbz", "星港漫游 Vol.02.cbz", "单行本 说明.txt", "单行本 封面.jpg", "别的 网址.url"}},
		{name: "话的文件夹里的别的文件跟着走", p: comic("", ch(1, 2)), files: []string{"x/第01话/1.jpg", "x/第01话/说明.txt", "x/第01话/字体/a.ttf", "x/第02话/1.jpg"},
			want: []string{"星港漫游 Ch.001/1.jpg", "星港漫游 Ch.001/说明.txt", "星港漫游 Ch.001/字体/a.ttf", "星港漫游 Ch.002/1.jpg"}},
		{name: "很多散图旁边还有番外文件夹", p: comic("", vol(3)), files: append(eps(4, "星港漫游 第03卷/%03d.jpg"), "星港漫游 第03卷/番外/1.jpg"), want: append(eps(4, "星港漫游 Vol.03/%03d.jpg"), "番外/1.jpg")},
		{name: "两次散图不混在一起", p: comic("林某"), files: eps(4, "x/%03d.jpg"), taken: []string{"星港漫游 (林某)"}, want: eps(4, "星港漫游 (林某) (2)/%03d.jpg")},
		{name: "名字里有点的文件夹不当成有扩展名", p: comic("", ch(1, 2)), files: []string{"x/星港漫游 Ch.001/1.jpg", "x/星港漫游 Ch.002/1.jpg"}, taken: []string{"星港漫游 Ch.001"}, want: []string{"星港漫游 Ch.001 (2)/1.jpg", "星港漫游 Ch.002/1.jpg"}},
		{name: "名字不动，只去掉外壳", p: comic("", keep), files: []string{"x/第01卷.cbz", "x/番外/第01话.cbz"}, want: []string{"第01卷.cbz", "番外 第01话.cbz"}},
		{name: "名字不动，散图留着原来的文件夹", p: comic("", keep), files: eps(4, "星港 第3话/%03d.jpg"), want: eps(4, "星港 第3话/%03d.jpg")},
		{name: "没有书", p: novel(""), files: []string{"x/封面.jpg", "x/a/b.url"}, want: []string{"封面.jpg", "a/b.url"}},
		{name: "路径不合法的", p: comic("", vol(1, 2)), files: []string{"", "../第01卷.cbz", ".. /第02卷.cbz"}, want: []string{"", "星港漫游 Vol.01.cbz", "星港漫游 Vol.02.cbz"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.p.Check(); err != nil {
				t.Fatal(err)
			}
			to, err := arrange(got(c.files...), c.p, func(dir string) ([]string, error) {
				if dir != "" {
					t.Errorf("不用看 %s", dir)
				}
				return c.taken, nil
			})
			if err != nil || !slices.Equal(to, c.want) {
				t.Errorf("%v\n得到 %s\n应为 %s", err, strings.Join(to, "\n     "), strings.Join(c.want, "\n     "))
			}
		})
	}
}

// 图片可能有上万张：只按文件夹认名字，不是每张都认一遍。
func TestArrangeManyPages(t *testing.T) {
	var files []gotFile
	for c := 1; c <= 100; c++ {
		for i := range 200 {
			files = append(files, gotFile{path: fmt.Sprintf("星港漫游/第%03d话/%03d.jpg", c, i), size: 1})
		}
	}
	start := time.Now()
	to, err := arrange(files, &Place{Kind: "comic", Name: "星港漫游", Episode: ptr(1), EpisodeTo: ptr(100)}, func(string) ([]string, error) { return nil, nil })
	if err != nil || to[0] != "星港漫游 Ch.001/000.jpg" || to[len(to)-1] != "星港漫游 Ch.100/199.jpg" {
		t.Fatalf("%v %s", err, to[len(to)-1])
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("两万张图用了 %s", d)
	}
}
