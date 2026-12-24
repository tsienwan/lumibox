package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/httpsec"
)

// RoleGuest 是访客（没登录的人）。访客不是数据库里的账号。
const RoleGuest = "guest"

// Guest 返回访客身份；root 是访客能看到的根目录。
func Guest(root string) *User { return &User{ID: 0, Name: "guest", Role: RoleGuest, Root: root} }

// IsGuest 报告是不是访客。
func (u *User) IsGuest() bool { return u != nil && u.Role == RoleGuest }

// UserView 是用户管理页上的样子。
type UserView struct {
	User
	Groups    []int64 `json:"groups"`
	TOTP      bool    `json:"totp"`
	Passkeys  int     `json:"passkeys"`
	Avatar    int64   `json:"avatar"` // 头像更新时间，0 表示没有
	CreatedAt int64   `json:"created_at"`
}

// Group 是用户组。
type Group struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// UserInput 是新建或修改用户的参数。Password 为空表示不修改。
type UserInput struct {
	Name     string  `json:"name"`
	Password string  `json:"password"`
	Role     string  `json:"role"`
	Root     string  `json:"root"`
	Disabled bool    `json:"disabled"`
	Groups   []int64 `json:"groups"`
}

func cleanRoot(r string) (string, error) {
	if strings.Contains(r, "..") {
		return "", errors.New("根目录不合法")
	}
	return path.Clean("/" + strings.ReplaceAll(r, `\`, "/")), nil
}

// ListUsers 返回全部用户。
func (s *Service) ListUsers() ([]UserView, error) {
	rs, err := s.db.Query(`SELECT u.id, u.name, u.role, u.root, u.disabled, u.created_at,
		EXISTS(SELECT 1 FROM totp t WHERE t.user_id = u.id),
		(SELECT COUNT(*) FROM passkeys p WHERE p.user_id = u.id),
		COALESCE((SELECT a.updated_at FROM user_avatars a WHERE a.user_id = u.id), 0)
		FROM users u ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []UserView
	for rs.Next() {
		var v UserView
		var dis, totp int
		if err := rs.Scan(&v.ID, &v.Name, &v.Role, &v.Root, &dis, &v.CreatedAt, &totp, &v.Passkeys, &v.Avatar); err != nil {
			return nil, err
		}
		v.Disabled, v.TOTP = dis != 0, totp != 0
		v.Groups = []int64{}
		out = append(out, v)
	}
	gs, err := s.db.Query(`SELECT user_id, group_id FROM user_groups ORDER BY group_id`)
	if err != nil {
		return nil, err
	}
	defer gs.Close()
	idx := map[int64]int{}
	for i, v := range out {
		idx[v.ID] = i
	}
	for gs.Next() {
		var u, g int64
		gs.Scan(&u, &g)
		if i, ok := idx[u]; ok {
			out[i].Groups = append(out[i].Groups, g)
		}
	}
	return out, nil
}

// UserByName 按用户名取用户。
func (s *Service) UserByName(name string) (*User, error) {
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE name = ?`, strings.TrimSpace(name)).Scan(&id); err != nil {
		return nil, err
	}
	return s.UserByID(id)
}

var (
	errNoUser  = errors.New("没有这个用户")
	errNoGroup = errors.New("组不存在")
)

// UserByID 按编号取用户。
func (s *Service) UserByID(id int64) (*User, error) {
	var u User
	var dis int
	err := s.db.QueryRow(`SELECT id, name, role, root, disabled FROM users WHERE id = ?`, id).Scan(&u.ID, &u.Name, &u.Role, &u.Root, &dis)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoUser
	}
	u.Disabled = dis != 0
	return &u, err
}

// SaveUser 新建（id 为 0）或修改用户。管理员不能把自己停用或降级，避免把自己锁在外面。
func (s *Service) SaveUser(actor *User, id int64, in UserInput) (*User, error) {
	if in.Role != RoleAdmin && in.Role != RoleUser {
		return nil, errors.New("角色只能是管理员或普通用户")
	}
	root, err := cleanRoot(in.Root)
	if err != nil {
		return nil, err
	}
	// 动手之前先看：页面开着没刷新时，选着的组可能已经在别处删掉了，不能存到一半才发现。
	for _, g := range in.Groups {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM groups WHERE id = ?`, g).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, errNoGroup
		}
	}
	var u *User
	if id == 0 {
		u, err = s.CreateUser(in.Name, in.Password, in.Role, root)
		if err != nil {
			return nil, err
		}
		id = u.ID
		if in.Disabled {
			s.db.Exec(`UPDATE users SET disabled = 1 WHERE id = ?`, id)
		}
	} else {
		if actor != nil && actor.ID == id && (in.Disabled || in.Role != RoleAdmin) {
			return nil, errors.New("不能停用或降级你自己")
		}
		name := strings.TrimSpace(in.Name)
		if !userNameRe.MatchString(name) {
			return nil, ErrBadName
		}
		res, err := s.db.Exec(`UPDATE users SET name = ?, role = ?, root = ?, disabled = ?, updated_at = ? WHERE id = ?`,
			name, in.Role, root, b2i(in.Disabled), time.Now().Unix(), id)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return nil, ErrNameTaken
			}
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, errNoUser
		}
		if in.Password != "" {
			if err := s.setPasswordID(id, in.Password); err != nil {
				return nil, err
			}
		}
		if in.Disabled {
			s.db.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
		}
	}
	if err := s.setGroups(id, in.Groups); err != nil {
		return nil, err
	}
	return s.UserByID(id)
}

