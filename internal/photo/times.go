package photo

import (
	"crypto/sha256"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

// Time 是一张照片或一段视频用来分月的时间。Sec 为 0 表示文件里没有记录；
// Wall 为真时 Sec 是拍摄时当地的钟点（当作世界时算出来的秒数），否则是一个确定的时刻。
type Time struct {
	Sec  int64
	Wall bool
}

// Key 是一个文件的一份内容：路径、大小、修改时间都一样就当作没有变。
type Key [16]byte

// KeyOf 算出全局路径 p 的 Key，mtime 是秒。
func KeyOf(p string, size, mtime int64) Key {
	h := sha256.Sum256([]byte(p + "\x00" + strconv.FormatInt(size, 10) + "\x00" + strconv.FormatInt(mtime, 10)))
	return Key(h[:16])
}

// Times 记着读到过的拍摄时间，同一张照片不用再读第二遍。只是缓存，丢了会重新读。
type Times struct{ DB *sql.DB }

const (
	timesBatch = 400
	timesKeep  = 180 * 24 * time.Hour // 这么久没有人看到过的就清掉
	timesTouch = 30 * 24 * time.Hour  // 多久更新一次“上次看到”
)

// Get 取出已经知道的。
func (t Times) Get(keys []Key) (map[Key]Time, error) {
	out := make(map[Key]Time, len(keys))
	now := time.Now()
	for len(keys) > 0 {
		n := min(len(keys), timesBatch)
		in := "(?" + strings.Repeat(",?", n-1) + ")"
		args := make([]any, n, n+2)
		for i, k := range keys[:n] {
			args[i] = k[:]
		}
		keys = keys[n:]
		rs, err := t.DB.Query(`SELECT key, taken, wall FROM photo_times WHERE key IN `+in, args...)
		if err != nil {
			return nil, err
		}
		for rs.Next() {
			var k []byte
			var v Time
			if err := rs.Scan(&k, &v.Sec, &v.Wall); err != nil {
				rs.Close()
				return nil, err
			}
			if len(k) == len(Key{}) {
				out[Key(k)] = v
			}
		}
		if err := rs.Close(); err != nil {
			return nil, err
		}
		args = append([]any{now.Unix(), now.Add(-timesTouch).Unix()}, args...)
		if _, err := t.DB.Exec(`UPDATE photo_times SET seen = ? WHERE seen < ? AND key IN `+in, args...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Put 记下一批，没有拍摄时间的也记，免得每次都去读。
func (t Times) Put(m map[Key]Time) error {
	if len(m) == 0 {
		return nil
	}
	tx, err := t.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`INSERT OR REPLACE INTO photo_times(key, taken, wall, seen) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer st.Close()
	now := time.Now().Unix()
	for k, v := range m {
		if _, err := st.Exec(k[:], v.Sec, v.Wall, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Prune 清掉很久没有人看到过的。
func (t Times) Prune() {
	t.DB.Exec(`DELETE FROM photo_times WHERE seen < ?`, time.Now().Add(-timesKeep).Unix())
}
