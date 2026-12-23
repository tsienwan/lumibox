package auth

import (
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strings"
)

// 应用密码和 API 令牌可以限定多个目录（全局路径）。存进数据库前一律整理成“规范形式”：
// 去掉重复的、去掉被别的目录包含的（选了 /a 就不必再列 /a/b），再按字典序排好。
// 包含关系按路径段判断：/photos 不包含 /photos2。根目录包含一切，选了它就只剩它自己。

// MaxScopes 是一个应用密码或 API 令牌最多能限定的目录数。
const MaxScopes = 20

// ErrNoScope 表示一个目录都没选。
var ErrNoScope = errors.New("至少要选一个目录")

// covers 报告目录 dir 是否包含 p（相同也算）。两者都要先 path.Clean 过。
func covers(dir, p string) bool {
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}

// NormalizeScopes 把目录列表整理成规范形式；有不合法的路径、一个都没有或超过 MaxScopes 个时报错。
func NormalizeScopes(in []string) ([]string, error) {
	var all []string
	for _, p := range in {
		c, err := cleanRoot(p)
		if err != nil {
			return nil, err
		}
		all = append(all, c)
	}
	if len(all) == 0 {
		return nil, ErrNoScope
	}
	// 短的在前：包含别人的目录一定比被包含的短，先放进结果里。
	sort.Slice(all, func(i, j int) bool {
		if len(all[i]) != len(all[j]) {
			return len(all[i]) < len(all[j])
		}
		return all[i] < all[j]
	})
	var out []string
	for _, p := range all {
		dup := false
		for _, q := range out {
			if covers(q, p) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, p)
		}
	}
	if len(out) > MaxScopes {
		return nil, errors.New("最多只能限定 20 个目录")
	}
	sort.Strings(out)
	return out, nil
}

// InScopes 报告全局路径 p 是否在某个限定目录里。
func InScopes(scopes []string, p string) bool {
	p = path.Clean("/" + p)
	for _, s := range scopes {
		if covers(path.Clean("/"+s), p) {
			return true
		}
	}
	return false
}

// LeadsTo 返回 p 下面（不含 p 本身）的限定目录：p 是通往它们的上级目录。
func LeadsTo(scopes []string, p string) []string {
	p = path.Clean("/" + p)
	var out []string
	for _, s := range scopes {
		s = path.Clean("/" + s)
		if s != p && covers(p, s) {
			out = append(out, s)
		}
	}
	return out
}

// EncodeScopes 把目录列表写成一行文字：存进数据库、写进签名链接都用它。
func EncodeScopes(s []string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// DecodeScopes 读回 EncodeScopes 写的目录列表。格式不对时返回 nil：调用方据此拒绝这个凭据，而不是放宽成全部目录。
func DecodeScopes(raw string) []string {
	var s []string
	if json.Unmarshal([]byte(raw), &s) != nil || len(s) == 0 {
		return nil
	}
	return s
}
