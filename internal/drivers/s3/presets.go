package s3

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 常见对象存储服务商的预设：表单里只填账号、区域这类必要信息，服务地址自动生成，
// 底下仍然是同一个 S3 驱动。

// 区域、账号 ID 只允许这些字符，防止被拼进地址后变成别的主机。
var safeLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func label(name, v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if !safeLabel.MatchString(v) {
		return "", fmt.Errorf("“%s”只能包含小写字母、数字和连字符", name)
	}
	return v, nil
}

// presetEnv 先把预设的配置解析出来，再换算成 S3 的配置。
type presetEnv struct {
	driver.Env
	build func(env driver.Env) (Config, error)
}

func (e presetEnv) Config(dst any) error {
	c, ok := dst.(*Config)
	if !ok {
		return e.Env.Config(dst)
	}
	cfg, err := e.build(e.Env)
	if err != nil {
		return err
	}
	*c = cfg
	return nil
}

type presetDriver struct {
	S3
	build func(env driver.Env) (Config, error)
}

func (p *presetDriver) Init(ctx context.Context, env driver.Env) error {
	return p.S3.Init(ctx, presetEnv{env, p.build})
}

// 通用的几项：每个预设都有存储桶、根目录、密钥、跳转设置。
type common struct {
	Bucket    string `json:"bucket" label:"存储桶" required:"true"`
	Prefix    string `json:"prefix" label:"根目录" help:"只显示这个前缀下的内容，留空表示整个存储桶"`
	AccessKey string `json:"access_key" label:"Access Key" secret:"true" required:"true"`
	SecretKey string `json:"secret_key" label:"Secret Key" secret:"true" required:"true"`
	Presign   bool   `json:"presign" label:"下载时跳转到预签名地址" help:"关掉后由服务器代理下载" default:"true"`
	LinkTTL   int    `json:"link_ttl" label:"预签名有效期（分钟）" default:"60"`
}

func (c common) into(endpoint, region string, pathStyle, virtualHost bool) Config {
	return Config{Endpoint: endpoint, Region: region, Bucket: c.Bucket, Prefix: c.Prefix, AccessKey: c.AccessKey, SecretKey: c.SecretKey,
		PathStyle: pathStyle, Presign: c.Presign, LinkTTL: c.LinkTTL, virtualHost: virtualHost}
}

type awsConfig struct {
	Region string `json:"region" label:"区域" help:"例如 us-east-1、ap-northeast-1" default:"us-east-1" required:"true"`
	common
}

type r2Config struct {
	AccountID    string `json:"account_id" label:"账户 ID" help:"Cloudflare 控制台 R2 页面右侧的 Account ID" required:"true"`
	Jurisdiction string `json:"jurisdiction" label:"数据驻留区" type:"select" options:"default,eu,fedramp" default:"default" help:"存储桶创建时选了欧盟或 FedRAMP 驻留时要对应修改"`
	common
	UsageToken string `json:"usage_token" label:"用量查询令牌" secret:"true" help:"可选。填了就能在存储页看到整个账户的 R2 已用空间和本月操作次数：在 Cloudflare 控制台“我的个人资料 → API 令牌”创建一个只有“帐户分析：读取”权限的令牌"`
}

type b2Config struct {
	Region string `json:"region" label:"区域" help:"存储桶详情里 Endpoint 中间那段，例如 us-west-004" required:"true"`
	common
}

type minioConfig struct {
	Endpoint string `json:"endpoint" label:"服务地址" help:"例如 https://minio.example.com:9000" required:"true"`
	Region   string `json:"region" label:"区域" default:"us-east-1"`
	common
}

// regionConfig 是解析保存的配置用的通用形状。
type regionConfig struct {
	Region string `json:"region"`
	common
}

type preset struct {
	slug, name string
	cfg        any
	build      func(env driver.Env) (Config, error)
}

// decode 把本存储保存的配置解析进预设的配置结构体。
func decode[T any](env driver.Env) (T, error) {
	var v T
	err := env.Config(&v)
	return v, err
}

// regionPreset 是“只要填区域”的服务商。form 是带说明和默认值的配置结构体（表单由它的标签生成），
// 保存的配置按通用的 regionConfig 解析（字段名相同）。
func regionPreset(slug, name string, form any, endpoint func(region string) string, virtualHost bool) preset {
	return preset{slug: slug, name: name, cfg: form, build: func(env driver.Env) (Config, error) {
		c, err := decode[regionConfig](env)
		if err != nil {
			return Config{}, err
		}
		r, err := label("区域", c.Region)
		if err != nil {
			return Config{}, err
		}
		return c.common.into(endpoint(r), r, false, virtualHost), nil
	}}
}

