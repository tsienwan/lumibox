package gateway

// MCP 服务：让 AI 客户端（Claude、Cursor 等）通过 Model Context Protocol 管理网盘。
//
//   - 传输：Streamable HTTP，POST /mcp，一次一条 JSON-RPC 消息，响应是 application/json。
//   - 认证：只认 Authorization: Bearer <API 令牌>（在“设置 → API 令牌”里创建），不认 cookie、登录密码和应用密码。
//   - 权限：和网页一样由 access.Decide 判定；令牌还可以限定目录、只读、是否允许设置类工具（设置类工具只对管理员生效）。
//   - 浏览器发来的跨站请求一律拒绝（防 DNS 重绑定）。

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/httpsec"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

const (
	mcpMaxBody      = 48 << 20 // 上传走 base64，留足空间
	mcpMaxRead      = 1 << 20  // read_file 一次最多读 1 MiB
	mcpMaxWrite     = 32 << 20 // write_file 最大 32 MiB
	mcpLatestProto  = "2025-06-18"
	mcpServerName   = "lumibox"
	mcpInstructions = "这是一个自托管网盘。路径都以 / 开头，是用户看到的路径（多个存储挂在同一棵目录树上）。" +
		"先用 list_directory 或 search 找到文件，再读取、下载或修改。复制、移动、离线下载是后台任务，用 get_task 查看进度。删除不可恢复，调用前请确认。"
)

var mcpProtocols = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, e *rpcErr) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{"jsonrpc": "2.0", "id": id}
	if e != nil {
		out["error"] = e
	} else {
		out["result"] = result
	}
	json.NewEncoder(w).Encode(out)
}

// handleMCP 是 /mcp 的入口。
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	// 浏览器发起的跨站请求一律拒绝；MCP 客户端一般不带 Origin。
	if r.Header.Get("Origin") != "" && !s.sameOrigin(r) {
		http.Error(w, "请求来源不对", http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodPost:
	case http.MethodGet:
		// 不提供服务器主动推送的 SSE 流。
		w.Header().Set("Allow", "POST")
		http.Error(w, "只支持 POST", http.StatusMethodNotAllowed)
		return
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.Header().Set("Allow", "POST")
		http.Error(w, "只支持 POST", http.StatusMethodNotAllowed)
		return
	}
	authz := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(authz, "Bearer ")
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
		writeErr(w, http.StatusUnauthorized, "unauthorized", "需要 API 令牌（Authorization: Bearer …）")
		return
	}
	if !httpsec.Encrypted(r) {
		writeErr(w, http.StatusForbidden, "insecure_transport", insecureTransportMsg)
		return
	}
	cred, err := s.Auth.CheckMCPToken(r.Context(), tok, s.clientIP(r))
	if err != nil {
		if !errors.Is(err, auth.ErrMCPToken) { // 被限速，或者没核对成：不是令牌不对
			writeErr(w, http.StatusTooManyRequests, "rate_limited", err.Error())
			return
		}
		s.noteFailed(r, nil, activity.ViaMCP, failToken)
		w.Header().Set("WWW-Authenticate", `Bearer realm="mcp", error="invalid_token"`)
		writeErr(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxBody+1))
	if err != nil || len(raw) > mcpMaxBody {
		writeRPC(w, nil, nil, &rpcErr{-32600, "请求太大"})
		return
	}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		writeRPC(w, nil, nil, &rpcErr{-32600, "不支持批量请求"})
		return
	}
	var req rpcReq
	if err := json.Unmarshal(raw, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeRPC(w, nil, nil, &rpcErr{-32700, "不是合法的 JSON-RPC 消息"})
		return
	}
	if len(req.ID) == 0 { // 通知：不需要回复
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		ver := mcpLatestProto
		for _, v := range mcpProtocols {
			if v == p.ProtocolVersion {
				ver = v
			}
		}
		writeRPC(w, req.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": mcpServerName, "title": "Lumibox", "version": s.cfg.Version},
			"instructions":    mcpInstructions,
		}, nil)
	case "ping":
		writeRPC(w, req.ID, map[string]any{}, nil)
	case "tools/list":
		writeRPC(w, req.ID, map[string]any{"tools": s.mcpToolList(cred)}, nil)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeRPC(w, req.ID, nil, &rpcErr{-32602, "参数格式不对"})
			return
		}
		t, ok := mcpTools[p.Name]
		if !ok || !t.allowed(cred) {
			writeRPC(w, req.ID, nil, &rpcErr{-32602, "没有这个工具：" + p.Name})
			return
		}
		if len(p.Arguments) == 0 {
			p.Arguments = json.RawMessage("{}")
		}
		var res any
		if t.act == "" {
			res, err = t.run(s, r, cred, p.Arguments)
		} else {
			err = s.track(r, cred.User, activity.ViaMCP, cred.Name, t.act, func(r *http.Request) (err error) {
				res, err = t.run(s, r, cred, p.Arguments)
				return err
			})
		}
		if err != nil {
			s.Log.Info("MCP 工具调用失败", "tool", p.Name, "user", cred.User.Name, "err", err)
			writeRPC(w, req.ID, mcpText(err.Error(), true), nil)
			return
		}
		s.Log.Info("MCP 工具调用", "tool", p.Name, "user", cred.User.Name)
		b, _ := json.MarshalIndent(res, "", "  ")
		out := mcpText(string(b), false)
		if m, ok := res.(map[string]any); ok {
			out["structuredContent"] = m
		}
		writeRPC(w, req.ID, out, nil)
	default:
		writeRPC(w, req.ID, nil, &rpcErr{-32601, "不支持的方法：" + req.Method})
	}
}

