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
var hashing = make(chan struct{}, 2)

const maxQueued = 32

// 排队分两组，各排各的。目录、分享、收文件链接的密码没有账号的人也会知道，用对的密码一直发又不算猜错、不受次数限制：
// 和登录排在一起的话，他一个人就能把队伍占满，让所有人都登录不了。这一组同时只算一个，另一个名额总是留给登录。
var (
	signIn = newHashQueue(2) // 登录、再验证身份、改密码，还有登录着的人给目录、分享设的新密码
	byLink = newHashQueue(1) // 核对目录、分享、收文件链接的密码
)

type hashQueue struct {
	turn  chan struct{} // 这一组同时最多算几个
	count atomic.Int32  // 在算的加上在排队的
}

func newHashQueue(n int) *hashQueue { return &hashQueue{turn: make(chan struct{}, n)} }

// argonKey 在 q 里排队，占到名额后算一次 argon2id；ctx 取消时不再排队。
func (q *hashQueue) argonKey(ctx context.Context, pwd string, salt []byte, t, m uint32, p uint8, n uint32) ([]byte, error) {
	if q.count.Add(1) > int32(maxQueued+cap(q.turn)) {
		q.count.Add(-1)
		return nil, ErrBusy
	}
	defer q.count.Add(-1)
	for _, c := range []chan struct{}{q.turn, hashing} {
		select {
		case c <- struct{}{}:
			defer func() { <-c }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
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
	key, err := signIn.argonKey(ctx, pwd, salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	if err != nil {
		return "", err
	}
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// CheckPassword 校验密码，常量时间比较。返回错误表示没核对成（请求断了、排队的太多），不能当成密码不对。
func CheckPassword(ctx context.Context, encoded, pwd string) (bool, error) {
	return signIn.check(ctx, encoded, pwd)
}

func (q *hashQueue) check(ctx context.Context, encoded, pwd string) (bool, error) {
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
	got, err := q.argonKey(ctx, pwd, salt, t, m, p, uint32(len(want)))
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
