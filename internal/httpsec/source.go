package httpsec

import "net/netip"

// Source 把客户端地址归到一个来源，限速和访问记录都按它算：IPv4 就是地址本身，IPv6 归到 /64。
// 一条普通的 IPv6 线路就有一整个 /64，里面的地址可以随便换，按单个地址算等于没算。认不出的地址原样返回。
func Source(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() || a.IsLoopback() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}

// Site 返回 IPv6 地址所在的 /48，一般是一个机构或一条线路能拿到的最大一段；不是 IPv6 时返回空。
func Site(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Unmap().Is6() || a.IsLoopback() {
		return ""
	}
	p, _ := a.WithZone("").Prefix(48)
	return p.String()
}
