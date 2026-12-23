// Package rescue 兜住解析文件时的崩溃。
//
// 解码图片、读拍摄信息、打开压缩包的代码（有些是别人写的库）碰到存心做坏的内容可能会崩溃。
// 在处理请求的协程里有 net/http 接着，只断开那一个请求；在自己开的协程里没有人接，整个程序就退出，所有人断线。
// 所以会解析用户文件的地方都用它，当作这个文件读不了。内存不够这类错误它拦不住，要在解析之前先核对大小。
package rescue

import (
	"errors"
	"log/slog"
	"runtime/debug"
)

// ErrBroken 表示解析这个文件时崩溃了。
var ErrBroken = errors.New("这个文件的内容不正常")

// Catch 用在 defer 里：函数崩溃时记下日志，把 *err 换成 ErrBroken。what 说明正在做什么，attrs 是一起记进日志的内容。
func Catch(what string, err *error, attrs ...any) {
	if p := recover(); p != nil {
		slog.Error("解析文件时崩溃", append([]any{"what", what, "panic", p, "stack", string(debug.Stack())}, attrs...)...)
		*err = ErrBroken
	}
}
