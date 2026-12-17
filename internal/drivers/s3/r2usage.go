package s3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// cfGraphQL 是 Cloudflare 的分析接口。可以在测试里换掉。
var cfGraphQL = "https://api.cloudflare.com/client/v4/graphql"

// R2 按操作类型计费：A 类是写入和列表，B 类是读取，删除不收费。
// 见 Cloudflare 文档“R2 pricing → Class A / Class B operations”。
var r2ClassA = map[string]bool{
	"ListBuckets": true, "PutBucket": true, "ListObjects": true, "PutObject": true, "CopyObject": true,
	"CompleteMultipartUpload": true, "CreateMultipartUpload": true, "LifecycleStorageTierTransition": true,
	"ListMultipartUploads": true, "UploadPart": true, "UploadPartCopy": true, "ListParts": true,
	"PutBucketEncryption": true, "PutBucketCors": true, "PutBucketLifecycleConfiguration": true,
}
var r2ClassB = map[string]bool{
	"HeadBucket": true, "HeadObject": true, "GetObject": true, "UsageSummary": true, "GetBucketEncryption": true,
	"GetBucketLocation": true, "GetBucketCors": true, "GetBucketLifecycleConfiguration": true,
}

// 免费额度按账户计算，所以统计整个账户（不按存储桶过滤）。
const r2UsageQuery = `query R2Usage($account: String!, $monthStart: Time!, $recent: Time!, $now: Time!) {
  viewer {
    accounts(filter: {accountTag: $account}) {
      storage: r2StorageAdaptiveGroups(limit: 10000, filter: {datetime_geq: $recent, datetime_leq: $now}, orderBy: [datetime_DESC]) {
        max { objectCount payloadSize metadataSize }
        dimensions { datetime bucketName }
      }
      ops: r2OperationsAdaptiveGroups(limit: 10000, filter: {datetime_geq: $monthStart, datetime_leq: $now}) {
        sum { requests }
        dimensions { actionType }
      }
    }
  }
}`

type r2Reply struct {
	Data struct {
		Viewer struct {
			Accounts []struct {
				Storage []struct {
					Max struct {
						ObjectCount  int64 `json:"objectCount"`
						PayloadSize  int64 `json:"payloadSize"`
						MetadataSize int64 `json:"metadataSize"`
					} `json:"max"`
					Dimensions struct {
						Datetime   string `json:"datetime"`
						BucketName string `json:"bucketName"`
					} `json:"dimensions"`
				} `json:"storage"`
				Ops []struct {
					Sum struct {
						Requests int64 `json:"requests"`
					} `json:"sum"`
					Dimensions struct {
						ActionType string `json:"actionType"`
					} `json:"dimensions"`
				} `json:"ops"`
			} `json:"accounts"`
		} `json:"viewer"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// Usage 实现 driver.UsageReporter：只对填了用量查询令牌的 Cloudflare R2 有效。
// 已用空间是每个存储桶最近一次统计的和（Cloudflare 大约每小时统计一次）；操作次数从本月 1 日（UTC）算起。
func (s *S3) Usage(ctx context.Context) (driver.Usage, error) {
	if s.cfg.r2Token == "" || s.cfg.r2Account == "" {
		return driver.Usage{}, driver.ErrNotSupported
	}
	now := time.Now().UTC()
	vars := map[string]any{
		"account":    s.cfg.r2Account,
		"monthStart": time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339),
		"recent":     now.Add(-48 * time.Hour).Format(time.RFC3339),
		"now":        now.Format(time.RFC3339),
	}
	body, _ := json.Marshal(map[string]any{"query": r2UsageQuery, "variables": vars})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfGraphQL, bytes.NewReader(body))
	if err != nil {
		return driver.Usage{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.r2Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return driver.Usage{}, fmt.Errorf("查询 R2 用量失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return driver.Usage{}, errors.New("用量查询令牌无效或没有“帐户分析：读取”权限")
	}
	if resp.StatusCode != http.StatusOK {
		return driver.Usage{}, fmt.Errorf("查询 R2 用量失败：HTTP %d", resp.StatusCode)
	}
	var r r2Reply
	if err := json.Unmarshal(raw, &r); err != nil {
		return driver.Usage{}, errors.New("查询 R2 用量失败：返回的内容看不懂")
	}
	if len(r.Errors) > 0 {
		return driver.Usage{}, fmt.Errorf("查询 R2 用量失败：%s", r.Errors[0].Message)
	}
	if len(r.Data.Viewer.Accounts) == 0 {
		return driver.Usage{}, errors.New("用量查询令牌看不到这个账户，请确认账户 ID 和令牌属于同一个账户")
	}
	a := r.Data.Viewer.Accounts[0]
	u := driver.Usage{Used: 0, Total: -1, Objects: 0, Scope: "整个账户"}
	// 按时间倒序：每个存储桶取第一条（最新的）。
	seen := map[string]bool{}
	for _, g := range a.Storage {
		b := g.Dimensions.BucketName
		if seen[b] {
			continue
		}
		seen[b] = true
		u.Used += g.Max.PayloadSize + g.Max.MetadataSize
		u.Objects += g.Max.ObjectCount
	}
	for _, g := range a.Ops {
		switch t := g.Dimensions.ActionType; {
		case r2ClassA[t]:
			u.ClassA += g.Sum.Requests
		case r2ClassB[t]:
			u.ClassB += g.Sum.Requests
		}
	}
	return u, nil
}
