package photo

import (
	"encoding/binary"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// HEIC、AVIF、MP4 和 MOV 都是一层套一层的“盒子”：4 字节长度、4 字节类型、内容。

type box struct {
	typ      string
	off, end int64 // 内容的范围
}

// boxes 逐个返回 [off, end) 里的盒子，f 返回 false 时停下。最多看 60 个。
func boxes(f *file, off, end int64, fn func(box) bool) error {
	for range 60 {
		if off+8 > end {
			return nil
		}
		h, err := f.at(off, 16)
		if err != nil || len(h) < 8 {
			return errBad
		}
		n, start := int64(binary.BigEndian.Uint32(h)), off+8
		switch n {
		case 0: // 一直到结尾
			n = end - off
		case 1: // 长度写在后面的 8 个字节里
			if len(h) < 16 {
				return errBad
			}
			n, start = int64(binary.BigEndian.Uint64(h[8:])), off+16
		}
		if n < start-off || n > end-off {
			return errBad
		}
		if !fn(box{string(h[4:8]), start, off + n}) {
			return nil
		}
		off += n
	}
	return nil
}

func (in *Info) bmff(f *file) error {
	return boxes(f, 0, f.size, func(b box) bool {
		switch b.typ {
		case "meta":
			in.heif(f, b)
			return false
		case "moov":
			in.movie(f, b)
			return false
		}
		return true
	})
}

// heif 从 HEIC / AVIF 的 meta 盒子里找到 EXIF 放在哪里，再去读那一段。
func (in *Info) heif(f *file, m box) {
	raw, err := f.at(m.off, m.end-m.off)
	if err != nil || len(raw) < 4 {
		return
	}
	mem := &file{memory(raw), int64(len(raw))} // 之后都在内存里解析
	var id uint32
	var idat, iloc box
	boxes(mem, 4, mem.size, func(b box) bool {
		body := raw[b.off:min(b.end, int64(len(raw)))]
		switch b.typ {
		case "iinf":
			id = exifItem(mem, b, body)
		case "iloc":
			iloc = b
		case "idat":
			idat = b
		case "iprp":
			boxes(mem, b.off, b.end, func(c box) bool {
				if c.typ == "ipco" {
					boxes(mem, c.off, c.end, func(p box) bool {
						// 拼接的 HEIC 每一小块也有尺寸，取最大的那个。
						if v := raw[p.off:min(p.end, int64(len(raw)))]; p.typ == "ispe" && len(v) >= 12 {
							w, h := dim(float64(binary.BigEndian.Uint32(v[4:]))), dim(float64(binary.BigEndian.Uint32(v[8:])))
							if w*h > in.Width*in.Height {
								in.Width, in.Height = w, h
							}
						}
						return true
					})
				}
				return true
			})
		}
		return true
	})
	if id == 0 || iloc.typ == "" {
		return
	}
	off, n, inIdat := itemAt(raw[iloc.off:min(iloc.end, int64(len(raw)))], id)
	src := f
	if inIdat {
		src, off = mem, off+idat.off
	}
	if n < 8 {
		return
	}
	b, err := src.at(off, n)
	if err != nil || len(b) < 8 {
		return
	}
	// 开头 4 个字节说明 TIFF 结构从哪里开始。
	skip := int64(binary.BigEndian.Uint32(b)) + 4
	if skip >= int64(len(b)) {
		return
	}
	in.exif(b[skip:])
}

// exifItem 在 iinf 里找到类型是 Exif 的条目编号。
func exifItem(mem *file, b box, body []byte) uint32 {
	if len(body) < 6 {
		return 0
	}
	first := b.off + 6
	if body[0] != 0 {
		first += 2
	}
	var id uint32
	n := 0
	for off := first; off < b.end && n < 2000 && id == 0; n++ {
		var next int64
		boxes(mem, off, b.end, func(e box) bool {
			next = e.end
			v, err := mem.at(e.off, 12)
			if e.typ != "infe" || err != nil || len(v) < 12 {
				return false
			}
			switch {
			case v[0] == 2 && string(v[8:12]) == "Exif":
				id = uint32(binary.BigEndian.Uint16(v[4:]))
			case v[0] == 3:
				if w, err := mem.at(e.off+10, 4); err == nil && string(w) == "Exif" {
					id = binary.BigEndian.Uint32(v[4:])
				}
			}
			return false
		})
		if next <= off {
			break
		}
		off = next
	}
	return id
}

// itemAt 在 iloc 里查一个条目在文件里的位置（只取第一段）。
func itemAt(b []byte, id uint32) (off, n int64, inIdat bool) {
	bad := false
	take := func(k int) int64 {
		if bad || len(b) < k {
			bad = true
			return 0
		}
		var v uint64
		for _, c := range b[:k] {
			v = v<<8 | uint64(c)
		}
		b = b[k:]
		return int64(v & (1<<62 - 1))
	}
	ver := take(1)
	take(3)
	x, y := take(1), take(1)
	offSize, lenSize, baseSize, idxSize := int(x>>4), int(x&15), int(y>>4), int(y&15)
	if ver > 2 || offSize > 8 || lenSize > 8 || baseSize > 8 || idxSize > 8 {
		return 0, 0, false
	}
	if ver == 0 {
		idxSize = 0
	}
	short := 2
	if ver == 2 {
		short = 4
	}
	for count := take(short); count > 0 && !bad; count-- {
		item, method := take(short), int64(0)
		if ver > 0 {
			method = take(2) & 15
		}
		take(2)
		base := take(baseSize)
		for k, ext := int64(0), take(2); k < ext && !bad; k++ {
			take(idxSize)
			o, l := take(offSize), take(lenSize)
			if k == 0 && !bad && uint32(item) == id && method <= 1 {
				return base + o, l, method == 1
			}
		}
	}
	return 0, 0, false
}

type memory []byte

func (m memory) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m)) {
		return 0, errBad
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, errBad
	}
	return n, nil
}

