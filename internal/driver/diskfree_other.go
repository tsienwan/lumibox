//go:build !linux && !darwin

package driver

func diskFree(string) (int64, bool) { return 0, false }
