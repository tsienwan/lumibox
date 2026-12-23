package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"golang.org/x/crypto/argon2"
)

// argon2id 参数（OWASP 推荐的下限之上）：64 MiB 内存、3 轮、并行度 2。
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// 整个进程同时最多算两个：一个就占 64 MiB，用完也要等垃圾回收才放出来，再多小内存的机器会被撑爆。
// 多的排队，一个一般零点几秒；排队的也有上限，排满时最多等几秒，再来的直接报忙。
var (
	hashing = make(chan struct{}, 2)
	queued  atomic.Int32
)

const maxQueued = 32

// argonKey 占一个名额算一次 argon2id；ctx 取消时不再排队。
func argonKey(ctx context.Context, pwd string, salt []byte, t, m uint32, p uint8, n uint32) ([]byte, error) {
	if queued.Add(1) > int32(maxQueued+cap(hashing)) {
		queued.Add(-1)
		return nil, ErrBusy
	}
	defer queued.Add(-1)
	select {
	case hashing <- struct{}{}:
		defer func() { <-hashing }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return argon2.IDKey([]byte(pwd), salt, t, m, p, n), nil
}

// HashPassword 用 argon2id 计算密码哈希，结果自带参数和盐。处理请求时用 Service.Hasher，请求断了就不再排队。
func HashPassword(pwd string) (string, error) { return hashPassword(context.Background(), pwd) }

func hashPassword(ctx context.Context, pwd string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := argonKey(ctx, pwd, salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	if err != nil {
		return "", err
	}
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// CheckPassword 校验密码，常量时间比较。返回错误表示没核对成（请求断了、排队的太多），不能当成密码不对。
func CheckPassword(ctx context.Context, encoded, pwd string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, nil
	}
	var m uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false, nil
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, nil
	}
	got, err := argonKey(ctx, pwd, salt, t, m, p, uint32(len(want)))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1, err
}

// ErrWeakPassword 表示密码太短。
var ErrWeakPassword = errors.New("密码至少要 8 个字符")

// CheckStrength 检查密码强度（目前只看长度，长度比复杂度规则更有用）。
func CheckStrength(pwd string) error {
	if len([]rune(pwd)) < 8 {
		return ErrWeakPassword
	}
	return nil
}
