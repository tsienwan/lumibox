//go:build !unix

package update

import "errors"

// Exec 在这个系统上不可用。
func Exec(path string) error { return errors.New("这个系统不支持自动升级") }
