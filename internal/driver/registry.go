package driver

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Category 是驱动的类别，用来在管理页分组。
type Category string

const (
	CategoryLocal    Category = "local"
	CategoryObject   Category = "object"
	CategoryProtocol Category = "protocol"
	CategoryCloud    Category = "cloud"
	CategoryVirtual  Category = "virtual"
)

// Binding 表示直链绑定了客户端的什么信息，链接缓存要按它们细分。
type Binding uint8

const (
	BindIP Binding = 1 << iota
	BindUA
)

// Info 是驱动的静态能力声明。上层只看这些声明决策，任何地方都不按驱动名写特例。
type Info struct {
	Slug        string   // 固定短名，存进数据库，永不改
	Name        string   // 显示名（中文原文，界面显示时翻译）
	Category    Category //
	Config      any      // 配置结构体的零值，用来生成表单
	ProxyOnly   bool     // 只能代理，不能 302
	NoCache     bool     // 目录不缓存
	LinkBinding Binding
	IDBased     bool // 按 ID 定位：驱动自己缓存路径到 ID 的解析
	// Authorize 不为空时，存储表单上可以“在网盘 App 或网页里点授权”来取得令牌（见 Authorizer）。
	Authorize Authorizer
	New       func() Driver
}

// Authorizer 让用户在网盘的 App 或网页里点同意来授权。cfg 是表单里的配置（含凭据明文），只在服务器上使用；
// 授权结果（令牌等）由上层留在服务器上，保存存储时才写进配置，不经过浏览器。
type Authorizer interface {
	// AuthBegin 发起授权，返回让用户打开的地址和轮询用的状态。
	AuthBegin(ctx context.Context, c *http.Client, cfg map[string]string) (url, state string, err error)
	// AuthPoll 查询授权结果；用户还没同意时 done 为 false。完成时返回要写进配置的字段。
	AuthPoll(ctx context.Context, c *http.Client, cfg map[string]string, state string) (fields map[string]string, done bool, err error)
}

var registry = map[string]Info{}

// Register 注册驱动。只在 init 里调用。
func Register(info Info) {
	if info.Slug == "" || info.New == nil || info.Config == nil {
		panic("driver: 注册信息不完整")
	}
	if _, dup := registry[info.Slug]; dup {
		panic("driver: 重复注册 " + info.Slug)
	}
	if t := reflect.TypeOf(info.Config); t.Kind() != reflect.Struct {
		panic("driver: Config 必须是结构体的零值：" + info.Slug)
	}
	registry[info.Slug] = info
}

// Lookup 按短名找驱动。
func Lookup(slug string) (Info, bool) {
	i, ok := registry[slug]
	return i, ok
}

// All 返回全部驱动，按类别和短名排序。
func All() []Info {
	out := make([]Info, 0, len(registry))
	for _, i := range registry {
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Category != out[b].Category {
			return out[a].Category < out[b].Category
		}
		return out[a].Slug < out[b].Slug
	})
	return out
}

// Field 是配置表单里的一项，由配置结构体的标签生成。
type Field struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Type     string   `json:"type"` // string / number / bool / select / text
	Default  string   `json:"default,omitempty"`
	Options  []string `json:"options,omitempty"`
	Required bool     `json:"required,omitempty"`
	Secret   bool     `json:"secret,omitempty"`
	Help     string   `json:"help,omitempty"`
	// Generate 只用于凭据字段："auto" 表示新建时留空就由服务器生成随机值（表单上也会预先填好），
	// "offer" 表示表单上给一个“随机生成”按钮，但不替用户填。
	Generate string `json:"generate,omitempty"`
}

// Fields 用反射读取配置结构体的标签：
//
//	json:"name"        字段名（没有 json 标签的字段跳过）
//	label:"显示名"      help:"说明"      default:"默认值"
//	type:"select|text" 缺省时按 Go 类型推断
//	options:"a,b,c"    required:"true" secret:"true"（凭据，进凭据库）
//	generate:"auto|offer" 凭据可以随机生成（见 Field.Generate）
func Fields(cfg any) []Field {
	t := reflect.TypeOf(cfg)
	var out []Field
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			out = append(out, Fields(reflect.Zero(f.Type).Interface())...)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		fd := Field{
			Name: name, Label: f.Tag.Get("label"), Type: f.Tag.Get("type"), Default: f.Tag.Get("default"),
			Help: f.Tag.Get("help"), Required: f.Tag.Get("required") == "true", Secret: f.Tag.Get("secret") == "true",
			Generate: f.Tag.Get("generate"),
		}
		if fd.Label == "" {
			fd.Label = name
		}
		if o := f.Tag.Get("options"); o != "" {
			fd.Options = strings.Split(o, ",")
		}
		if fd.Type == "" {
			switch f.Type.Kind() {
			case reflect.Bool:
				fd.Type = "bool"
			case reflect.Int, reflect.Int64, reflect.Int32, reflect.Uint, reflect.Uint64, reflect.Uint32, reflect.Float64:
				fd.Type = "number"
			default:
				fd.Type = "string"
			}
		}
		if fd.Generate != "" && (!fd.Secret || (fd.Generate != "auto" && fd.Generate != "offer")) {
			panic(fmt.Sprintf("driver: generate 只能用在凭据字段上，取值 auto 或 offer：%s", name))
		}
		if fd.Secret && f.Type.Kind() != reflect.String {
			panic(fmt.Sprintf("driver: 凭据字段必须是字符串：%s", name))
		}
		out = append(out, fd)
	}
	return out
}

// Defaults 返回配置的默认值（字段名 → 值）。
func Defaults(cfg any) map[string]any {
	m := map[string]any{}
	for _, f := range Fields(cfg) {
		if f.Default == "" {
			continue
		}
		switch f.Type {
		case "bool":
			m[f.Name] = f.Default == "true"
		case "number":
			n, _ := strconv.ParseFloat(f.Default, 64)
			m[f.Name] = n
		default:
			m[f.Name] = f.Default
		}
	}
	return m
}
