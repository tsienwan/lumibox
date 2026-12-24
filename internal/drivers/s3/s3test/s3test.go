// Package s3test 是测试用的 S3 服务：数据放在内存里，只做驱动用得到的那些接口，可以让某个请求失败。只在测试里引用。
package s3test

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Object 是一个对象。
type Object struct {
	Body []byte
	ETag string
	Type string
	Meta http.Header // x-amz-meta-*
}

type upload struct {
	key   string
	obj   Object
	parts map[int][]byte
}

// Server 是一个只有一个存储桶的 S3 服务。
type Server struct {
	URL string
	// MaxCopy 是一次 CopyObject 最多能复制多大，超过就拒绝，和真的服务一样。
	MaxCopy int
	// Fail 在处理请求之前调用：返回错误码时请求失败，返回 "hang" 时断开连接。op 是接口名，例如 CopyObject。
	Fail func(op, key string) string
	// After 在请求做完、回话之前调用：返回 true 时断开连接，客户端不知道做成了没有。
	After func(op, key string) bool

	mu      sync.Mutex
	objects map[string]Object
	uploads map[string]*upload
	calls   map[string]int
	seq     int
}

// New 启动一个服务，测试结束时关掉。
func New(t testing.TB) *Server {
	s := &Server{MaxCopy: 1 << 40, objects: map[string]Object{}, uploads: map[string]*upload{}, calls: map[string]int{}}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	s.URL = ts.URL
	return s
}

// Set 直接放一个对象。
func (s *Server) Set(key, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = Object{Body: []byte(body), ETag: sum([]byte(body)), Type: "application/octet-stream"}
}

// Get 返回一个对象。
func (s *Server) Get(key string) (Object, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	return o, ok
}

// Keys 列出全部对象的键，按顺序，用空格隔开。
func (s *Server) Keys() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(slices.Sorted(maps.Keys(s.objects)), " ")
}

// Uploads 返回没做完的分段上传有几个。
func (s *Server) Uploads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}

// Calls 返回某个接口被成功调用了几次。
func (s *Server) Calls(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[op]
}

func sum(b []byte) string {
	h := md5.Sum(b)
	return hex.EncodeToString(h[:])
}

func opOf(r *http.Request, key string) string {
	q := r.URL.Query()
	switch {
	case key == "" && r.Method == http.MethodHead:
		return "HeadBucket"
	case key == "" && q.Has("location"):
		return "GetBucketLocation"
	case key == "" && q.Has("uploads"):
		return "ListMultipartUploads"
	case key == "" && q.Has("delete"):
		return "DeleteObjects"
	case key == "":
		return "ListObjects"
	case q.Has("uploads"):
		return "CreateMultipartUpload"
	case q.Has("partNumber") && r.Header.Get("X-Amz-Copy-Source") != "":
		return "UploadPartCopy"
	case q.Has("partNumber"):
		return "UploadPart"
	case q.Has("uploadId") && r.Method == http.MethodPost:
		return "CompleteMultipartUpload"
	case q.Has("uploadId"):
		return "AbortMultipartUpload"
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		return "CopyObject"
	}
	return map[string]string{http.MethodPut: "PutObject", http.MethodGet: "GetObject", http.MethodHead: "HeadObject", http.MethodDelete: "DeleteObject"}[r.Method]
}

type apiError struct {
	XMLName xml.Name `xml:"Error"`
	Code    string
	Message string
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	op := opOf(r, key)
	body := readBody(r)
	if s.Fail != nil {
		switch code := s.Fail(op, key); code {
		case "":
		case "hang":
			panic(http.ErrAbortHandler)
		default:
			fail(w, http.StatusForbidden, code)
			return
		}
	}
	rec := httptest.NewRecorder()
	s.mu.Lock()
	s.serve(rec, r, op, key, body)
	if rec.Code < 300 {
		s.calls[op]++
	}
	s.mu.Unlock()
	if s.After != nil && s.After(op, key) {
		panic(http.ErrAbortHandler)
	}
	maps.Copy(w.Header(), rec.Header())
	w.WriteHeader(rec.Code)
	w.Write(rec.Body.Bytes())
}

// readBody 读出请求体；明文连接上 minio-go 用带签名的分块编码，要拆开。
func readBody(r *http.Request) []byte {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		b, _ := io.ReadAll(r.Body)
		return b
	}
	var out []byte
	br := bufio.NewReader(r.Body)
	for {
		line, err := br.ReadString('\n')
		size, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, e := strconv.ParseInt(size, 16, 64)
		if err != nil || e != nil || n == 0 {
			io.Copy(io.Discard, br)
			return out
		}
		chunk := make([]byte, n)
		io.ReadFull(br, chunk)
		out = append(out, chunk...)
		br.ReadString('\n')
	}
}

