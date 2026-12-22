// Package notify 把要紧的事（存储掉线、任务失败、有人连着猜密码……）发到面板之外：
// 手机和电脑的浏览器推送、通用 Webhook、Telegram、飞书、邮件。渠道的凭据在凭据库里，发送失败的原因里也不会带出来。
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/settings"
)

// 事件的种类。
const (
	Storage = "storage" // 存储掉线和恢复
	Task    = "task"    // 任务失败
	Offline = "offline" // 离线下载完成
	Receive = "receive" // 有人用收文件链接传来了文件
	Login   = "login"   // 同一个地址连着没通过验证
	Traffic = "traffic" // 每月流量用到提醒线
)

// Kinds 是全部事件，按页面上的顺序。
var Kinds = []string{Storage, Task, Offline, Receive, Login, Traffic}

// Message 是要发出去的一条通知。
type Message struct {
	Event string    `json:"event"`
	Title string    `json:"title"`
	Text  string    `json:"text"`
	Site  string    `json:"site"`
	Link  string    `json:"link,omitempty"` // 去哪一页处理；没配置对外地址时为空
	Time  time.Time `json:"time"`

	path string // 站内的路径，推送里用：设备可能是用另一个地址打开的
}

// Secrets 是凭据库里用到的部分。
type Secrets interface {
	Get(name string) ([]byte, error)
	Put(name string, value []byte) error
	Has(name string) bool
	Delete(name string) error
}

// Result 是一个渠道最近一次发送的结果。
type Result struct {
	At    int64  `json:"at"`
	Error string `json:"error"`
}

const (
	queueLen    = 50
	maxPerHour  = 20 // 同一种事件一小时最多发几条
	sendTimeout = 20 * time.Second
)

// Notifier 发送通知。
type Notifier struct {
	set     *settings.Store
	secrets Secrets
	log     *slog.Logger
	base    string // 对外地址，拼链接用
	ctx     context.Context
	retry   []time.Duration

	mu     sync.Mutex
	queues map[string]chan Message
	last   map[string]Result
	seen   map[string]time.Time // 同一件事隔多久才再发
	hour   map[string]*window

	vapidMu sync.Mutex
	push    *http.Client // 发推送用，测试时换成假的
}

type window struct {
	start time.Time
	n     int
}

// New 创建通知服务；ctx 结束后不再发送。base 是对外地址，没有就是空。
func New(ctx context.Context, set *settings.Store, sec Secrets, base string, log *slog.Logger) *Notifier {
	return &Notifier{set: set, secrets: sec, log: log, base: strings.TrimSuffix(base, "/"), ctx: ctx,
		retry:  []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute},
		queues: map[string]chan Message{}, last: map[string]Result{}, seen: map[string]time.Time{}, hour: map[string]*window{}, push: client}
}

// Wants 报告这种事件现在有没有渠道要发。
func (n *Notifier) Wants(event string) bool {
	v := n.set.Notify()
	if v.Muted(event) {
		return false
	}
	for _, c := range v.Channels {
		if c.Enabled {
			return true
		}
	}
	return false
}

// Send 发一条通知：放进各渠道的队列就返回。key 相同的事在 gap 之内只发一次（key 为空不限制）。
// title 和 text 是中文原文，按通知语言翻译；args 是“名字, 值”成对的占位符。link 是站内页面的路径。
func (n *Notifier) Send(event, key string, gap time.Duration, link, title, text string, args ...string) {
	if !n.Wants(event) {
		return
	}
	v := n.set.Notify()
	more, ok := n.allow(event, key, gap)
	if !ok {
		return
	}
	for i := 1; i < len(args); i += 2 {
		args[i] = Scrub(args[i])
	}
	m := Message{Event: event, Title: tr(v.Lang, title, args...), Text: tr(v.Lang, text, args...), Site: n.site(), Time: time.Now(), path: link}
	if n.base != "" {
		m.Link = n.base + link
	}
	if more {
		m.Text += "\n" + tr(v.Lang, "这一小时同类的通知太多，后面的先不发了。")
	}
	for name, c := range v.Channels {
		if !c.Enabled {
			continue
		}
		select {
		case n.queue(name) <- m:
		default:
			n.log.Warn("通知太多，丢弃了一条", "channel", name, "event", event)
		}
	}
}