func mcpText(text string, isErr bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isErr}
}

// ---- 工具定义 ----

type mcpKind int

const (
	mcpRead mcpKind = iota
	mcpWrite
	mcpSettings
)

type mcpTool struct {
	title       string
	desc        string
	kind        mcpKind
	act         string // 操作记录里的动作；会改东西的工具都要有
	destructive bool
	schema      map[string]any
	run         func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error)
}

// allowed 报告这个令牌能不能看到和调用这个工具。
func (t mcpTool) allowed(c *auth.MCPCredential) bool {
	switch t.kind {
	case mcpWrite:
		return !c.ReadOnly
	case mcpSettings:
		return c.AllowSettings && c.User.IsAdmin() && !c.ReadOnly
	}
	return true
}

func obj(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func integer(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func strList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func (s *Server) mcpToolList(c *auth.MCPCredential) []map[string]any {
	out := []map[string]any{}
	for _, name := range mcpToolOrder {
		t := mcpTools[name]
		if !t.allowed(c) {
			continue
		}
		out = append(out, map[string]any{
			"name": name, "title": t.title, "description": t.desc, "inputSchema": t.schema,
			"annotations": map[string]any{"title": t.title, "readOnlyHint": t.kind == mcpRead, "destructiveHint": t.destructive, "openWorldHint": false},
		})
	}
	return out
}

func decode[T any](args json.RawMessage) (T, error) {
	var v T
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, fmt.Errorf("参数不对：%v", err)
	}
	return v, nil
}

// mcpPath 把工具参数里的路径换成全局路径：拼用户根目录、检查令牌的目录范围和只读、再用 access 判定。
func (s *Server) mcpPath(c *auth.MCPCredential, p string, act access.Action) (string, error) {
	if p == "" {
		p = "/"
	}
	g, err := access.Join(c.User, p)
	if err != nil {
		return "", err
	}
	g = vfs.Clean(g)
	if !auth.InScopes(c.Paths, g) {
		// 范围外只能看见通往某个限定目录的上级目录。
		if act == access.List && len(auth.LeadsTo(c.Paths, g)) > 0 {
			return g, nil
		}
		in := shownScopes(c.User, c.Paths)
		if len(in) == 0 {
			return "", errors.New("这个 API 令牌限定的目录都不在你的根目录里，请在网页上修改这个令牌")
		}
		return "", errors.New("这个 API 令牌只能访问 " + strings.Join(in, "、"))
	}
	if c.ReadOnly && act != access.List && act != access.Read {
		return "", errors.New("这个 API 令牌是只读的")
	}
	if act == access.List {
		if !s.Access.CanSee(c.User, g) {
			return "", access.ErrDenied
		}
		return g, nil
	}
	return g, s.Access.Decide(c.User, g, act)
}

type mcpItem struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
	MTime string `json:"modified,omitempty"`
}

func toMCPItem(u *auth.User, g string, it vfs.Item) mcpItem {
	m := mcpItem{Name: it.Name, Path: access.Strip(u, g), IsDir: it.IsDir}
	if !it.IsDir {
		m.Size = it.Size
	}
	if !it.ModTime.IsZero() && it.ModTime.Year() > 1980 {
		m.MTime = it.ModTime.Format(time.RFC3339)
	}
	return m
}

