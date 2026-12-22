// Package photo 读照片和视频里的拍摄信息：时间、相机和镜头、光圈快门 ISO、尺寸、坐标。
//
// 只读文件开头，和开头里指到的那一小段（HEIC 的 EXIF、视频的索引可能在别处），不下载整个文件。
// 认识 JPEG、HEIC / AVIF、PNG、WebP、TIFF（含多数 RAW）和 MP4 / MOV；按内容识别，不看扩展名。
// 内容来自任意来源，一切长度和位置都先核对再用。
package photo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var kinds = map[string]string{
	"jpg": "image", "jpeg": "image", "jfif": "image", "png": "image", "gif": "image", "webp": "image", "bmp": "image",
	"heic": "image", "heif": "image", "avif": "image", "tif": "image", "tiff": "image",
	"mp4": "video", "mov": "video", "m4v": "video", "mkv": "video", "webm": "video", "avi": "video", "3gp": "video", "mts": "video", "m2ts": "video", "wmv": "video", "flv": "video",
}

// Kind 按扩展名看 name 是图片（image）还是视频（video），都不是时返回空。
func Kind(name string) string {
	return kinds[strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))]
}

// Info 是一张照片或一段视频的拍摄信息。没有的项是零值。
type Info struct {
	Taken    string  `json:"taken,omitempty"` // 拍摄时当地的钟点：2006-01-02T15:04:05
	Zone     string  `json:"zone,omitempty"`  // 时区：+08:00；视频里常常只有世界时，写成 Z
	Make     string  `json:"make,omitempty"`
	Model    string  `json:"model,omitempty"`
	Lens     string  `json:"lens,omitempty"`
	FNumber  float64 `json:"f_number,omitempty"`
	Exposure float64 `json:"exposure,omitempty"` // 秒
	Bias     float64 `json:"bias,omitempty"`     // 曝光补偿（EV）
	ISO      int     `json:"iso,omitempty"`
	Focal    float64 `json:"focal,omitempty"`    // 毫米
	Focal35  int     `json:"focal_35,omitempty"` // 等效 35 毫米
	Width    int     `json:"width,omitempty"`    // 按方向转正之后的
	Height   int     `json:"height,omitempty"`
	GPS      *GPS    `json:"gps,omitempty"`

	orient int
}

// GPS 是拍摄地点（WGS-84）。
type GPS struct {
	Lat float64  `json:"lat"`
	Lon float64  `json:"lon"`
	Alt *float64 `json:"alt,omitempty"` // 米
}

// ErrFormat 表示不认识这种文件。
var ErrFormat = errors.New("认不出这个文件的格式")

const maxChunk = 1 << 20 // 一次最多读这么多

// Read 读出拍摄信息。r 只会在开头和少数几个位置各读一小段；文件里没有拍摄信息时返回空的 Info。
func Read(r io.ReaderAt, size int64) (*Info, error) {
	f := &file{r, size}
	head, err := f.at(0, 32)
	if err != nil {
		return nil, err
	}
	in := &Info{}
	switch {
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		err = in.jpeg(f)
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		err = in.png(f)
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		err = in.webp(f)
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		err = in.tiff(f, 0, true)
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		err = in.bmff(f)
	case len(head) >= 10 && string(head[:3]) == "GIF":
		in.Width, in.Height = int(binary.LittleEndian.Uint16(head[6:])), int(binary.LittleEndian.Uint16(head[8:]))
	default:
		return nil, ErrFormat
	}
	// 文件坏在后半截时，前面已经读到的照样有用。
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) && !errors.Is(err, errBad) {
		return nil, err
	}
	if in.orient >= 5 {
		in.Width, in.Height = in.Height, in.Width
	}
	return in, nil
}

// When 返回用来排序和分月的时间。wall 为真时 sec 是拍摄时当地的钟点（当作世界时算出来的秒数），
// 否则是一个确定的时刻；没有拍摄时间时返回 0。
func (in *Info) When() (sec int64, wall bool) {
	t, err := time.Parse("2006-01-02T15:04:05", in.Taken)
	if err != nil {
		return 0, false
	}
	return t.Unix(), in.Zone != "Z"
}

