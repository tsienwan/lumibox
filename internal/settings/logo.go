package settings

import (
	"database/sql"
	"errors"
	"time"

	"github.com/tsienwan/lumibox/internal/imgthumb"
)

// LogoSize 是站点标志保存的边长（像素）。图片等比缩进这个正方形，不裁剪。
const LogoSize = 256

// ErrNoLogo 表示没有设置站点标志，界面用默认标志。
var ErrNoLogo = errors.New("没有设置站点标志")

// SetLogo 解码上传的图片，等比缩进 LogoSize 的正方形、重新编码成 PNG 后保存，返回更新时间（也是版本号）。
func (s *Store) SetLogo(raw []byte) (int64, error) {
	img, err := imgthumb.Decode(raw)
	if err != nil {
		return 0, err
	}
	data, err := imgthumb.EncodePNG(imgthumb.Contain(img, LogoSize))
	if err != nil {
		return 0, err
	}
	now := time.Now().UnixMilli()
	_, err = s.db.Exec(`INSERT INTO site_logo(id, data, updated_at) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`, data, now)
	return now, err
}

// Logo 返回站点标志 PNG 和更新时间。
func (s *Store) Logo() ([]byte, int64, error) {
	var data []byte
	var at int64
	err := s.db.QueryRow(`SELECT data, updated_at FROM site_logo WHERE id = 1`).Scan(&data, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, ErrNoLogo
	}
	return data, at, err
}

// LogoVersion 返回站点标志的更新时间；没有设置时是 0。
func (s *Store) LogoVersion() int64 {
	var at int64
	s.db.QueryRow(`SELECT updated_at FROM site_logo WHERE id = 1`).Scan(&at)
	return at
}

// DeleteLogo 去掉站点标志，回到默认标志。
func (s *Store) DeleteLogo() error {
	_, err := s.db.Exec(`DELETE FROM site_logo WHERE id = 1`)
	return err
}
