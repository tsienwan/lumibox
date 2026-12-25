package task

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"
)

// Receipt 只给调用方任务身份。参数仅在内部核对权限和重放请求时使用。
type Receipt struct {
	Task      int64  `json:"task"`
	CreatedAt int64  `json:"created_at"`
	Params    []byte `json:"-"`
}

var (
	ErrReceiptGone     = errors.New("这次请求的任务已清理，请勿重复提交")
	ErrReceiptConflict = errors.New("这个请求编号已经用于其他下载")
)

type receiptDB interface {
	QueryRow(string, ...any) *sql.Row
}

// lookupReceipt 用一次查询核对任务身份。清理任务会在同一个事务里把 task_id 置空，
// 即使手工重新写入相同编号和时间的任务，也不能用旧回执认领。
func lookupReceipt(db receiptDB, kind string, creator int64, hash []byte) (Receipt, error) {
	var r Receipt
	var ref, id sql.NullInt64
	err := db.QueryRow(`SELECT r.task_id, t.id, r.created_at, t.params FROM task_receipts r
		LEFT JOIN tasks t ON t.id = r.task_id AND t.creator_id = r.creator_id AND t.created_at = r.created_at AND t.kind = ?
		WHERE r.creator_id = ? AND r.key_hash = ?`, kind, creator, hash).Scan(&ref, &id, &r.CreatedAt, &r.Params)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, ErrNotFound
	}
	if err != nil {
		return Receipt{}, err
	}
	// 只有外键已置空才确认任务已清理。关联还在、身份却对不上时，既不能指认原任务，也不能重新提交。
	if !ref.Valid {
		return Receipt{}, ErrReceiptGone
	}
	if !id.Valid {
		return Receipt{}, ErrReceiptConflict
	}
	r.Task = id.Int64
	return r, nil
}

// Receipt 凭账号和请求编号找回任务。调用方仍需根据任务参数检查当前权限。
func (m *Manager) Receipt(kind string, creator int64, key string) (Receipt, error) {
	hash := sha256.Sum256([]byte(key))
	r, err := lookupReceipt(m.db, kind, creator, hash[:])
	if errors.Is(err, ErrReceiptConflict) {
		return Receipt{}, ErrNotFound
	}
	return r, err
}

// SubmitOnce 同一账号的同一请求只创建一次任务。unavailable 是工具当前不可用的原因，
// 只影响新建，不影响取回原任务。调用方必须先检查权限，params 应为规范化的、带版本号的任务参数。
func (m *Manager) SubmitOnce(kind string, creator int64, title string, params any, key string, unavailable error) (Receipt, error) {
	raw, err := m.prepare(kind, params)
	if err != nil {
		return Receipt{}, err
	}
	hash := sha256.Sum256([]byte(key))
	// store 的事务开始时就取写锁。多个提交同时到达，也只有一个能看到编号未用过。
	tx, err := m.db.Begin()
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	r, err := lookupReceipt(tx, kind, creator, hash[:])
	if err == nil {
		if !bytes.Equal(r.Params, raw) {
			return Receipt{}, ErrReceiptConflict
		}
		return r, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Receipt{}, err
	}
	if unavailable != nil {
		return Receipt{}, unavailable
	}
	r.CreatedAt = time.Now().Unix()
	res, err := tx.Exec(insertTask, kind, Waiting, creator, title, string(raw), r.CreatedAt)
	if err != nil {
		return Receipt{}, err
	}
	if r.Task, err = res.LastInsertId(); err != nil {
		return Receipt{}, err
	}
	if _, err := tx.Exec(`INSERT INTO task_receipts(creator_id, key_hash, task_id, created_at) VALUES (?, ?, ?, ?)`, creator, hash[:], r.Task, r.CreatedAt); err != nil {
		return Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return Receipt{}, err
	}
	m.poke(kind)
	return r, nil
}