// mcpBase 返回生成链接用的对外地址；从备用地址来的请求用那个备用地址，拿到链接的人才走得通同一条线路。
func (s *Server) mcpBase(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		if alt := s.altOrigin(r); alt != "" {
			return alt
		}
		return strings.TrimSuffix(s.cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func escapePath(p string) string {
	var b strings.Builder
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		b.WriteString("/" + url.PathEscape(seg))
	}
	return b.String()
}

var mcpToolOrder = []string{
	"list_directory", "get_info", "search", "read_file", "get_download_link",
	"create_directory", "write_file", "rename", "copy", "move", "delete", "offline_download",
	"list_shares", "create_share", "delete_share", "list_tasks", "get_task", "cancel_task",
	"get_settings", "update_settings", "list_storages", "set_storage_enabled", "build_search_index", "revoke_all_links",
}

var mcpTools = map[string]mcpTool{
	"list_directory": {title: "列出目录", desc: "列出目录里的文件和子目录（名称、是否目录、大小、修改时间）。", kind: mcpRead,
		schema: obj(map[string]any{"path": str("目录路径，例如 / 或 /本地/文档"), "refresh": boolean("跳过缓存，重新从存储读取")}, "path"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Path    string `json:"path"`
				Refresh bool   `json:"refresh"`
			}](args)
			if err != nil {
				return nil, err
			}
			g, err := s.mcpPath(c, a.Path, access.List)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckPassword(c, g); err != nil {
				return nil, err
			}
			items, err := s.FS.List(r.Context(), g, a.Refresh)
			if err != nil {
				return nil, err
			}
			vfs.SortItems(items)
			eff := s.Meta.Resolve(g)
			u := c.Limited() // 列的是通往限定目录的上级时，旁边的一律不露出名字，和 HTTP 接口一样
			out := []mcpItem{}
			for _, it := range items {
				child := path.Join(g, it.Name)
				if (!u.IsAdmin() && eff.Hidden(it.Name)) || s.FS.IsBacking(child) || !s.Access.CanSee(u, child) {
					continue
				}
				out = append(out, toMCPItem(c.User, child, it))
			}
			return map[string]any{"path": access.Strip(c.User, g), "items": out, "count": len(out)}, nil
		}},
	"get_info": {title: "查看文件信息", desc: "查看一个文件或目录的信息。", kind: mcpRead,
		schema: obj(map[string]any{"path": str("文件或目录的路径")}, "path"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Path string `json:"path"`
			}](args)
			if err != nil {
				return nil, err
			}
			g, err := s.mcpPath(c, a.Path, access.List)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckPassword(c, path.Dir(g)); err != nil {
				return nil, err
			}
			it, err := s.FS.Stat(r.Context(), g)
			if err != nil {
				return nil, err
			}
			it.Name = path.Base(g)
			return map[string]any{"item": toMCPItem(c.User, g, it)}, nil
		}},
	"search": {title: "搜索文件", desc: "按文件名搜索（需要管理员先建立搜索索引）。中文按子串匹配。", kind: mcpRead,
		schema: obj(map[string]any{"query": str("关键词"), "scope": str("只在这个目录下搜索，默认 /")}, "query"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Query string `json:"query"`
				Scope string `json:"scope"`
			}](args)
			if err != nil {
				return nil, err
			}
			scope, err := s.mcpPath(c, a.Scope, access.List)
			if err != nil {
				return nil, err
			}
			// 索引里的已经是全局路径，不能再交给 mcpPath 拼一次用户的根目录；和网页搜索用同一套判断。
			u := c.Limited()
			hits, err := s.Search.Search(r.Context(), a.Query, scope, 100, func(p string) bool {
				state, _ := s.look(r, u, p)
				return state == seeOK
			})
			if err != nil {
				return nil, err
			}
			out := []mcpItem{}
			for _, h := range hits {
				m := mcpItem{Name: h.Name, Path: access.Strip(c.User, h.Path), IsDir: h.IsDir, Size: h.Size}
				if h.MTime > 0 {
					m.MTime = time.Unix(h.MTime, 0).Format(time.RFC3339)
				}
				out = append(out, m)
			}
			return map[string]any{"hits": out, "count": len(out), "indexed_items": s.Search.Count()}, nil
		}},
	"read_file": {title: "读取文件内容", desc: "读取文件内容。文本以 UTF-8 返回，其他内容以 base64 返回。一次最多 1 MiB，大文件用 offset 分段读，或者用 get_download_link 拿下载链接。", kind: mcpRead,
		schema: obj(map[string]any{"path": str("文件路径"), "offset": integer("从第几个字节开始，默认 0"), "length": integer("读多少字节，默认和最大都是 1048576")}, "path"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Path   string `json:"path"`
				Offset int64  `json:"offset"`
				Length int64  `json:"length"`
			}](args)
			if err != nil {
				return nil, err
			}
			g, err := s.mcpPath(c, a.Path, access.Read)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckPassword(c, path.Dir(g)); err != nil {
				return nil, err
			}
			it, err := s.FS.Stat(r.Context(), g)
			if err != nil {
				return nil, err
			}
			if it.IsDir {
				return nil, errors.New("这是一个目录，请用 list_directory")
			}
			if a.Offset < 0 || a.Offset > it.Size {
				return nil, errors.New("offset 超出文件大小")
			}
			if a.Length <= 0 || a.Length > mcpMaxRead {
				a.Length = mcpMaxRead
			}
			a.Length = min(a.Length, it.Size-a.Offset)
			r = s.carryAPI(r, c.User, g)
			rr, _, done, err := s.FS.RangeReaderFor(r.Context(), g)
			if err != nil {
				return nil, err
			}
			defer done()
			var data []byte
			if a.Length > 0 {
				rc, err := rr.ReadRange(r.Context(), a.Offset, a.Length)
				if err != nil {
					return nil, err
				}
				data, err = io.ReadAll(s.FS.Flow.ToClient(r.Context(), io.LimitReader(rc, a.Length)))
				rc.Close()
				if err != nil {
					return nil, err
				}
			}
			out := map[string]any{"path": access.Strip(c.User, g), "size": it.Size, "offset": a.Offset, "bytes": len(data),
				"eof": a.Offset+int64(len(data)) >= it.Size}
			if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
				out["encoding"], out["content"] = "utf-8", string(data)
			} else {
				out["encoding"], out["content"] = "base64", base64.StdEncoding.EncodeToString(data)
			}
			return out, nil
		}},
	"get_download_link": {title: "获取下载链接", desc: "生成一个带签名的下载链接，不需要登录就能下载，过期后失效。", kind: mcpRead,
		schema: obj(map[string]any{"path": str("文件路径"), "ttl_minutes": integer("有效期（分钟），默认 60，最长 10080（7 天）")}, "path"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Path string `json:"path"`
				TTL  int    `json:"ttl_minutes"`
			}](args)
			if err != nil {
				return nil, err
			}
			g, err := s.mcpPath(c, a.Path, access.Read)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckPassword(c, path.Dir(g)); err != nil {
				return nil, err
			}
			if it, err := s.FS.Stat(r.Context(), g); err != nil {
				return nil, err
			} else if it.IsDir {
				return nil, errors.New("不能下载目录")
			}
			if a.TTL <= 0 {
				a.TTL = 60
			}
			a.TTL = min(a.TTL, 7*24*60)
			ttl := time.Duration(a.TTL) * time.Minute
			q := s.sign(c.Limited(), g, ttl)
			return map[string]any{"url": s.mcpBase(r) + "/d" + escapePath(access.Strip(c.User, g)) + "?" + q + "&download=1",
				"expires_at": time.Now().Add(ttl).Format(time.RFC3339)}, nil
		}},
	"create_directory": {title: "新建目录", desc: "在指定目录下新建一个子目录。", kind: mcpWrite, act: "file.mkdir",
		schema: obj(map[string]any{"parent": str("父目录路径"), "name": str("新目录的名字")}, "parent", "name"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Parent string `json:"parent"`
				Name   string `json:"name"`
			}](args)
			if err != nil {
				return nil, err
			}
			if err := checkName(a.Name); err != nil {
				return nil, err
			}
			g, err := s.mcpPath(c, a.Parent, access.Write)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckPassword(c, g); err != nil {
				return nil, err
			}
			if _, err := s.FS.Mkdir(r.Context(), g, a.Name); err != nil {
				return nil, err
			}
			s.changed(path.Join(g, a.Name))
			note(r).Targets = []string{path.Join(g, a.Name)}
			return map[string]any{"created": access.Strip(c.User, path.Join(g, a.Name))}, nil
		}},
	"write_file": {title: "上传或写入文件", desc: "在指定目录里创建文件（或覆盖已有文件）。content 是文本，或者 encoding 为 base64 时的二进制内容；最大 32 MiB。", kind: mcpWrite, act: "file.upload",
		schema: obj(map[string]any{"directory": str("要放进去的目录"), "name": str("文件名"), "content": str("文件内容"),
			"encoding":  map[string]any{"type": "string", "enum": []string{"text", "base64"}, "description": "content 的编码，默认 text"},
			"overwrite": boolean("同名文件已存在时覆盖，默认否")}, "directory", "name", "content"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Dir       string `json:"directory"`
				Name      string `json:"name"`
				Content   string `json:"content"`
				Encoding  string `json:"encoding"`
				Overwrite bool   `json:"overwrite"`
			}](args)
			if err != nil {
				return nil, err
			}
			if err := checkName(a.Name); err != nil {
				return nil, err
			}
			data := []byte(a.Content)
			if a.Encoding == "base64" {
				if data, err = base64.StdEncoding.DecodeString(a.Content); err != nil {
					return nil, errors.New("content 不是合法的 base64")
				}
			}
			if len(data) > mcpMaxWrite {
				return nil, errors.New("文件太大：MCP 一次最多写 32 MiB")
			}
			g, err := s.mcpPath(c, a.Dir, access.Write)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckPassword(c, g); err != nil {
				return nil, err
			}
			target := path.Join(g, a.Name)
			if a.Overwrite {
				if _, err := s.FS.Stat(r.Context(), target); err == nil {
					if _, err := s.mcpPath(c, access.Strip(c.User, target), access.Delete); err != nil {
						return nil, err
					}
				}
			}
			r = s.carryAPI(r, c.User, target)
			it, err := s.FS.Put(r.Context(), g, driver.Upload{Name: a.Name, Size: int64(len(data)), Reader: s.FS.Flow.FromClient(r.Context(), bytes.NewReader(data)), Overwrite: a.Overwrite, ModTime: time.Now()})
			if err != nil {
				return nil, err
			}
			s.changed(target)
			note(r).Targets = []string{target}
			return map[string]any{"written": access.Strip(c.User, target), "size": it.Size}, nil
		}},
	"rename": {title: "重命名", desc: "把文件或目录改名（同一目录内）。", kind: mcpWrite, act: "file.rename",
		schema: obj(map[string]any{"path": str("要改名的文件或目录"), "new_name": str("新名字")}, "path", "new_name"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Path    string `json:"path"`
				NewName string `json:"new_name"`
			}](args)
			if err != nil {
				return nil, err
			}
			if err := checkName(a.NewName); err != nil {
				return nil, err
			}
			g, err := s.mcpPath(c, a.Path, access.Rename)
			if err != nil {
				return nil, err
			}
			if err := s.mcpCheckWhole(c, g, path.Join(path.Dir(g), a.NewName)); err != nil {
				return nil, err
			}
			if _, err := s.FS.Rename(r.Context(), g, a.NewName); err != nil {
				return nil, err
			}
			s.changed(g)
			s.changed(path.Join(path.Dir(g), a.NewName))
			note(r).Targets, note(r).Detail = []string{g}, a.NewName
			return map[string]any{"renamed_to": access.Strip(c.User, path.Join(path.Dir(g), a.NewName))}, nil
		}},
	"copy": {title: "复制", desc: "把文件或目录复制到另一个目录（可以跨存储）。这是后台任务，返回任务编号。", kind: mcpWrite, act: "file.copy",
		schema: obj(map[string]any{"paths": strList("要复制的文件或目录"), "destination": str("目标目录"),
			"conflict": map[string]any{"type": "string", "enum": []string{"skip", "overwrite", "rename"}, "description": "同名时跳过、覆盖或另起名字，默认跳过"}}, "paths", "destination"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			return s.mcpTransfer(r, c, args, false)
		}},
	"move": {title: "移动", desc: "把文件或目录移动到另一个目录（可以跨存储；跨存储时先复制，全部成功后再删除源）。这是后台任务，返回任务编号。", kind: mcpWrite, act: "file.move",
		schema: obj(map[string]any{"paths": strList("要移动的文件或目录"), "destination": str("目标目录"),
			"conflict": map[string]any{"type": "string", "enum": []string{"skip", "overwrite", "rename"}, "description": "同名时跳过、覆盖或另起名字，默认跳过"}}, "paths", "destination"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			return s.mcpTransfer(r, c, args, true)
		}},
	"delete": {title: "删除", desc: "删除文件或目录（目录连同内容）。存储支持回收站的会先移进回收站（结果里的 in_trash），可以在网页上恢复；其他的直接删除。调用前请向用户确认。", kind: mcpWrite, act: "file.delete", destructive: true,
		schema: obj(map[string]any{"paths": strList("要删除的文件或目录")}, "paths"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Paths []string `json:"paths"`
			}](args)
			if err != nil {
				return nil, err
			}
			if len(a.Paths) == 0 || len(a.Paths) > 100 {
				return nil, errors.New("一次删除 1～100 项")
			}
			var targets []string
			for _, p := range a.Paths {
				g, err := s.mcpPath(c, p, access.Delete)
				if err != nil {
					return nil, err
				}
				if err := s.mcpCheckWhole(c, g); err != nil {
					return nil, err
				}
				targets = append(targets, g)
			}
			deleted, inTrash, failed := []string{}, []string{}, map[string]string{}
			for _, g := range targets {
				p := access.Strip(c.User, g)
				switch id, err := s.deletePath(r.Context(), c.User, g, false); {
				case err != nil:
					failed[p] = err.Error()
				case id != 0:
					inTrash = append(inTrash, p)
					note(r).Targets = append(note(r).Targets, g)
				default:
					deleted = append(deleted, p)
					note(r).Targets = append(note(r).Targets, g)
				}
			}
			noteDeleted(note(r), len(inTrash))
			return map[string]any{"deleted": deleted, "in_trash": inTrash, "failed": failed}, nil
		}},
	"offline_download": {title: "离线下载", desc: "让服务器把 http(s) 地址或磁力链下载到指定目录（后台任务）。", kind: mcpWrite, act: "file.offline",
		schema: obj(map[string]any{"urls": strList("http(s) 地址或磁力链"), "destination": str("保存到哪个目录"), "tool": str("下载工具，留空用默认工具")}, "urls", "destination"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				URLs []string `json:"urls"`
				Dst  string   `json:"destination"`
				Tool string   `json:"tool"`
			}](args)
			if err != nil {
				return nil, err
			}
			dst, err := s.mcpPath(c, a.Dst, access.Offline)
			if err != nil {
				return nil, err
			}
			if _, err := s.mcpPath(c, a.Dst, access.Write); err != nil {
				return nil, err
			}
			if len(a.URLs) == 0 || len(a.URLs) > 20 {
				return nil, errors.New("一次 1～20 个链接")
			}
			ids := []int64{}
			note(r).Targets, note(r).N, note(r).Detail = []string{dst}, len(a.URLs), sourcesOf(a.URLs)
			for _, u := range a.URLs {
				u = strings.TrimSpace(u)
				low := strings.ToLower(u)
				if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "magnet:?") {
					return nil, errors.New("只支持 http(s) 链接和磁力链：" + u)
				}
				id, err := s.Tasks.Submit(transfer.KindOffline, c.User.ID, "离线下载 "+u, transfer.OfflineParams{V: 1, URL: u, Tool: a.Tool, Dst: dst})
				if err != nil {
					return nil, err
				}
				ids = append(ids, id)
			}
			return map[string]any{"tasks": ids}, nil
		}},
	"list_shares": {title: "列出分享", desc: "列出自己创建的分享。", kind: mcpRead, schema: obj(map[string]any{}),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, _ json.RawMessage) (any, error) {
			list, err := s.Shares.List(c.User.ID)
			if err != nil {
				return nil, err
			}
			u := c.Limited() // 令牌限定了目录时，范围外的分享当作没有，和 HTTP 接口一样
			out := []map[string]any{}
			for _, sh := range list {
				if !sharesAllowed(u, sh) {
					continue
				}
				paths := []string{}
				for _, p := range sh.Paths {
					paths = append(paths, access.Strip(c.User, p))
				}
				out = append(out, map[string]any{"id": sh.ID, "url": s.mcpBase(r) + "/@s/" + sh.ID, "paths": paths, "has_password": sh.HasPassword,
					"expires_at": sh.ExpiresAt, "accessed": sh.Accessed, "valid": s.shareUsable(sh)})
			}
			return map[string]any{"shares": out}, nil
		}},
	"create_share": {title: "创建分享", desc: "为文件或目录创建分享链接，可以设密码和有效期。", kind: mcpWrite, act: "share.create",
		schema: obj(map[string]any{"paths": strList("要分享的文件或目录"), "password": str("访问密码，留空表示不设"),
			"expires_in_hours": integer("多少小时后失效，0 表示不过期"), "allow_download": boolean("允许下载，默认是")}, "paths"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Paths    []string `json:"paths"`
				Password string   `json:"password"`
				Hours    int64    `json:"expires_in_hours"`
				Download *bool    `json:"allow_download"`
			}](args)
			if err != nil {
				return nil, err
			}
			in := share.Input{AllowDownload: a.Download == nil || *a.Download, AllowPreview: true, Proxy: true}
			if a.Password != "" {
				in.Password = &a.Password
			}
			if a.Hours > 0 {
				in.ExpiresAt = time.Now().Add(time.Duration(a.Hours) * time.Hour).Unix()
			}
			for _, p := range a.Paths {
				g, err := s.mcpPath(c, p, access.Share)
				if err != nil {
					return nil, err
				}
				if err := s.Access.Decide(c.User, g, access.Read); err != nil {
					return nil, err
				}
				if err := s.mcpCheckTree(c, g); err != nil {
					return nil, err
				}
				in.Paths = append(in.Paths, g)
			}
			sh, err := s.Shares.Create(c.User.ID, in, s.Auth.Hasher(r.Context(), c.User.ID))
			if err != nil {
				return nil, err
			}
			note(r).Targets = sh.Paths
			return map[string]any{"id": sh.ID, "url": s.mcpBase(r) + "/@s/" + sh.ID, "has_password": sh.HasPassword, "expires_at": sh.ExpiresAt}, nil
		}},
	"delete_share": {title: "删除分享", desc: "删除自己创建的分享，链接立即失效。", kind: mcpWrite, act: "share.delete", destructive: true,
		schema: obj(map[string]any{"id": str("分享编号")}, "id"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				ID string `json:"id"`
			}](args)
			if err != nil {
				return nil, err
			}
			sh, err := s.ownShare(c.Limited(), a.ID)
			if err != nil {
				return nil, err
			}
			note(r).Targets = sh.Paths
			return map[string]any{"deleted": a.ID}, s.Shares.Delete(a.ID)
		}},
	"list_tasks": {title: "列出任务", desc: "列出自己的后台任务（复制、移动、解压、离线下载）和进度。", kind: mcpRead, schema: obj(map[string]any{}),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, _ json.RawMessage) (any, error) {
			list, err := s.Tasks.List(c.User.ID)
			if err != nil {
				return nil, err
			}
			list = visibleTasks(c.Limited(), list)
			if len(list) > 50 {
				list = list[:50]
			}
			return map[string]any{"tasks": list}, nil
		}},
	"get_task": {title: "查看任务", desc: "查看一个后台任务的进度和失败项。", kind: mcpRead,
		schema: obj(map[string]any{"id": integer("任务编号")}, "id"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				ID int64 `json:"id"`
			}](args)
			if err != nil {
				return nil, err
			}
			t, err := s.taskOf(c.Limited(), a.ID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"task": taskView(t)}, nil
		}},
	"cancel_task": {title: "取消任务", desc: "取消一个等待中或运行中的后台任务。", kind: mcpWrite, act: "task.cancel",
		schema: obj(map[string]any{"id": integer("任务编号")}, "id"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				ID int64 `json:"id"`
			}](args)
			if err != nil {
				return nil, err
			}
			t, err := s.taskOf(c.Limited(), a.ID)
			if err != nil {
				return nil, err
			}
			noteTask(r, t)
			return map[string]any{"canceled": a.ID}, s.Tasks.Cancel(a.ID)
		}},
	"get_settings": {title: "读取设置", desc: "读取一个设置分区：site（站点名、欢迎语、自定义样式）、guest（访客）、links（签名链接有效期）、tasks（任务并发）、index（搜索索引）。", kind: mcpSettings,
		schema: obj(map[string]any{"section": map[string]any{"type": "string", "enum": []string{"site", "guest", "links", "tasks", "index"}}}, "section"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Section string `json:"section"`
			}](args)
			if err != nil {
				return nil, err
			}
			v, err := s.sectionValue(a.Section)
			if err != nil {
				return nil, err
			}
			return map[string]any{"section": a.Section, "values": v}, nil
		}},
	"update_settings": {title: "修改设置", desc: "修改一个设置分区。values 只需要包含要改的字段，没给的字段保持原值。", kind: mcpSettings, act: "setting.save",
		schema: obj(map[string]any{"section": map[string]any{"type": "string", "enum": []string{"site", "guest", "links", "tasks", "index"}},
			"values": map[string]any{"type": "object", "description": "要修改的字段"}}, "section", "values"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Section string          `json:"section"`
				Values  json.RawMessage `json:"values"`
			}](args)
			if err != nil {
				return nil, err
			}
			cur, err := s.sectionValue(a.Section)
			if err != nil {
				return nil, err
			}
			// 先放当前值，再覆盖给出的字段：没给的字段保持原值。
			merged, _ := json.Marshal(cur)
			var m map[string]any
			json.Unmarshal(merged, &m)
			var patch map[string]any
			if err := json.Unmarshal(a.Values, &patch); err != nil {
				return nil, errors.New("values 必须是对象")
			}
			for k, v := range patch {
				if _, ok := m[k]; !ok {
					return nil, errors.New("没有这个字段：" + k)
				}
				m[k] = v
			}
			b, _ := json.Marshal(m)
			if err := s.setSection(a.Section, b); err != nil {
				return nil, err
			}
			note(r).Targets = []string{a.Section}
			v, _ := s.sectionValue(a.Section)
			s.Log.Warn("MCP 修改了设置", "section", a.Section, "user", c.User.Name, "token", c.TokenID)
			return map[string]any{"section": a.Section, "values": v}, nil
		}},
	"list_storages": {title: "列出存储", desc: "列出挂载的存储（挂载路径、类型、状态）。不包含任何凭据。", kind: mcpSettings, schema: obj(map[string]any{}),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, _ json.RawMessage) (any, error) {
			list, err := s.FS.ListStorages()
			if err != nil {
				return nil, err
			}
			out := []map[string]any{}
			for _, st := range list {
				out = append(out, map[string]any{"id": st.ID, "mount_path": st.MountPath, "driver": st.Driver, "status": st.Status, "error": st.Error, "disabled": st.Disabled, "remark": st.Remark})
			}
			return map[string]any{"storages": out}, nil
		}},
	"set_storage_enabled": {title: "启用或停用存储", desc: "启用或停用一个存储（不改变它的其他配置）。", kind: mcpSettings, act: "storage.update",
		schema: obj(map[string]any{"id": integer("存储编号"), "enabled": boolean("是否启用")}, "id", "enabled"),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				ID      int64 `json:"id"`
				Enabled bool  `json:"enabled"`
			}](args)
			if err != nil {
				return nil, err
			}
			v, err := s.FS.SetStorageDisabled(r.Context(), a.ID, !a.Enabled)
			if err != nil {
				return nil, err
			}
			note(r).Targets, note(r).Detail = []string{v.MountPath}, "disabled"
			if a.Enabled {
				note(r).Detail = "enabled"
			}
			s.Log.Warn("MCP 修改了存储状态", "storage", a.ID, "enabled", a.Enabled, "user", c.User.Name)
			return map[string]any{"id": v.ID, "mount_path": v.MountPath, "status": v.Status}, nil
		}},
	"build_search_index": {title: "建立搜索索引", desc: "遍历存储建立文件名索引（后台任务）。", kind: mcpSettings, act: "setting.index_build",
		schema: obj(map[string]any{"paths": strList("只遍历这些目录，留空表示全部"), "depth": integer("最大深度，0 表示不限")}),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, args json.RawMessage) (any, error) {
			a, err := decode[struct {
				Paths []string `json:"paths"`
				Depth int      `json:"depth"`
			}](args)
			if err != nil {
				return nil, err
			}
			note(r).Targets = a.Paths
			id, err := s.Tasks.Submit(search.KindIndex, c.User.ID, "建立搜索索引", search.IndexParams{V: 1, Paths: a.Paths, Depth: a.Depth})
			if err != nil {
				return nil, err
			}
			return map[string]any{"task": id}, nil
		}},
	"revoke_all_links": {title: "作废所有签名链接", desc: "作废之前签发的所有下载链接（包括列表里的和外部播放器用的）。", kind: mcpSettings, act: "setting.revoke_links", destructive: true, schema: obj(map[string]any{}),
		run: func(s *Server, r *http.Request, c *auth.MCPCredential, _ json.RawMessage) (any, error) {
			if err := s.Signer.RevokeAll(); err != nil {
				return nil, err
			}
			s.Log.Warn("MCP 作废了所有签名链接", "user", c.User.Name)
			return map[string]any{"revoked": true}, nil
		}},
}