// 各服务商“区域”字段的说明和默认值不同，表单标签是编译期常量，所以每家单独声明一个类型。
type wasabiConfig struct {
	Region string `json:"region" label:"区域" help:"例如 us-east-1、ap-northeast-1" default:"us-east-1" required:"true"`
	common
}
type ossConfig struct {
	Region string `json:"region" label:"地域" help:"OSS 的地域 ID，例如 oss-cn-hangzhou、oss-cn-shanghai" default:"oss-cn-hangzhou" required:"true"`
	common
}
type cosConfig struct {
	Region string `json:"region" label:"地域" help:"例如 ap-guangzhou、ap-shanghai；存储桶名要带上 APPID，例如 files-1250000000" default:"ap-guangzhou" required:"true"`
	common
}
type kodoConfig struct {
	Region string `json:"region" label:"区域" help:"例如 cn-east-1（华东-浙江）、cn-north-1（华北）" default:"cn-east-1" required:"true"`
	common
}
type obsConfig struct {
	Region string `json:"region" label:"区域" help:"例如 cn-north-4、cn-east-3" default:"cn-north-4" required:"true"`
	common
}
type spacesConfig struct {
	Region string `json:"region" label:"区域" help:"例如 nyc3、sgp1、fra1" default:"nyc3" required:"true"`
	common
}

func presets() []preset {
	return []preset{
		{slug: "aws-s3", name: "Amazon S3", cfg: awsConfig{}, build: func(env driver.Env) (Config, error) {
			c, err := decode[awsConfig](env)
			if err != nil {
				return Config{}, err
			}
			r, err := label("区域", c.Region)
			if err != nil {
				return Config{}, err
			}
			return c.common.into("https://s3."+r+".amazonaws.com", r, false, true), nil
		}},
		{slug: "cloudflare-r2", name: "Cloudflare R2", cfg: r2Config{}, build: func(env driver.Env) (Config, error) {
			c, err := decode[r2Config](env)
			if err != nil {
				return Config{}, err
			}
			acct, err := label("账户 ID", c.AccountID)
			if err != nil {
				return Config{}, err
			}
			host := acct + ".r2.cloudflarestorage.com"
			switch c.Jurisdiction {
			case "eu", "fedramp":
				host = acct + "." + c.Jurisdiction + ".r2.cloudflarestorage.com"
			case "", "default":
			default:
				return Config{}, errors.New("数据驻留区不对")
			}
			cfg := c.common.into("https://"+host, "auto", true, false)
			cfg.r2Account, cfg.r2Token = acct, strings.TrimSpace(c.UsageToken)
			return cfg, nil
		}},
		{slug: "backblaze-b2", name: "Backblaze B2", cfg: b2Config{}, build: func(env driver.Env) (Config, error) {
			c, err := decode[b2Config](env)
			if err != nil {
				return Config{}, err
			}
			r, err := label("区域", c.Region)
			if err != nil {
				return Config{}, err
			}
			return c.common.into("https://s3."+r+".backblazeb2.com", r, false, false), nil
		}},
		{slug: "minio", name: "MinIO", cfg: minioConfig{}, build: func(env driver.Env) (Config, error) {
			c, err := decode[minioConfig](env)
			if err != nil {
				return Config{}, err
			}
			return c.common.into(c.Endpoint, c.Region, true, false), nil
		}},
		regionPreset("wasabi", "Wasabi", wasabiConfig{}, func(r string) string { return "https://s3." + r + ".wasabisys.com" }, false),
		regionPreset("aliyun-oss", "阿里云 OSS", ossConfig{}, func(r string) string { return "https://" + r + ".aliyuncs.com" }, true),
		regionPreset("tencent-cos", "腾讯云 COS", cosConfig{}, func(r string) string { return "https://cos." + r + ".myqcloud.com" }, true),
		regionPreset("qiniu-kodo", "七牛云 Kodo", kodoConfig{}, func(r string) string { return "https://s3." + r + ".qiniucs.com" }, true),
		regionPreset("huawei-obs", "华为云 OBS", obsConfig{}, func(r string) string { return "https://obs." + r + ".myhuaweicloud.com" }, true),
		regionPreset("do-spaces", "DigitalOcean Spaces", spacesConfig{}, func(r string) string { return "https://" + r + ".digitaloceanspaces.com" }, true),
	}
}

func init() {
	for _, p := range presets() {
		p := p
		driver.Register(driver.Info{
			Slug: p.slug, Name: p.name, Category: driver.CategoryObject, Config: p.cfg, Trash: driver.TrashCopy,
			New: func() driver.Driver { return &presetDriver{build: p.build} },
		})
	}
}