func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	xml.NewEncoder(w).Encode(apiError{Code: code, Message: "测试"})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, op, key string, body []byte) {
	q := r.URL.Query()
	src := func() (Object, bool) {
		p, _ := url.PathUnescape(r.Header.Get("X-Amz-Copy-Source"))
		_, k, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
		o, ok := s.objects[k]
		return o, ok
	}
	type copied struct {
		XMLName      xml.Name `xml:"CopyObjectResult"`
		ETag         string
		LastModified string
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	switch op {
	case "HeadBucket":
	case "GetBucketLocation":
		io.WriteString(w, `<LocationConstraint></LocationConstraint>`)
	case "ListObjects":
		s.listObjects(w, q, now)
	case "ListMultipartUploads":
		io.WriteString(w, `<ListMultipartUploadsResult>`)
		for id, u := range s.uploads {
			if strings.HasPrefix(u.key, q.Get("prefix")) {
				fmt.Fprintf(w, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>%s</Initiated></Upload>`, u.key, id, now)
			}
		}
		io.WriteString(w, `</ListMultipartUploadsResult>`)
	case "DeleteObjects":
		var in struct{ Object []struct{ Key string } }
		xml.Unmarshal(body, &in)
		for _, o := range in.Object {
			delete(s.objects, o.Key)
		}
		io.WriteString(w, `<DeleteResult></DeleteResult>`)
	case "PutObject":
		s.objects[key] = Object{Body: body, ETag: sum(body), Type: r.Header.Get("Content-Type"), Meta: metaOf(r.Header)}
		w.Header().Set("ETag", `"`+sum(body)+`"`)
	case "HeadObject", "GetObject":
		o, ok := s.objects[key]
		if !ok {
			fail(w, 404, "NoSuchKey")
			return
		}
		maps.Copy(w.Header(), o.Meta)
		w.Header().Set("ETag", `"`+o.ETag+`"`)
		w.Header().Set("Content-Type", o.Type)
		w.Header().Set("Content-Length", strconv.Itoa(len(o.Body)))
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		if op == "GetObject" {
			w.Write(o.Body)
		}
	case "DeleteObject":
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case "CopyObject":
		o, ok := src()
		if !ok {
			fail(w, 404, "NoSuchKey")
			return
		}
		if len(o.Body) > s.MaxCopy {
			fail(w, 400, "InvalidRequest")
			return
		}
		s.objects[key] = o
		xml.NewEncoder(w).Encode(copied{ETag: o.ETag, LastModified: now})
	case "CreateMultipartUpload":
		s.seq++
		id := "u" + strconv.Itoa(s.seq)
		s.uploads[id] = &upload{key: key, obj: Object{Type: r.Header.Get("Content-Type"), Meta: metaOf(r.Header)}, parts: map[int][]byte{}}
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
	case "UploadPart", "UploadPartCopy", "CompleteMultipartUpload", "AbortMultipartUpload":
		u := s.uploads[q.Get("uploadId")]
		if u == nil {
			fail(w, 404, "NoSuchUpload")
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		switch op {
		case "UploadPart":
			u.parts[n] = body
			w.Header().Set("ETag", `"`+sum(body)+`"`)
		case "UploadPartCopy":
			o, ok := src()
			var a, b int
			if _, err := fmt.Sscanf(r.Header.Get("X-Amz-Copy-Source-Range"), "bytes=%d-%d", &a, &b); err != nil || !ok || b >= len(o.Body) {
				fail(w, 400, "InvalidRange")
				return
			}
			u.parts[n] = o.Body[a : b+1]
			xml.NewEncoder(w).Encode(copied{ETag: sum(u.parts[n]), LastModified: now})
		case "CompleteMultipartUpload":
			nums := slices.Sorted(maps.Keys(u.parts))
			for i, n := range nums {
				if last := i == len(nums)-1; !last && len(u.parts[n]) != len(u.parts[nums[0]]) || len(u.parts[n]) > len(u.parts[nums[0]]) {
					fail(w, 400, "InvalidPart") // R2 要求除最后一段外都一样大
					return
				}
				u.obj.Body = append(u.obj.Body, u.parts[n]...)
			}
			u.obj.ETag = sum(u.obj.Body) + "-" + strconv.Itoa(len(nums))
			s.objects[u.key] = u.obj
			delete(s.uploads, q.Get("uploadId"))
			fmt.Fprintf(w, `<CompleteMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><ETag>%s</ETag></CompleteMultipartUploadResult>`, u.obj.ETag)
		default:
			delete(s.uploads, q.Get("uploadId"))
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		fail(w, 400, "NotImplemented")
	}
}

func metaOf(h http.Header) http.Header {
	out := http.Header{}
	for k, v := range h {
		if strings.HasPrefix(k, "X-Amz-Meta-") {
			out[k] = v
		}
	}
	return out
}

func (s *Server) listObjects(w io.Writer, q url.Values, now string) {
	type content struct {
		Key, ETag, LastModified string
		Size                    int
	}
	var out struct {
		XMLName        xml.Name `xml:"ListBucketResult"`
		Contents       []content
		CommonPrefixes []struct{ Prefix string }
		EncodingType   string
	}
	seen := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(s.objects)) {
		rest, ok := strings.CutPrefix(k, q.Get("prefix"))
		if !ok {
			continue
		}
		if d := q.Get("delimiter"); d != "" {
			if i := strings.Index(rest, d); i >= 0 {
				if p := q.Get("prefix") + rest[:i+1]; !seen[p] {
					seen[p] = true
					out.CommonPrefixes = append(out.CommonPrefixes, struct{ Prefix string }{url.QueryEscape(p)})
				}
				continue
			}
		}
		o := s.objects[k]
		out.Contents = append(out.Contents, content{Key: url.QueryEscape(k), ETag: `"` + o.ETag + `"`, LastModified: now, Size: len(o.Body)})
	}
	out.EncodingType = "url"
	xml.NewEncoder(w).Encode(out)
}
