package driver

import "net/http"

// CloneTransport 复制 Env.HTTP() 里的传输，用 edit 改过之后返回；上层包在外面的那些（限速）照样包着。
// 不是标准的传输（改不了 TLS 之类的设置）时 ok 为假。
func CloneTransport(rt http.RoundTripper, edit func(*http.Transport)) (out http.RoundTripper, ok bool) {
	switch t := rt.(type) {
	case *http.Transport:
		t = t.Clone()
		edit(t)
		return t, true
	case interface {
		Unwrap() http.RoundTripper
		Rewrap(http.RoundTripper) http.RoundTripper
	}:
		in, ok := CloneTransport(t.Unwrap(), edit)
		if !ok {
			return nil, false
		}
		return t.Rewrap(in), true
	}
	return nil, false
}
