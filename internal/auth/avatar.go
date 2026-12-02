package auth

import (
	"database/sql"
	"errors"
	"time"

	"github.com/tsienwan/lumibox/internal/imgthumb"
)

// AvatarSize 是头像保存的边长（像素）。
const AvatarSize = 256

// ErrNoAvatar 表示用户没有设置头像。
var ErrNoAvatar = errors.New("没有头像")

// SetAvatar 解码上传的图片，居中裁成正方形、缩到 AvatarSize，重新编码成 PNG 后保存。
// 重新编码是为了只留像素：原文件里的元数据、多余的块和任何夹带的内容都不会再发出去。
func (s *Service) SetAvatar(uid int64, raw []byte) (int64, error) {
	img, err := imgthumb.Decode(raw)
	if err != nil {
		return 0, err
	}
	data, err := imgthumb.EncodePNG(imgthumb.Square(img, AvatarSize))
	if err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	_, err = s.db.Exec(`INSERT INTO user_avatars(user_id, data, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`, uid, data, now)
	return now, err
}

// Avatar 返回头像 PNG 和更新时间。
func (s *Service) Avatar(uid int64) ([]byte, int64, error) {
	var data []byte
	var at int64
	err := s.db.QueryRow(`SELECT data, updated_at FROM user_avatars WHERE user_id = ?`, uid).Scan(&data, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, ErrNoAvatar
	}
	return data, at, err
}

// AvatarVersion 返回头像的更新时间；没有头像时是 0。
func (s *Service) AvatarVersion(uid int64) int64 {
	var at int64
	s.db.QueryRow(`SELECT updated_at FROM user_avatars WHERE user_id = ?`, uid).Scan(&at)
	return at
}

// DeleteAvatar 删除头像。
func (s *Service) DeleteAvatar(uid int64) error {
	_, err := s.db.Exec(`DELETE FROM user_avatars WHERE user_id = ?`, uid)
	return err
}