func (s *Server) mcpTransfer(r *http.Request, c *auth.MCPCredential, args json.RawMessage, move bool) (any, error) {
	a, err := decode[struct {
		Paths    []string `json:"paths"`
		Dst      string   `json:"destination"`
		Conflict string   `json:"conflict"`
	}](args)
	if err != nil {
		return nil, err
	}
	if len(a.Paths) == 0 || len(a.Paths) > 1000 {
		return nil, errors.New("一次 1～1000 项")
	}
	act, kind := access.Copy, transfer.KindCopy
	if move {
		act, kind = access.Move, transfer.KindMove
	}
	dst, err := s.mcpPath(c, a.Dst, access.Write)
	if err != nil {
		return nil, err
	}
	if err := s.mcpCheckPassword(c, dst); err != nil {
		return nil, err
	}
	var src []string
	for _, p := range a.Paths {
		g, err := s.mcpPath(c, p, act)
		if err != nil {
			return nil, err
		}
		if err := s.mcpCheckTree(c, g); err != nil {
			return nil, err
		}
		src = append(src, g)
	}
	switch a.Conflict {
	case transfer.ConflictSkip, transfer.ConflictOverwrite, transfer.ConflictRename:
	default:
		a.Conflict = transfer.ConflictSkip
	}
	title := path.Base(src[0]) + " → " + access.Strip(c.User, dst)
	note(r).Targets, note(r).Detail = src, dst
	id, err := s.Tasks.Submit(kind, c.User.ID, title, transfer.CopyParams{V: 1, Src: src, Dst: dst, Conflict: a.Conflict})
	if err != nil {
		return nil, err
	}
	return map[string]any{"task": id}, nil
}