const macEpoch = 2082844800 // 1904-01-01 到 1970-01-01 的秒数

// movie 从视频的 moov 盒子里取录制时间；iPhone 拍的还有当地时间、机型和坐标。
func (in *Info) movie(f *file, m box) {
	boxes(f, m.off, m.end, func(b box) bool {
		switch b.typ {
		case "mvhd":
			v, err := f.at(b.off, 12)
			if err != nil || len(v) < 12 {
				return true
			}
			sec := int64(binary.BigEndian.Uint32(v[4:]))
			if v[0] == 1 {
				sec = int64(binary.BigEndian.Uint64(v[4:]))
			}
			if t := time.Unix(sec-macEpoch, 0).UTC(); sec > macEpoch && sane(t) {
				in.Taken, in.Zone = t.Format("2006-01-02T15:04:05"), "Z"
			}
		case "trak":
			in.track(f, b)
		case "udta":
			in.userData(f, b)
		case "meta":
			in.quicktime(f, b)
		}
		return true
	})
}

// track 从画面轨道的 tkhd 里取尺寸（声音轨道是 0×0）。
func (in *Info) track(f *file, t box) {
	boxes(f, t.off, t.end, func(b box) bool {
		if b.typ != "tkhd" {
			return true
		}
		v, err := f.at(b.off, 96)
		at := 76
		if err == nil && v[0] == 1 {
			at = 88
		}
		if err != nil || len(v) < at+8 {
			return false
		}
		w, h := int(binary.BigEndian.Uint32(v[at:])>>16), int(binary.BigEndian.Uint32(v[at+4:])>>16)
		if w*h > in.Width*in.Height {
			in.Width, in.Height = w, h
			// 竖着拍的：矩阵把画面转了 90 度。
			if a, b := binary.BigEndian.Uint32(v[at-36:]), binary.BigEndian.Uint32(v[at-32:]); a == 0 && b != 0 {
				in.Width, in.Height = h, w
			}
		}
		return false
	})
}

var iso6709 = regexp.MustCompile(`^([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)`)

func (in *Info) location(s string) {
	if m := iso6709.FindStringSubmatch(s); m != nil {
		lat, _ := strconv.ParseFloat(m[1], 64)
		lon, _ := strconv.ParseFloat(m[2], 64)
		in.place(lat, lon)
	}
}

// userData 读安卓手机写在 udta 里的坐标（©xyz）。
func (in *Info) userData(f *file, u box) {
	boxes(f, u.off, u.end, func(b box) bool {
		if b.typ == "\xa9xyz" {
			// 盒子里的内容可能比文字前面那 4 个字节还短。
			if v, err := f.at(b.off, min(64, b.end-b.off)); err == nil && len(v) > 4 {
				in.location(text(v[4:]))
			}
		}
		return true
	})
}

// quicktime 读 iPhone 写在 moov/meta 里的几项。
func (in *Info) quicktime(f *file, m box) {
	raw, err := f.at(m.off, m.end-m.off)
	if err != nil {
		return
	}
	mem := &file{memory(raw), int64(len(raw))}
	var keys []string
	boxes(mem, 0, mem.size, func(b box) bool {
		body := raw[b.off:min(b.end, int64(len(raw)))]
		switch b.typ {
		case "keys":
			for p := body[min(8, len(body)):]; len(p) >= 8 && len(keys) < 200; {
				n := int(binary.BigEndian.Uint32(p))
				if n < 8 || n > len(p) {
					break
				}
				keys = append(keys, string(p[8:n]))
				p = p[n:]
			}
		case "ilst":
			boxes(mem, b.off, b.end, func(it box) bool {
				i := int(binary.BigEndian.Uint32([]byte(it.typ)))
				v := raw[it.off:min(it.end, int64(len(raw)))]
				// data 盒子：长度、类型、种类（1 是文字）、地区，然后是内容。
				if i < 1 || i > len(keys) || len(v) < 16 || string(v[4:8]) != "data" || binary.BigEndian.Uint32(v[8:]) != 1 {
					return true
				}
				s := text(v[16:])
				switch strings.TrimPrefix(keys[i-1], "com.apple.quicktime.") {
				case "make":
					in.Make = s
				case "model":
					in.Model = s
				case "location.ISO6709":
					in.location(s)
				case "creationdate":
					if t, err := time.Parse("2006-01-02T15:04:05-0700", s); err == nil && sane(t) {
						in.Taken, in.Zone = t.Format("2006-01-02T15:04:05"), t.Format("-07:00")
					}
				}
				return true
			})
		}
		return true
	})
}
