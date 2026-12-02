package cnbase

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// Num 是一个整数，JSON 里写成数字或字符串都能解析（国内网盘的接口经常混用）。
type Num int64

// UnmarshalJSON 实现 json.Unmarshaler。
func (n *Num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(b)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		*n = Num(v)
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*n = 0
		return nil
	}
	*n = Num(f)
	return nil
}

// Str 是一个字符串，JSON 里写成字符串或数字都能解析。
type Str string

// UnmarshalJSON 实现 json.Unmarshaler。
func (s *Str) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = Str(v)
		return nil
	}
	if string(b) == "null" {
		*s = ""
		return nil
	}
	*s = Str(b)
	return nil
}

// FirstObject 处理“有时是对象、有时是只有一个对象的数组”的字段：返回对象本身或数组的第一项；空数组返回 nil。
func FirstObject(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return raw
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) != nil || len(arr) == 0 {
		return nil
	}
	return arr[0]
}

// TieredPartSize 是阿里系对象存储常用的分片大小：默认 20MB，大文件逐级加大，保证不超过 10000 片。
func TieredPartSize(size int64) int64 {
	const mb, gb = int64(1) << 20, int64(1) << 30
	switch {
	case size > 1<<40:
		return 5 * gb
	case size > 768*gb:
		return 109951163
	case size > 512*gb:
		return 82463373
	case size > 384*gb:
		return 54975582
	case size > 256*gb:
		return 41231687
	case size > 128*gb:
		return 27487791
	}
	return 20 * mb
}
