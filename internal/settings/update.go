package settings

// Update 是升级方式的设置。
type Update struct {
	// Auto 为真时发现新版本就自动升级；为假（默认）时只提示，由管理员在设置页点“立即升级”。
	Auto bool `json:"auto"`
}

// Update 返回升级设置。
func (s *Store) Update() Update {
	var v Update
	s.get("update", &v)
	return v
}

// SetUpdate 保存升级设置。
func (s *Store) SetUpdate(v Update) error { return s.set("update", v) }
