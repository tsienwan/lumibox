package httpsec

import "testing"

func TestSource(t *testing.T) {
	for _, c := range []struct{ ip, source, site string }{
		{"192.0.2.1", "192.0.2.1", ""},
		{"::ffff:192.0.2.1", "192.0.2.1", ""},
		{"127.0.0.1", "127.0.0.1", ""},
		{"::1", "::1", ""},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64", "2001:db8:1::/48"},
		{"2001:db8:1:2::9%eth0", "2001:db8:1:2::/64", "2001:db8:1::/48"},
		{"2001:db8:1:3::", "2001:db8:1:3::/64", "2001:db8:1::/48"},
		{"@", "@", ""},
		{"", "", ""},
	} {
		if s, w := Source(c.ip), Site(c.ip); s != c.source || w != c.site {
			t.Errorf("%q：%q %q，应该是 %q %q", c.ip, s, w, c.source, c.site)
		}
	}
}
