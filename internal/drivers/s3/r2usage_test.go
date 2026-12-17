package s3

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

// R2 用量：每个存储桶取最新一条空间统计相加，操作按 A 类、B 类归类，删除类不计。
func TestR2Usage(t *testing.T) {
	var gotAuth, gotAccount string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var in struct {
			Variables map[string]string `json:"variables"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &in)
		gotAccount = in.Variables["account"]
		io.WriteString(w, `{"data":{"viewer":{"accounts":[{
			"storage":[
				{"max":{"objectCount":10,"payloadSize":1000,"metadataSize":24},"dimensions":{"datetime":"2026-12-17T10:00:00Z","bucketName":"files"}},
				{"max":{"objectCount":3,"payloadSize":300,"metadataSize":0},"dimensions":{"datetime":"2026-12-17T10:00:00Z","bucketName":"photos"}},
				{"max":{"objectCount":9,"payloadSize":900,"metadataSize":24},"dimensions":{"datetime":"2026-12-17T09:00:00Z","bucketName":"files"}}
			],
			"ops":[
				{"sum":{"requests":5},"dimensions":{"actionType":"PutObject"}},
				{"sum":{"requests":7},"dimensions":{"actionType":"ListObjects"}},
				{"sum":{"requests":100},"dimensions":{"actionType":"GetObject"}},
				{"sum":{"requests":4},"dimensions":{"actionType":"HeadObject"}},
				{"sum":{"requests":9},"dimensions":{"actionType":"DeleteObject"}}
			]}]}},"errors":null}`)
	}))
	defer ts.Close()
	old := cfGraphQL
	cfGraphQL = ts.URL
	defer func() { cfGraphQL = old }()

	s := &S3{http: ts.Client(), cfg: Config{r2Account: "acct", r2Token: "tok"}}
	u, err := s.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok" || gotAccount != "acct" {
		t.Fatalf("请求不对：%q %q", gotAuth, gotAccount)
	}
	if u.Used != 1324 || u.Objects != 13 || u.ClassA != 12 || u.ClassB != 104 || u.Total != -1 {
		t.Fatalf("用量不对：%+v", u)
	}

	// 没填令牌时不支持。
	if _, err := (&S3{}).Usage(context.Background()); err != driver.ErrNotSupported {
		t.Fatalf("没填令牌应该返回 ErrNotSupported：%v", err)
	}
	// 令牌无效。
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer bad.Close()
	cfGraphQL = bad.URL
	if _, err := s.Usage(context.Background()); err == nil || !strings.Contains(err.Error(), "令牌") {
		t.Fatalf("令牌无效应该说明：%v", err)
	}
}