var errBad = errors.New("内容不完整")

// file 是按位置读取的文件。
type file struct {
	r    io.ReaderAt
	size int64
}

// at 读出 off 开始的最多 n 个字节；一个字节都读不到时出错。
func (f *file) at(off, n int64) ([]byte, error) {
	if off < 0 || n <= 0 || off >= f.size {
		return nil, io.ErrUnexpectedEOF
	}
	b := make([]byte, min(n, f.size-off, maxChunk))
	k, err := f.r.ReadAt(b, off)
	if k == 0 && err != nil {
		return nil, err
	}
	return b[:k], nil
}

func (in *Info) jpeg(f *file) error {
	off := int64(2)
	for range 100 {
		h, err := f.at(off, 4)
		if err != nil || len(h) < 4 || h[0] != 0xFF {
			return errBad
		}
		m := h[1]
		if m == 0xFF { // 填充
			off++
			continue
		}
		if m == 0xD8 || m >= 0xD0 && m <= 0xD7 || m == 0x01 {
			off += 2
			continue
		}
		if m == 0xDA || m == 0xD9 { // 图像数据开始了
			return nil
		}
		n := int64(binary.BigEndian.Uint16(h[2:]))
		if n < 2 {
			return errBad
		}
		switch {
		case m == 0xE1:
			seg, err := f.at(off+4, n-2)
			if err != nil {
				return err
			}
			if len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
				in.exif(seg[6:])
			}
		case m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC: // SOF：图像尺寸
			seg, err := f.at(off+4, 5)
			if err != nil || len(seg) < 5 {
				return errBad
			}
			in.Height, in.Width = int(binary.BigEndian.Uint16(seg[1:])), int(binary.BigEndian.Uint16(seg[3:]))
			return nil
		}
		off += 2 + n
	}
	return nil
}

func (in *Info) png(f *file) error {
	off := int64(8)
	for range 40 {
		h, err := f.at(off, 8)
		if err != nil || len(h) < 8 {
			return errBad
		}
		n, typ := int64(binary.BigEndian.Uint32(h)), string(h[4:8])
		switch typ {
		case "IHDR":
			b, err := f.at(off+8, 8)
			if err != nil || len(b) < 8 {
				return errBad
			}
			in.Width, in.Height = int(binary.BigEndian.Uint32(b)), int(binary.BigEndian.Uint32(b[4:]))
		case "eXIf":
			b, err := f.at(off+8, n)
			if err != nil {
				return err
			}
			in.exif(b)
			return nil
		case "IDAT", "IEND": // 之后的不找了，免得一段段跳过整张图
			return nil
		}
		off += 12 + n
	}
	return nil
}

func (in *Info) webp(f *file) error {
	off := int64(12)
	for range 8 {
		h, err := f.at(off, 18)
		if err != nil || len(h) < 8 {
			return errBad
		}
		n := int64(binary.LittleEndian.Uint32(h[4:]))
		u24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
		switch typ := string(h[:4]); {
		case typ == "VP8X" && len(h) >= 18:
			in.Width, in.Height = u24(h[12:])+1, u24(h[15:])+1
			if h[8]&0x08 == 0 { // 没有 EXIF，不用往后找
				return nil
			}
		case typ == "VP8 " && in.Width == 0 && len(h) >= 18:
			in.Width, in.Height = int(binary.LittleEndian.Uint16(h[14:])&0x3fff), int(binary.LittleEndian.Uint16(h[16:])&0x3fff)
			return nil
		case typ == "VP8L" && in.Width == 0 && len(h) >= 13:
			v := binary.LittleEndian.Uint32(h[9:])
			in.Width, in.Height = int(v&0x3fff)+1, int(v>>14&0x3fff)+1
			return nil
		case typ == "EXIF":
			b, err := f.at(off+8, n)
			if err != nil {
				return err
			}
			in.exif(bytes.TrimPrefix(b, []byte("Exif\x00\x00")))
			return nil
		}
		off += 8 + n + n&1
	}
	return nil
}