// mcpCheckPassword：MCP 客户端没法输入目录密码，设了密码的目录对非管理员一律不可见。
func (s *Server) mcpCheckPassword(c *auth.MCPCredential, dir string) error {
	if c.User.IsAdmin() {
		return nil
	}
	if s.Meta.Resolve(dir).PasswordHash != "" {
		return errors.New("这个目录设了访问密码，MCP 不能访问")
	}
	return nil
}

// mcpCheckTree 是 checkTree 的 MCP 版：整棵子树里只要有设了密码的目录，非管理员就不能复制、移动或分享它。
func (s *Server) mcpCheckTree(c *auth.MCPCredential, g string) error {
	if c.User.IsAdmin() {
		return nil
	}
	if err := s.mcpCheckPassword(c, path.Dir(g)); err != nil {
		return err
	}
	if err := s.mcpCheckPassword(c, g); err != nil {
		return err
	}
	if len(s.Meta.LockedUnder(g)) > 0 {
		return errors.New("这个目录里有设了访问密码的子目录，MCP 不能整个复制、移动、改名、删除或分享它")
	}
	return nil
}

// mcpCheckWhole 是 checkWhole 的 MCP 版。
func (s *Server) mcpCheckWhole(c *auth.MCPCredential, g string, others ...string) error {
	for _, p := range append([]string{g}, others...) {
		if !s.Access.Uniform(c.User, p) {
			return errSubtreeRules
		}
	}
	return s.mcpCheckTree(c, g)
}

