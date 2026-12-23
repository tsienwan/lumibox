package driver

import (
	"fmt"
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

// TrashKind 说明在这个存储里删除文件意味着什么，决定要不要由 Lumibox 先移进回收站。
type TrashKind uint8

const (
	// TrashNone：删除就没了，也不适合由 Lumibox 放进回收站（移动不可靠，或者对方怎么处理不清楚）。
	TrashNone TrashKind = iota
	// TrashNative：存储自带回收站，Remove 会放进去。
	TrashNative
	// TrashMove：没有自带回收站，移动只是改个位置：默认先移进 Lumibox 的回收站。
	TrashMove
	// TrashCopy：没有自带回收站，移动要整份复制（对象存储）：默认直接删除，管理员可以打开回收站。
	TrashCopy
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
	IDBased     bool      // 按 ID 定位：驱动自己缓存路径到 ID 的解析
	Trash       TrashKind // 删除之后还能不能找回来（见 TrashKind）
	Direct      bool      // 自己建连接，不用 Env.HTTP（SFTP、FTP、SMB）：限速由上层包在读写的内容上
	SizeFirst   bool      // 上传之前要知道大小：不知道时上层先落成临时文件
	New         func() Driver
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
	Type     string   `json:"type"` // string / number / bool / select / text / dir / dirs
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
//	type:"select|text|dir|dirs" 缺省时按 Go 类型推断；dir 是网盘里的一个目录（全局路径），
//	                   dirs 是一行一个目录、可以写成 名字:路径。表单上都在目录树里选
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