// exif 解析一整段已经读进内存的 TIFF 结构。
func (in *Info) exif(b []byte) {
	w, h := in.Width, in.Height
	in.tiff(&file{bytes.NewReader(b), int64(len(b))}, 0, false)
	if w > 0 {
		in.Width, in.Height = w, h // 图像本身的尺寸比 EXIF 里写的可靠
	}
}

type entry struct {
	typ  uint16
	n    uint32
	data []byte
}

type tiffFile struct {
	*file
	base int64
	bo   binary.ByteOrder
}

var typeSize = map[uint16]int64{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

// ifd 读出一个目录里要用的条目。
func (t *tiffFile) ifd(off int64, want map[uint16]bool) (map[uint16]entry, error) {
	h, err := t.at(t.base+off, 2)
	if err != nil || len(h) < 2 || off < 8 {
		return nil, errBad
	}
	n := int64(t.bo.Uint16(h))
	b, err := t.at(t.base+off+2, max(1, min(n, 500)*12))
	if err != nil {
		return nil, err
	}
	out := map[uint16]entry{}
	for ; len(b) >= 12; b = b[12:] {
		id, e := t.bo.Uint16(b), entry{typ: t.bo.Uint16(b[2:]), n: t.bo.Uint32(b[4:])}
		sz := typeSize[e.typ] * int64(e.n)
		if !want[id] || sz <= 0 || sz > 4096 {
			continue
		}
		if sz <= 4 {
			e.data = b[8 : 8+sz]
		} else if e.data, err = t.at(t.base+int64(t.bo.Uint32(b[8:])), sz); err != nil || int64(len(e.data)) < sz {
			continue
		}
		out[id] = e
	}
	return out, nil
}

func (t *tiffFile) num(e entry, i int) float64 {
	switch {
	case e.typ == 3 && len(e.data) >= 2*i+2:
		return float64(t.bo.Uint16(e.data[2*i:]))
	case e.typ == 4 && len(e.data) >= 4*i+4:
		return float64(t.bo.Uint32(e.data[4*i:]))
	case e.typ == 9 && len(e.data) >= 4*i+4:
		return float64(int32(t.bo.Uint32(e.data[4*i:])))
	case (e.typ == 5 || e.typ == 10) && len(e.data) >= 8*i+8:
		a, b := t.bo.Uint32(e.data[8*i:]), t.bo.Uint32(e.data[8*i+4:])
		if b == 0 {
			return 0
		}
		if e.typ == 10 {
			return float64(int32(a)) / float64(int32(b))
		}
		return float64(a) / float64(b)
	case (e.typ == 1 || e.typ == 7) && len(e.data) > i:
		return float64(e.data[i])
	}
	return 0
}

// text 取出一段文字：到第一个零为止，去掉控制字符和不合法的编码。
func text(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	if len(b) > 200 {
		b = b[:200]
	}
	s := strings.ToValidUTF8(string(b), "")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s))
}