func (s *Server) sectionValue(section string) (any, error) {
	switch section {
	case "site":
		return s.Settings.Site(), nil
	case "guest":
		return s.Settings.Guest(), nil
	case "links":
		return s.Settings.Links(), nil
	case "tasks":
		return s.Settings.Tasks(), nil
	case "index":
		return s.Settings.Index(), nil
	}
	return nil, errors.New("没有这个设置分区")
}

func (s *Server) setSection(section string, raw []byte) error {
	dec := func(v any) error {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		return d.Decode(v)
	}
	switch section {
	case "site":
		var v settings.Site
		if err := dec(&v); err != nil {
			return err
		}
		return s.Settings.SetSite(v)
	case "guest":
		var v settings.Guest
		if err := dec(&v); err != nil {
			return err
		}
		return s.Settings.SetGuest(v)
	case "links":
		var v settings.Links
		if err := dec(&v); err != nil {
			return err
		}
		return s.Settings.SetLinks(v)
	case "tasks":
		var v settings.Tasks
		if err := dec(&v); err != nil {
			return err
		}
		if err := s.Settings.SetTasks(v); err != nil {
			return err
		}
		if OnTasksChanged != nil {
			OnTasksChanged(v)
		}
		return nil
	case "index":
		var v settings.Index
		if err := dec(&v); err != nil {
			return err
		}
		return s.Settings.SetIndex(v)
	}
	return errors.New("没有这个设置分区")
}

