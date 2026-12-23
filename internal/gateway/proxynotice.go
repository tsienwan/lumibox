package gateway

import (
	"net/http"
	"net/netip"
	"slices"
	"sync"
)

// 前面有反向代理却没登记为可信时，看到的来源都是代理自己：所有人算成同一个来源，一个人输错几次密码，谁都登录不了，
// 操作记录里也只有代理的地址。这里认出这种情况，在日志里和管理员的设置页上提醒，写明该填哪个地址。
//
// 不能替他默认信任回环地址：很多人用端口转发把服务带出去，来源也是回环地址，那里的 X-Forwarded-For 谁都能编。

// proxyNotices 是带着 X-Forwarded-For、从本机或内网连过来，却不在可信名单里的地址。改名单要重启，所以只放在内存里。
type proxyNotices struct {
	mu    sync.Mutex
	addrs []string
}

// 最多记几个：内网里的人也能随便带这个头，不能一直往上加。
const maxProxyNotices = 3

func (n *proxyNotices) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.addrs)
}

// add 记下一个地址，报告是不是第一次见。
func (n *proxyNotices) add(a string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.addrs) == maxProxyNotices || slices.Contains(n.addrs, a) {
		return false
	}
	n.addrs = append(n.addrs, a)
	return true
}

// noticeProxy 看这个请求像不像是没登记的反向代理转来的。直连方是公网地址时不提醒：那多半是有人自己带的头，不能让管理员去信任他。
func (s *Server) noticeProxy(r *http.Request) {
	if len(r.Header["X-Forwarded-For"]) == 0 {
		return
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return
	}
	a := ap.Addr().Unmap()
	if !a.IsLoopback() && !a.IsPrivate() || s.trusted(a) {
		return
	}
	if s.proxies.add(a.String()) {
		s.Log.Warn("请求像是从反向代理转来的，但它不在可信名单里：经它来的人都算成同一个来源，有人输错几次密码，所有人都暂时登录不了。"+
			"是自己的反向代理就把这个地址加进 LUMIBOX_TRUSTED_PROXIES 再重启；只转发端口的程序不要加", "proxy", a.String())
	}
}