// setGroups 整体替换用户所在的组。
func (s *Service) setGroups(id int64, groups []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM user_groups WHERE user_id = ?`, id); err != nil {
		return err
	}
	for _, g := range groups {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO user_groups(user_id, group_id) VALUES (?, ?)`, id, g); err != nil {
			return errNoGroup
		}
	}
	return tx.Commit()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// DeleteUser 删除用户（连同会话、分享、两步验证等）。不能删除自己。
func (s *Service) DeleteUser(actor *User, id int64) error {
	if actor != nil && actor.ID == id {
		return errors.New("不能删除你自己")
	}
	s.db.Exec(`DELETE FROM rules WHERE subject_kind = 'user' AND subject_id = ?`, id)
	res, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNoUser
	}
	return nil
}

func (s *Service) setPasswordID(id int64, pwd string) error {
	if err := CheckStrength(pwd); err != nil {
		return err
	}
	hash, err := HashPassword(pwd)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE users SET pwd_hash = ?, updated_at = ? WHERE id = ?`, hash, time.Now().Unix(), id); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
	return err
}

// ErrOldPassword 表示改密码时输的原密码不对。
var ErrOldPassword = errors.New("原密码不对")

// ChangePassword 用户自己改密码：必须验证旧密码；成功后其他会话全部失效，当前会话（sid 为 keepSID）保留。
// 原密码也不能一直猜（借到别人开着的浏览器就能来猜），按“用户加来源”单独计数：
// 记错了原密码的人不会连带停掉同一个地址上的登录和 WebDAV，别人在同一个地址猜密码也挡不住他改密码。
func (s *Service) ChangePassword(ctx context.Context, u *User, oldPwd, newPwd, ip, keepSID string) error {
	var hash string
	if err := s.db.QueryRow(`SELECT pwd_hash FROM users WHERE id = ?`, u.ID).Scan(&hash); err != nil {
		return err
	}
	done, err := s.attempt(ctx, fmt.Sprintf("old|%d|%s", u.ID, httpsec.Source(ip)), ip)
	if err != nil {
		return err
	}
	ok := true
	defer func() { done(ok) }()
	good, err := CheckPassword(ctx, hash, oldPwd)
	if err != nil {
		return err
	}
	if ok = good; !ok {
		return ErrOldPassword
	}
	if err := CheckStrength(newPwd); err != nil {
		return err
	}
	nh, err := hashPassword(ctx, newPwd)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE users SET pwd_hash = ?, updated_at = ? WHERE id = ?`, nh, time.Now().Unix(), u.ID); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND sid != ?`, u.ID, keepSID)
	return err
}

// ---- 组 ----

// ListGroups 返回全部组。
func (s *Service) ListGroups() ([]Group, error) {
	rs, err := s.db.Query(`SELECT id, name FROM groups ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Group{}
	for rs.Next() {
		var g Group
		rs.Scan(&g.ID, &g.Name)
		out = append(out, g)
	}
	return out, nil
}

// SaveGroup 新建或改名。
func (s *Service) SaveGroup(id int64, name string) (Group, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 40 {
		return Group{}, errors.New("组名不能为空，最长 40 个字")
	}
	var res sql.Result
	var err error
	if id == 0 {
		res, err = s.db.Exec(`INSERT INTO groups(name, created_at) VALUES (?, ?)`, name, time.Now().Unix())
		if err == nil {
			id, _ = res.LastInsertId()
		}
	} else {
		res, err = s.db.Exec(`UPDATE groups SET name = ? WHERE id = ?`, name, id)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				return Group{}, errNoGroup // 别处已经删掉了
			}
		}
	}
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return Group{}, errors.New("已经有同名的组了")
	}
	return Group{ID: id, Name: name}, err
}

// DeleteGroup 删除组（它的规则也一并删除）。
func (s *Service) DeleteGroup(id int64) error {
	// 存储限定给这个组用时不能直接删：删了限定就跟着没了，存储会对所有人放开。
	var mp string
	err := s.db.QueryRow(`SELECT s.mount_path FROM storage_groups g JOIN storages s ON s.id = g.storage_id WHERE g.group_id = ? ORDER BY s.mount_path LIMIT 1`, id).Scan(&mp)
	if err == nil {
		return fmt.Errorf("存储 %s 限定给这个组使用，请先在存储设置里去掉这个组", mp)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM rules WHERE subject_kind = 'group' AND subject_id = ?`, id); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM groups WHERE id = ?`, id)
	return err
}