// ---- 个人设置里的 MCP 令牌管理 ----

func (s *Server) handleMCPTokens(w http.ResponseWriter, _ *http.Request, u *auth.User) error {
	list, err := s.Auth.ListMCPTokens(u.ID)
	if err != nil {
		return err
	}
	for i := range list {
		list[i].Paths = shownScopes(u, list[i].Paths)
	}
	return writeJSON(w, list)
}

func (s *Server) handleMCPTokenCreate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in auth.MCPTokenInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := joinScopes(u, in.Paths)
	if err != nil {
		return err
	}
	in.Paths = g
	if in.AllowSettings && !u.IsAdmin() {
		in.AllowSettings = false // 设置类工具只对管理员有意义
	}
	plain, item, err := s.Auth.CreateMCPToken(u, in)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{item.Name}
	item.Paths = shownScopes(u, item.Paths)
	return writeJSON(w, map[string]any{"token": plain, "item": item, "endpoint": s.mcpBase(r) + "/mcp"})
}

func (s *Server) handleMCPTokenUpdate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in auth.MCPTokenUpdate
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Paths, err = newScopes(u, in.Paths); err != nil {
		return err
	}
	in.AllowSettings = in.AllowSettings && u.IsAdmin() // 和新建一样，设置类工具只对管理员有意义
	old, now, err := s.Auth.UpdateMCPToken(u, id, in)
	if errors.Is(err, auth.ErrNoMCPToken) {
		return err
	}
	if err != nil {
		return badRequest(err.Error())
	}
	noteCredential(r, credential{old.Name, old.Paths, old.ReadOnly, old.AllowSettings, old.ExpiresAt},
		credential{now.Name, now.Paths, now.ReadOnly, now.AllowSettings, now.ExpiresAt})
	now.Paths = shownScopes(u, now.Paths)
	return writeJSON(w, map[string]any{"item": now})
}

func (s *Server) handleMCPTokenDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	list, _ := s.Auth.ListMCPTokens(u.ID)
	for _, t := range list {
		if t.ID == id {
			note(r).Targets = []string{t.Name}
		}
	}
	if err := s.Auth.DeleteMCPToken(u.ID, id); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}
