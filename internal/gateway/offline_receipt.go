package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

var offlineKeyFormat = regexp.MustCompile("^[0-9a-f]{32}$")

// 只能有一个请求编号。提交时允许不带，带了空值或多个都不能当成普通请求另建任务。
func offlineKey(r *http.Request, required bool) (string, error) {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) == 0 && !required {
		return "", nil
	}
	if len(keys) != 1 || !offlineKeyFormat.MatchString(keys[0]) {
		return "", badRequest("请提供一个由 32 位小写十六进制字符组成的 Idempotency-Key")
	}
	return keys[0], nil
}

func receiptError(err error) error {
	switch {
	case errors.Is(err, task.ErrReceiptGone):
		return &apiError{http.StatusGone, "receipt_gone", err.Error()}
	case errors.Is(err, task.ErrReceiptConflict):
		return &apiError{http.StatusConflict, "idempotency_conflict", err.Error()}
	}
	return err
}

func (s *Server) submitOfflineOnce(u *auth.User, key, title string, p transfer.OfflineParams) (task.Receipt, error) {
	unavailable := s.canOffline(p.Tool, offline.Source{URL: p.URL, Torrent: p.Torrent})
	rec, err := s.Tasks.SubmitOnce(transfer.KindOffline, u.ID, "离线下载 "+title, p, key, unavailable)
	return rec, receiptError(err)
}

// 回执只认当前账号，管理员也不能代查。权限和令牌范围按查询时的全局目标路径重验。
func (s *Server) handleOfflineReceipt(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	w.Header().Set("Cache-Control", "no-store")
	key, err := offlineKey(r, true)
	if err != nil {
		return err
	}
	rec, err := s.Tasks.Receipt(transfer.KindOffline, u.ID, key)
	if err != nil {
		return receiptError(err)
	}
	var p struct {
		Dst string `json:"dst"`
	}
	if json.Unmarshal(rec.Params, &p) != nil || p.Dst == "" ||
		s.Access.Decide(u, p.Dst, access.Offline) != nil || s.Access.Decide(u, p.Dst, access.Write) != nil {
		return task.ErrNotFound
	}
	// 管理员改了用户根目录后，原路径可能仍可访问，但用户眼里的同名目录已经指向别处。
	// 不用 URL.Query，它会悄悄丢掉编码有误的 dst，让本应核对的请求跳过检查。
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return task.ErrNotFound
	}
	if dst, ok := q["dst"]; ok {
		if len(dst) != 1 || dst[0] == "" {
			return task.ErrNotFound
		}
		if g, err := s.userPath(u, dst[0], access.Offline); err != nil || g != p.Dst {
			return task.ErrNotFound
		}
	}
	return writeJSON(w, rec)
}