func (n *Notifier) site() string {
	if t := n.set.Site().Title; t != "" {
		return t
	}
	return "Lumibox"
}

// allow 按 key 去重，并限制每种事件每小时的条数；last 表示这是这一小时的最后一条。
func (n *Notifier) allow(event, key string, gap time.Duration) (last, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	if key != "" {
		key = event + "\x00" + key
		if now.Before(n.seen[key]) {
			return false, false
		}
		if len(n.seen) > 1000 {
			for k, t := range n.seen {
				if now.After(t) {
					delete(n.seen, k)
				}
			}
		}
	}
	w := n.hour[event]
	if w == nil || now.Sub(w.start) > time.Hour {
		w = &window{start: now}
		n.hour[event] = w
	}
	if w.n >= maxPerHour {
		return false, false
	}
	w.n++
	if key != "" {
		n.seen[key] = now.Add(gap)
	}
	return w.n == maxPerHour, true
}

// queue 返回渠道的发送队列，第一次用到时启动它的发送协程。各渠道分开排队，一个连不上不耽误别的。
func (n *Notifier) queue(name string) chan Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	q := n.queues[name]
	if q == nil {
		q = make(chan Message, queueLen)
		n.queues[name] = q
		go n.run(name, q)
	}
	return q
}

func (n *Notifier) run(name string, q chan Message) {
	for {
		select {
		case <-n.ctx.Done():
			return
		case m := <-q:
			n.deliver(name, m)
		}
	}
}

// deliver 发一条，失败了隔一会儿重试几次。渠道中途被关掉或删掉就不再发。
func (n *Notifier) deliver(name string, m Message) {
	for i := 0; ; i++ {
		c, on := n.set.Notify().Channels[name]
		if !on || !c.Enabled {
			return
		}
		err := n.send(n.ctx, name, n.config(name, c.Config), m)
		n.note(name, err)
		if err == nil || n.ctx.Err() != nil {
			return
		}
		if err == errPushGone {
			n.dropped(name)
			return
		}
		n.log.Warn("通知没有发出去", "channel", name, "event", m.Event, "try", i+1, "err", err)
		if i >= len(n.retry) {
			return
		}
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(n.retry[i]):
		}
	}
}

func (n *Notifier) note(name string, err error) {
	r := Result{At: time.Now().Unix()}
	if err != nil {
		r.Error = err.Error()
	}
	n.mu.Lock()
	n.last[name] = r
	n.mu.Unlock()
}

// send 发到一个渠道。返回的错误里不含地址和凭据。
func (n *Notifier) send(ctx context.Context, name string, cfg map[string]string, m Message) error {
	ch, ok := lookup(name)
	if !ok {
		return ErrNoChannel
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	var err error
	if IsPush(name) {
		err = n.sendPush(ctx, cfg, m)
	} else {
		err = ch.send(ctx, cfg, m)
	}
	var ue *url.Error
	if errors.As(err, &ue) { // url.Error 的文字里有完整地址，而地址里有令牌
		err = ue.Err
	}
	if err == nil || err == errPushGone {
		return err
	}
	s := err.Error()
	for _, f := range ch.fields {
		if v := cfg[f.Name]; f.Secret && len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	return errors.New(s)
}

// Test 立即用给定的配置发一条测试通知（没给的凭据用已经保存的）。
func (n *Notifier) Test(ctx context.Context, name string, in map[string]string) error {
	cfg, err := n.merge(name, in)
	if err != nil {
		return err
	}
	lang := n.set.Notify().Lang
	m := Message{Event: "test", Title: tr(lang, "测试通知"), Text: tr(lang, "看到这条说明通知已经接通。"), Site: n.site(), Time: time.Now(), path: "/@settings?s=notify"}
	if n.base != "" {
		m.Link = n.base + m.path
	}
	if err = n.send(ctx, name, cfg, m); err == errPushGone {
		n.dropped(name)
	}
	return err
}

var urlRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*)://[^\s"'<>，。；）]+`)

// Scrub 把文字里的网址只留到主机名：下载地址、接口地址的路径和参数里常带着令牌。
func Scrub(s string) string {
	return urlRe.ReplaceAllStringFunc(s, func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "…"
		}
		return fmt.Sprintf("%s://%s/…", u.Scheme, u.Host)
	})
}
