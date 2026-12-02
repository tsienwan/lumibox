package s3

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

type mapEnv map[string]any

func (m mapEnv) Config(dst any) error {
	b, _ := json.Marshal(map[string]any(m))
	return json.Unmarshal(b, dst)
}
func (mapEnv) SaveSecret(string, string) error { return nil }
func (mapEnv) HTTP() *http.Client              { return http.DefaultClient }
func (mapEnv) Logger() *slog.Logger            { return slog.Default() }
func (mapEnv) Limits() driver.Limits           { return driver.Limits{UploadConcurrency: 1} }

func build(t *testing.T, slug string, cfg mapEnv) (Config, error) {
	t.Helper()
	for _, p := range presets() {
		if p.slug == slug {
			var c Config
			err := presetEnv{cfg, p.build}.Config(&c)
			return c, err
		}
	}
	t.Fatalf("没有预设 %s", slug)
	return Config{}, nil
}

func TestPresetEndpoints(t *testing.T) {
	base := func(extra map[string]any) mapEnv {
		m := mapEnv{"bucket": "files", "access_key": "AK", "secret_key": "SK", "presign": true}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		slug     string
		extra    map[string]any
		endpoint string
		region   string
		virtual  bool
	}{
		{"cloudflare-r2", map[string]any{"account_id": "0123abcd", "jurisdiction": "default"}, "https://0123abcd.r2.cloudflarestorage.com", "auto", false},
		{"cloudflare-r2", map[string]any{"account_id": "0123abcd", "jurisdiction": "eu"}, "https://0123abcd.eu.r2.cloudflarestorage.com", "auto", false},
		{"aws-s3", map[string]any{"region": "ap-northeast-1"}, "https://s3.ap-northeast-1.amazonaws.com", "ap-northeast-1", true},
		{"backblaze-b2", map[string]any{"region": "us-west-004"}, "https://s3.us-west-004.backblazeb2.com", "us-west-004", false},
		{"aliyun-oss", map[string]any{"region": "oss-cn-hangzhou"}, "https://oss-cn-hangzhou.aliyuncs.com", "oss-cn-hangzhou", true},
		{"tencent-cos", map[string]any{"region": "ap-guangzhou"}, "https://cos.ap-guangzhou.myqcloud.com", "ap-guangzhou", true},
		{"minio", map[string]any{"endpoint": "https://minio.example.com:9000"}, "https://minio.example.com:9000", "", false},
	}
	for _, c := range cases {
		cfg, err := build(t, c.slug, base(c.extra))
		if err != nil {
			t.Fatalf("%s：%v", c.slug, err)
		}
		if cfg.Endpoint != c.endpoint || cfg.Region != c.region || cfg.virtualHost != c.virtual || cfg.Bucket != "files" || cfg.SecretKey != "SK" {
			t.Errorf("%s 换算结果不对：%+v", c.slug, cfg)
		}
	}
	// 区域、账号 ID 不能把别的主机拼进地址里。
	for _, bad := range []string{"evil.example.com/x", "a.b", "../x", "x@evil", ""} {
		if _, err := build(t, "cloudflare-r2", base(map[string]any{"account_id": bad})); err == nil {
			t.Errorf("账户 ID %q 应该被拒绝", bad)
		}
		if _, err := build(t, "aws-s3", base(map[string]any{"region": bad})); err == nil {
			t.Errorf("区域 %q 应该被拒绝", bad)
		}
	}
	// 每个预设的表单里都要有存储桶和两个凭据字段，凭据字段标成 secret。
	for _, p := range presets() {
		got := map[string]driver.Field{}
		for _, f := range driver.Fields(p.cfg) {
			got[f.Name] = f
		}
		if _, ok := got["bucket"]; !ok || !got["access_key"].Secret || !got["secret_key"].Secret {
			t.Errorf("%s 的表单字段不全：%v", p.slug, got)
		}
	}
}
