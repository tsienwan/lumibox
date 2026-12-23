package rescue

import (
	"errors"
	"testing"
)

func TestCatch(t *testing.T) {
	run := func(fn func() error) (err error) {
		defer Catch("测试", &err, "path", "/甲")
		return fn()
	}
	var none []byte
	if err := run(func() error { _ = none[3]; return nil }); err != ErrBroken {
		t.Fatalf("崩溃应该变成 ErrBroken，得到 %v", err)
	}
	other := errors.New("别的错误")
	if err := run(func() error { return other }); err != other {
		t.Fatalf("没有崩溃时不该改动错误，得到 %v", err)
	}
	if err := run(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}
