package gateway

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 操作记录：路由表里用 logged 给每个会改东西的接口标上动作，处理函数用 note 补上对象。
// 没标的写接口必须列在测试 TestEveryWriteIsLogged 的豁免清单里，新接口忘了标会被测试拦下。

type eventKey struct{}

// logged 给接口加上操作记录：做成了就记一条，出错的不记。
func (s *Server) logged(action string, h handler) handler {
	return func(w http.ResponseWriter, r *http.Request, u *auth.User) error {
		via, client := activity.ViaWeb, ""
		if u != nil && u.Limit != nil {
			via, client = activity.ViaToken, u.Limit.Name
		}
		return s.track(r, u, via, client, action, func(r *http.Request) error { return h(w, r, u) })
	}
}

// track 执行 f，做成了就记一条。
func (s *Server) track(r *http.Request, u *auth.User, via, client, action string, f func(*http.Request) error) error {
	e := &activity.Event{Via: via, Client: client, IP: s.clientIP(r), Action: action}
	by(e, u)
	err := f(r.WithContext(context.WithValue(r.Context(), eventKey{}, e)))
	if err == nil && !e.Skip {
		s.Activity.Add(*e)
	}
	return err
}

// by 填上是谁。访客没有账号，留空。
func by(e *activity.Event, u *auth.User) {
	if u != nil && !u.IsGuest() {
		e.UserID, e.User = u.ID, u.Name
	}
}

// note 返回这个请求的操作记录，处理函数往里补对象和说明。没标动作的接口拿到的是一条不会写下来的。
func note(r *http.Request) *activity.Event {
	if e, ok := r.Context().Value(eventKey{}).(*activity.Event); ok {
		return e
	}
	return &activity.Event{}
}

// noteDeleted 按结果定删除的动作：全进了回收站的记成“移到回收站”，一项都没删成的不记。
func noteDeleted(e *activity.Event, trashed int) {
	e.Skip = len(e.Targets) == 0
	if trashed == len(e.Targets) {
		e.Action = "file.trash"
	}
}

// 验证失败的种类（操作记录里 auth.fail 的 detail）。
const (
	failPassword = "password" // 登录密码
	failName     = "name"     // 用户名不存在
	failCode     = "code"     // 动态码
	failPasskey  = "passkey"
	failOIDC     = "oidc"
	failToken    = "token"   // API 令牌
	failApp      = "app"     // 应用密码
	failFolder   = "folder"  // 目录密码
	failShare    = "share"   // 分享密码
	failReceive  = "receive" // 收文件链接的密码
)

// noteFailed 记一次没通过的验证（同一个地址连着失败的合成一条）。u 为空表示不知道是谁。
func (s *Server) noteFailed(r *http.Request, u *auth.User, via, kind string, targets ...string) {
	e := activity.Event{Via: via, IP: s.clientIP(r), Action: "auth.fail", Detail: kind, Targets: targets}
	by(&e, u)
	s.Activity.Add(e)
}

// loginFailed 记一次失败的登录。只有用户名确实存在才记下来：有人会把密码填进用户名那一格。
func (s *Server) loginFailed(r *http.Request, via, kind, name string) {
	u, err := s.Auth.UserByName(name)
	if err != nil {
		s.noteFailed(r, nil, via, failName)
		return
	}
	s.noteFailed(r, u, via, kind)
}

// sourceOf 返回下载地址的来源，只留主机名：地址里常带着令牌。
func sourceOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme == "magnet" {
		return "magnet"
	}
	return u.Hostname()
}

// sourcesOf 合并一批下载地址的来源，最多写三个。
func sourcesOf(urls []string) string {
	out := []string{}
	for _, raw := range urls {
		if h := sourceOf(strings.TrimSpace(raw)); h != "" && !slices.Contains(out, h) && len(out) < 3 {
			out = append(out, h)
		}
	}
	return strings.Join(out, ", ")
}

// activityPage 是操作记录一次返回的条数。
const activityPage = 100

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	q := r.URL.Query()
	in := activity.Query{Group: q.Get("group"), Text: strings.TrimSpace(q.Get("q")), Limit: activityPage + 1}
	in.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	if in.Group != "" && !slices.Contains(activity.Groups, in.Group) {
		return badRequest("没有这一类操作")
	}
	if v := q.Get("user"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return badRequest("用户编号不对")
		}
		in.User = &id
	}
	list, err := s.Activity.List(in)
	if err != nil {
		return err
	}
	next := int64(0)
	if len(list) > activityPage {
		list = list[:activityPage]
		next = list[activityPage-1].ID
	}
	return writeJSON(w, map[string]any{"items": list, "next": next, "days": s.Settings.Activity().Days})
}