func set(ids ...uint16) map[uint16]bool {
	m := map[uint16]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

var (
	mainTags = set(0x0100, 0x0101, 0x010F, 0x0110, 0x0112, 0x0132, 0x8769, 0x8825)
	exifTags = set(0x829A, 0x829D, 0x8827, 0x9003, 0x9004, 0x9010, 0x9011, 0x9012, 0x9204, 0x920A, 0xA002, 0xA003, 0xA405, 0xA434)
	gpsTags  = set(1, 2, 3, 4, 5, 6)
)

// tiff 解析从 base 开始的 TIFF 结构。whole 表示文件本身就是 TIFF，尺寸从里面取。
func (in *Info) tiff(f *file, base int64, whole bool) error {
	h, err := f.at(base, 8)
	if err != nil || len(h) < 8 {
		return errBad
	}
	t := &tiffFile{file: f, base: base}
	switch string(h[:2]) {
	case "II":
		t.bo = binary.LittleEndian
	case "MM":
		t.bo = binary.BigEndian
	default:
		return errBad
	}
	m, err := t.ifd(int64(t.bo.Uint32(h[4:])), mainTags)
	if err != nil {
		return err
	}
	in.Make, in.Model = text(m[0x010F].data), text(m[0x0110].data)
	if o := int(t.num(m[0x0112], 0)); o >= 1 && o <= 8 {
		in.orient = o
	}
	if whole {
		in.Width, in.Height = dim(t.num(m[0x0100], 0)), dim(t.num(m[0x0101], 0))
	}
	when, zone := "", ""
	if off := int64(t.num(m[0x8769], 0)); off > 0 {
		e, err := t.ifd(off, exifTags)
		if err != nil {
			return err
		}
		in.Exposure, in.FNumber, in.Bias = tidy(t.num(e[0x829A], 0)), tidy(t.num(e[0x829D], 0)), t.num(e[0x9204], 0)
		in.ISO, in.Focal, in.Focal35 = int(t.num(e[0x8827], 0)), tidy(t.num(e[0x920A], 0)), int(t.num(e[0xA405], 0))
		in.Lens = text(e[0xA434].data)
		if in.Width == 0 {
			in.Width, in.Height = dim(t.num(e[0xA002], 0)), dim(t.num(e[0xA003], 0))
		}
		when, zone = date(e[0x9003].data), offset(e[0x9011].data)
		if when == "" {
			when, zone = date(e[0x9004].data), offset(e[0x9012].data)
		}
		if when == "" {
			when, zone = date(m[0x0132].data), offset(e[0x9010].data)
		}
	}
	if when == "" {
		when = date(m[0x0132].data)
	}
	if when != "" {
		in.Taken, in.Zone = when, zone
	}
	if off := int64(t.num(m[0x8825], 0)); off > 0 {
		g, err := t.ifd(off, gpsTags)
		if err != nil {
			return err
		}
		in.gps(t, g)
	}
	return nil
}

func dim(v float64) int {
	if v < 1 || v > 1<<20 {
		return 0
	}
	return int(v)
}

// tidy 去掉没有意义的数。
func tidy(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e6 {
		return 0
	}
	return v
}

func (in *Info) gps(t *tiffFile, g map[uint16]entry) {
	deg := func(e entry) float64 { return t.num(e, 0) + t.num(e, 1)/60 + t.num(e, 2)/3600 }
	if g[2].n < 3 || g[4].n < 3 {
		return
	}
	lat, lon := deg(g[2]), deg(g[4])
	if text(g[1].data) == "S" {
		lat = -lat
	}
	if text(g[3].data) == "W" {
		lon = -lon
	}
	in.place(lat, lon)
	if in.GPS != nil && g[6].n > 0 {
		alt := t.num(g[6], 0)
		if t.num(g[5], 0) == 1 {
			alt = -alt
		}
		if math.Abs(alt) < 1e5 {
			alt = math.Round(alt*10) / 10
			in.GPS.Alt = &alt
		}
	}
}

// place 记下坐标。没定到位时有的相机写成 0, 0，当作没有。
func (in *Info) place(lat, lon float64) {
	if math.Abs(lat) > 90 || math.Abs(lon) > 180 || lat == 0 && lon == 0 || math.IsNaN(lat+lon) {
		return
	}
	r := func(v float64) float64 { return math.Round(v*1e6) / 1e6 }
	in.GPS = &GPS{Lat: r(lat), Lon: r(lon)}
}

// date 把 EXIF 的 2006:01:02 15:04:05 换成 2006-01-02T15:04:05；没填的（全是零或空格）返回空串。
func date(b []byte) string {
	t, err := time.Parse("2006:01:02 15:04:05", text(b))
	if err != nil || !sane(t) {
		return ""
	}
	return t.Format("2006-01-02T15:04:05")
}

// sane 挡住相机没设过时间时的日期（1970、1904 年之类）。
func sane(t time.Time) bool { return t.Year() >= 1980 && t.Before(time.Now().AddDate(1, 0, 0)) }

func offset(b []byte) string {
	s := text(b)
	if s == "Z" {
		return "+00:00"
	}
	if len(s) != 6 || s[0] != '+' && s[0] != '-' {
		return ""
	}
	if _, err := time.Parse("-07:00", s); err != nil {
		return ""
	}
	return s
}
