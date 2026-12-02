package cloud189

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase/cnbasetest"
)

type node struct {
	id, parent, name string
	folder           bool
	data             []byte
}

type upload struct {
	parent, name, fileMD5, sliceMD5 string
	size, slice                     int64
	exists                          bool
	parts                           map[int][]byte
}

// fake 是一个极简的天翼账号中心加云盘接口加上传服务。
type fake struct {
	t   *testing.T
	srv *httptest.Server
	key *rsa.PrivateKey
	pw  string

	mu                                 sync.Mutex
	access, refresh                    string
	sessKey, sessSecret, famKey, famSe string
	toURL                              string
	gen                                int
	logins, refreshes, byAccess        int
	nodes                              map[string]*node
	ups                                map[string]*upload
	tasks                              map[string]int
	next                               int
	calls                              map[string]int
}

func newFake(t *testing.T) *fake {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var pw [8]byte
	_, _ = rand.Read(pw[:])
	f := &fake{t: t, key: k, pw: hex.EncodeToString(pw[:]), nodes: map[string]*node{"-11": {id: "-11", folder: true}, "": {id: "", folder: true}},
		ups: map[string]*upload{}, tasks: map[string]int{}, calls: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(parent, name string, folder bool, data []byte) *node {
	f.next++
	n := &node{id: strconv.Itoa(1000 + f.next), parent: parent, name: name, folder: folder, data: data}
	f.nodes[n.id] = n
	return n
}

func (f *fake) child(parent, name string) *node {
	for _, n := range f.nodes {
		if n.parent == parent && n.name == name && n.id != "-11" && n.id != "" {
			return n
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func resErr(w http.ResponseWriter, code, msg string) {
	writeJSON(w, 400, map[string]any{"res_code": code, "res_message": msg})
}

// newSession 发一组新的会话（tokens 为真时同时换新令牌）。
func (f *fake) newSession(tokens bool) map[string]any {
	f.gen++
	if tokens {
		f.access, f.refresh = fmt.Sprintf("at%d", f.gen), fmt.Sprintf("rt%d", f.gen)
	}
	f.sessKey, f.sessSecret = fmt.Sprintf("sk%d", f.gen), fmt.Sprintf("%032d", f.gen)
	f.famKey, f.famSe = fmt.Sprintf("fk%d", f.gen), fmt.Sprintf("F%031d", f.gen)
	return map[string]any{"res_code": 0, "sessionKey": f.sessKey, "sessionSecret": f.sessSecret, "familySessionKey": f.famKey,
		"familySessionSecret": f.famSe, "accessToken": f.access, "refreshToken": f.refresh, "loginName": "user"}
}

func (f *fake) decrypt(s string) string {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "{NRP}"))
	if err != nil {
		return ""
	}
	out, err := rsa.DecryptPKCS1v15(nil, f.key, b)
	if err != nil {
		return ""
	}
	return string(out)
}

func aesDecrypt(hexStr, key string) map[string]string {
	b, _ := hex.DecodeString(hexStr)
	block, _ := aes.NewCipher([]byte(key))
	out := make([]byte, len(b))
	for i := 0; i+16 <= len(b); i += 16 {
		block.Decrypt(out[i:i+16], b[i:i+16])
	}
	if len(out) > 0 {
		out = out[:len(out)-int(out[len(out)-1])]
	}
	m := map[string]string{}
	for _, kv := range strings.Split(string(out), "&") {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func (f *fake) serveLogin(w http.ResponseWriter, r *http.Request) bool {
	_ = r.ParseForm()
	switch r.URL.Path {
	case "/api/portal/unifyLoginForPC.action":
		http.SetCookie(w, &http.Cookie{Name: "LOGIN_SID", Value: "s1", Path: "/"})
		http.Redirect(w, r, "/api/logbox/separate/web/index.html?appId="+appID+"&lt=LT1&reqId=RQ1", http.StatusFound)
	case "/api/logbox/separate/web/index.html":
		_, _ = w.Write([]byte("<html></html>"))
	case "/api/logbox/oauth2/appConf.do":
		if r.Header.Get("lt") != "LT1" || r.Header.Get("REQID") != "RQ1" {
			writeJSON(w, 200, map[string]any{"result": "-1", "msg": "bad lt"})
			return true
		}
		writeJSON(w, 200, map[string]any{"result": "0", "data": map[string]string{"paramId": "PID"}})
	case "/api/logbox/config/encryptConf.do":
		der, _ := x509.MarshalPKIXPublicKey(&f.key.PublicKey)
		writeJSON(w, 200, map[string]any{"result": 0, "data": map[string]string{"pre": "{NRP}", "pubKey": base64.StdEncoding.EncodeToString(der)}})
	case "/api/logbox/oauth2/needcaptcha.do":
		_, _ = w.Write([]byte("0"))
	case "/api/logbox/oauth2/loginSubmit.do":
		c, err := r.Cookie("LOGIN_SID")
		if err != nil || c.Value != "s1" || r.Form.Get("paramId") != "PID" || r.Header.Get("user-finger") == "" {
			writeJSON(w, 200, map[string]any{"result": -1, "msg": "会话不对"})
			return true
		}
		if f.decrypt(r.Form.Get("userName")) != "user@example.com" || f.decrypt(r.Form.Get("password")) != f.pw {
			writeJSON(w, 200, map[string]any{"result": -2, "msg": "密码错误"})
			return true
		}
		f.logins++
		f.toURL = fmt.Sprintf("https://example.com/cb?code=c%d", f.logins)
		writeJSON(w, 200, map[string]any{"result": 0, "toUrl": f.toURL})
	case "/getSessionForPC.action":
		q := r.URL.Query()
		switch {
		case q.Get("redirectURL") != "" && q.Get("redirectURL") == f.toURL:
			f.toURL = ""
			writeJSON(w, 200, f.newSession(true))
		case q.Get("accessToken") != "" && q.Get("accessToken") == f.access:
			f.byAccess++
			writeJSON(w, 200, f.newSession(false))
		default:
			resErr(w, "UserInvalidOpenToken", "invalid token")
		}
	case "/api/oauth2/refreshToken.do":
		if r.Form.Get("refreshToken") == "" || r.Form.Get("refreshToken") != f.refresh || r.Form.Get("clientId") != appID {
			writeJSON(w, 200, map[string]any{"result": -1, "msg": "refresh token expired"})
			return true
		}
		f.refreshes++
		f.gen++
		f.access, f.refresh = fmt.Sprintf("at%d", f.gen), fmt.Sprintf("rt%d", f.gen)
		writeJSON(w, 200, map[string]any{"accessToken": f.access, "refreshToken": f.refresh, "expiresIn": 3600})
	default:
		return false
	}
	return true
}

func (f *fake) list(w http.ResponseWriter, q url.Values) {
	p := f.nodes[q.Get("folderId")]
	if p == nil || !p.folder {
		resErr(w, "FolderNotFound", "no folder")
		return
	}
	var kids []*node
	for _, n := range f.nodes {
		if n.parent == p.id && n.id != "-11" && n.id != "" {
			kids = append(kids, n)
		}
	}
	sort.Slice(kids, func(i, j int) bool {
		if kids[i].folder != kids[j].folder {
			return kids[i].folder
		}
		return kids[i].name < kids[j].name
	})
	page, _ := strconv.Atoi(q.Get("pageNum"))
	size, _ := strconv.Atoi(q.Get("pageSize"))
	start := min((page-1)*size, len(kids))
	end := min(start+size, len(kids))
	files, folders := []map[string]any{}, []map[string]any{}
	for _, n := range kids[start:end] {
		m := map[string]any{"id": n.id, "name": n.name, "lastOpTime": "2024-01-02 03:04:05"}
		if n.folder {
			folders = append(folders, m)
		} else {
			sum := md5.Sum(n.data)
			m["size"], m["md5"] = len(n.data), strings.ToUpper(hex.EncodeToString(sum[:]))
			// 文件 ID 有时是数字。
			m["id"], _ = strconv.Atoi(n.id)
			files = append(files, m)
		}
	}
	count := len(kids)
	if start >= len(kids) {
		count = 0
	}
	writeJSON(w, 200, map[string]any{"res_code": 0, "fileListAO": map[string]any{"count": count, "fileList": files, "folderList": folders}})
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[r.URL.Path]++
	if f.serveLogin(w, r) {
		return
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/dl/"):
		if r.URL.Query().Get("b") != "2" {
			w.WriteHeader(400)
			return
		}
		http.Redirect(w, r, f.srv.URL+"/real/"+strings.TrimPrefix(r.URL.Path, "/dl/"), http.StatusFound)
		return
	case strings.HasPrefix(r.URL.Path, "/part/"):
		f.calls["/part/"]++
		seg := strings.Split(r.URL.Path, "/")
		up := f.ups[seg[2]]
		no, _ := strconv.Atoi(seg[3])
		if up == nil || r.Header.Get("X-Test") != "ok" || r.URL.Query().Get("clientType") != pcClient {
			w.WriteHeader(403)
			return
		}
		b, _ := io.ReadAll(r.Body)
		up.parts[no] = b
		return
	}
	// 签名校验：会话不对时返回 InvalidSessionKey。
	key := r.Header.Get("SessionKey")
	var secret string
	switch {
	case key != "" && key == f.sessKey:
		secret = f.sessSecret
	case key != "" && key == f.famKey:
		secret = f.famSe
	default:
		resErr(w, "InvalidSessionKey", "session expired")
		return
	}
	q := r.URL.Query()
	if r.Header.Get("Signature") != signatureFake(secret, key, r.Method, r.URL.Path, r.Header.Get("Date"), q.Get("params")) || q.Get("clientType") != pcClient {
		resErr(w, "InvalidSignature", "bad signature")
		return
	}
	family := key == f.famKey
	_ = r.ParseForm()
	var enc map[string]string
	if p := q.Get("params"); p != "" {
		enc = aesDecrypt(p, secret[:16])
	}
	switch strings.TrimPrefix(r.URL.Path, "/family/file") {
	case "/portal/getUserSizeInfo.action":
		writeJSON(w, 200, map[string]any{"res_code": 0, "cloudCapacityInfo": map[string]int{"totalSize": 1000, "usedSize": 10}, "familyCapacityInfo": map[string]int{"totalSize": 2000, "usedSize": 20}})
	case "/family/manage/getFamilyList.action":
		writeJSON(w, 200, map[string]any{"familyInfoResp": []map[string]any{{"familyId": 777, "remarkName": "home"}}})
	case "/listFiles.action":
		if family != (q.Get("familyId") == "777") {
			resErr(w, "InvalidParam", "family")
			return
		}
		f.list(w, q)
	case "/getFileDownloadUrl.action":
		n := f.nodes[q.Get("fileId")]
		if n == nil {
			resErr(w, "FileNotFound", "no file")
			return
		}
		writeJSON(w, 200, map[string]any{"res_code": 0, "fileDownloadUrl": f.srv.URL + "/dl/" + n.id + "?a=1&amp;b=2"})
	case "/createFolder.action":
		pid := q.Get("parentFolderId")
		if family {
			pid = q.Get("parentId")
		}
		p := f.nodes[pid]
		if p == nil {
			resErr(w, "FolderNotFound", "no parent")
			return
		}
		if f.child(p.id, q.Get("folderName")) != nil {
			resErr(w, "FileAlreadyExists", "exists")
			return
		}
		n := f.add(p.id, q.Get("folderName"), true, nil)
		writeJSON(w, 200, map[string]any{"res_code": 0, "id": n.id, "name": n.name, "lastOpTime": "2024-01-02 03:04:05"})
	case "/renameFile.action", "/renameFolder.action":
		id, name := q.Get("fileId"), q.Get("destFileName")
		if strings.HasSuffix(r.URL.Path, "Folder.action") {
			id, name = q.Get("folderId"), q.Get("destFolderName")
		}
		n := f.nodes[id]
		if n == nil || n.folder != strings.HasSuffix(r.URL.Path, "Folder.action") {
			resErr(w, "FileNotFound", "no file")
			return
		}
		if f.child(n.parent, name) != nil {
			resErr(w, "FileAlreadyExists", "exists")
			return
		}
		n.name = name
		writeJSON(w, 200, map[string]any{"res_code": 0, "id": n.id, "name": n.name})
	case "/batch/createBatchTask.action":
		var infos []batchInfo
		_ = json.Unmarshal([]byte(r.Form.Get("taskInfos")), &infos)
		f.next++
		id := "task" + strconv.Itoa(f.next)
		status := 4
		for _, in := range infos {
			n := f.nodes[in.FileID]
			if n == nil {
				resErr(w, "FileNotFound", "no file")
				return
			}
			dst := r.Form.Get("targetFolderId")
			switch r.Form.Get("type") {
			case "DELETE":
				delete(f.nodes, n.id)
			case "MOVE", "COPY":
				if f.child(dst, n.name) != nil {
					status = 2
					continue
				}
				if r.Form.Get("type") == "MOVE" {
					n.parent = dst
				} else {
					f.add(dst, n.name, n.folder, n.data)
				}
			}
		}
		f.tasks[id] = status
		writeJSON(w, 200, map[string]any{"res_code": 0, "taskId": id})
	case "/batch/checkBatchTask.action":
		id := r.Form.Get("taskId")
		st, ok := f.tasks[id]
		if !ok {
			resErr(w, "TaskNotFound", "no task")
			return
		}
		// 第一次查询时还在执行，验证轮询。
		if st > 0 {
			f.tasks[id] = -st
			st = 3
		} else {
			st = -st
		}
		writeJSON(w, 200, map[string]any{"res_code": 0, "taskId": id, "taskStatus": st})
	case "/upl/person/initMultiUpload", "/upl/family/initMultiUpload":
		if family != strings.Contains(r.URL.Path, "/family/") || enc["fileMd5"] == "" {
			writeJSON(w, 400, map[string]any{"code": "InvalidParam"})
			return
		}
		name, _ := url.QueryUnescape(enc["fileName"])
		size, _ := strconv.ParseInt(enc["fileSize"], 10, 64)
		slice, _ := strconv.ParseInt(enc["sliceSize"], 10, 64)
		pid := enc["parentFolderId"]
		if f.nodes[pid] == nil {
			writeJSON(w, 400, map[string]any{"code": "FolderNotFound"})
			return
		}
		f.next++
		id := "U" + strconv.Itoa(f.next)
		up := &upload{parent: pid, name: name, size: size, slice: slice, fileMD5: enc["fileMd5"], sliceMD5: enc["sliceMd5"], parts: map[int][]byte{}}
		for _, n := range f.nodes {
			sum := md5.Sum(n.data)
			if !n.folder && strings.ToUpper(hex.EncodeToString(sum[:])) == up.fileMD5 && int64(len(n.data)) == size {
				up.exists = true
				up.parts[1] = n.data
			}
		}
		f.ups[id] = up
		exists := 0
		if up.exists {
			exists = 1
		}
		writeJSON(w, 200, map[string]any{"code": "SUCCESS", "data": map[string]any{"uploadFileId": id, "fileDataExists": exists}})
	case "/upl/person/getMultiUploadUrls", "/upl/family/getMultiUploadUrls":
		id := enc["uploadFileId"]
		if f.ups[id] == nil {
			writeJSON(w, 400, map[string]any{"code": "UploadFileNotFound"})
			return
		}
		urls := map[string]any{}
		for _, pi := range strings.Split(enc["partInfo"], ",") {
			no, _, _ := strings.Cut(pi, "-")
			urls["partNumber_"+no] = map[string]string{"requestURL": f.srv.URL + "/part/" + id + "/" + no + "?sig=1", "requestHeader": "X-Test=ok&Content-Type=application/octet-stream"}
			f.ups[id].sliceMD5 += "|" + pi
		}
		writeJSON(w, 200, map[string]any{"code": "SUCCESS", "uploadUrls": urls})
	case "/upl/person/commitMultiUploadFile", "/upl/family/commitMultiUploadFile":
		id := enc["uploadFileId"]
		up := f.ups[id]
		if up == nil {
			writeJSON(w, 400, map[string]any{"code": "UploadFileNotFound"})
			return
		}
		var all []byte
		for i := 1; i <= len(up.parts); i++ {
			all = append(all, up.parts[i]...)
		}
		sum := md5.Sum(all)
		if int64(len(all)) != up.size || strings.ToUpper(hex.EncodeToString(sum[:])) != up.fileMD5 {
			writeJSON(w, 400, map[string]any{"code": "FileMd5Mismatch"})
			return
		}
		// 每个分片的 MD5 要和 partInfo 里报的一致。
		for i := 1; i <= len(up.parts) && !up.exists; i++ {
			ps := md5.Sum(up.parts[i])
			if !strings.Contains(up.sliceMD5, fmt.Sprintf("|%d-%s", i, base64.StdEncoding.EncodeToString(ps[:]))) {
				writeJSON(w, 400, map[string]any{"code": "SliceMd5Mismatch"})
				return
			}
		}
		if old := f.child(up.parent, up.name); old != nil {
			if enc["opertype"] != "3" {
				up.name += "(1)"
			} else {
				delete(f.nodes, old.id)
			}
		}
		delete(f.ups, id)
		n := f.add(up.parent, up.name, false, all)
		uid, _ := strconv.Atoi(n.id)
		writeJSON(w, 200, map[string]any{"code": "SUCCESS", "file": map[string]any{"userFileId": uid, "fileName": n.name, "fileSize": len(all), "fileMd5": up.fileMD5, "createDate": "2024-01-02 03:04:05"}})
	default:
		http.NotFound(w, r)
	}
}

func signatureFake(secret, key, method, uri, date, params string) string {
	mac := hmac.New(sha1.New, []byte(secret))
	data := "SessionKey=" + key + "&Operate=" + method + "&RequestURI=" + uri + "&Date=" + date
	if params != "" {
		data += "&params=" + params
	}
	mac.Write([]byte(data))
	return strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
}

func newDriver(f *fake) *Cloud189 {
	return &Cloud189{web: f.srv.URL, auth: f.srv.URL, api: f.srv.URL, upload: f.srv.URL + "/upl", lim: cnbase.NewLimiter(0), page: 2, poll: time.Millisecond, partSz: 4}
}

func setup(t *testing.T, cfg Config) (*fake, *Cloud189, *cnbasetest.Env) {
	f := newFake(t)
	if cfg.Username == "" {
		cfg.Username, cfg.Password = "user@example.com", f.pw
	}
	env := cnbasetest.New(cfg, f.srv.Client(), 2)
	d := newDriver(f)
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return f, d, env
}

func TestPasswordLoginAndRenew(t *testing.T) {
	f, d, env := setup(t, Config{})
	ctx := context.Background()
	if f.logins != 1 || env.Saved("refresh_token") != f.refresh || env.Saved("access_token") != f.access {
		t.Fatalf("登录后应当写回令牌：%d %q %q", f.logins, env.Saved("refresh_token"), env.Saved("access_token"))
	}
	// 会话失效：用访问令牌换新会话，不重新登录。
	f.mu.Lock()
	f.sessKey = "dead"
	f.mu.Unlock()
	if _, err := d.List(ctx, driver.Ref{Path: "/"}); err != nil {
		t.Fatal(err)
	}
	if f.byAccess != 1 || f.logins != 1 {
		t.Fatalf("应当用访问令牌续会话：%d %d", f.byAccess, f.logins)
	}
	// 访问令牌也失效：用刷新令牌换新令牌并写回（写回失败一次后成功）。
	f.mu.Lock()
	f.sessKey, f.access = "dead", "revoked"
	f.mu.Unlock()
	env.FailSaves(1)
	if _, _, err := d.Space(ctx); err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 1 || env.Saved("refresh_token") != f.refresh || env.Saved("access_token") != f.access {
		t.Fatalf("刷新令牌后应当写回：%d %q", f.refreshes, env.Saved("refresh_token"))
	}
	// 令牌都失效：用账号密码重新登录。
	f.mu.Lock()
	f.sessKey, f.access, f.refresh = "dead", "revoked", "revoked"
	f.mu.Unlock()
	if _, err := d.List(ctx, driver.Ref{Path: "/"}); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 || env.Saved("refresh_token") != f.refresh {
		t.Fatalf("应当重新登录并写回：%d %q", f.logins, env.Saved("refresh_token"))
	}
}

func TestRefreshTokenOnlyAndBadPassword(t *testing.T) {
	f := newFake(t)
	f.refresh = "rt-given"
	env := cnbasetest.New(Config{RefreshToken: "rt-given"}, f.srv.Client(), 1)
	d := newDriver(f)
	if err := d.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if f.logins != 0 || f.refreshes != 1 || env.Saved("refresh_token") != f.refresh {
		t.Fatalf("只有刷新令牌时应当刷新并写回：%d %d %q", f.logins, f.refreshes, env.Saved("refresh_token"))
	}
	// 刷新令牌失效、又没有账号密码：报错。
	f.mu.Lock()
	f.sessKey, f.access, f.refresh = "dead", "revoked", "revoked"
	f.mu.Unlock()
	if _, err := d.List(context.Background(), driver.Ref{Path: "/"}); err == nil {
		t.Fatal("令牌都失效又没有密码时应当报错")
	}
	// 密码错误。
	env2 := cnbasetest.New(Config{Username: "user@example.com", Password: "wrong"}, f.srv.Client(), 1)
	if err := newDriver(f).Init(context.Background(), env2); err == nil || !strings.Contains(err.Error(), "密码错误") {
		t.Fatalf("密码错误时应当报错：%v", err)
	}
	if err := newDriver(f).Init(context.Background(), cnbasetest.New(Config{}, f.srv.Client(), 1)); err == nil {
		t.Fatal("什么都没填应当报错")
	}
}

func TestListOpenAndErrors(t *testing.T) {
	f, d, _ := setup(t, Config{})
	ctx := context.Background()
	f.mu.Lock()
	dir := f.add("-11", "docs", true, nil)
	f.add(dir.id, "sub", true, nil)
	for i := 0; i < 4; i++ {
		f.add(dir.id, fmt.Sprintf("n%d.txt", i), false, []byte("hello"))
	}
	f.mu.Unlock()
	es, err := d.List(ctx, driver.Ref{Path: "/docs"})
	if err != nil || len(es) != 5 || !es[0].IsDir || es[1].Size != 5 || es[1].Hashes["md5"] != "5d41402abc4b2a76b9719d911017c592" || es[1].ModTime.IsZero() {
		t.Fatalf("列目录（应翻三页）：%+v %v", es, err)
	}
	l, err := d.Open(ctx, driver.Ref{Path: "/docs/n2.txt"}, driver.OpenOptions{Redirect: true})
	if err != nil || !strings.HasPrefix(l.URL, f.srv.URL+"/real/") {
		t.Fatalf("取链接应当跟随一次跳转：%+v %v", l, err)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/docs/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的文件应当是 ErrNotFound：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "docs"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重名目录应当是 ErrExists：%v", err)
	}
	if err := d.call(ctx, http.MethodPost, d.api+"/createFolder.action", url.Values{"folderName": {"docs"}, "parentFolderId": {"-11"}}, nil, nil, false, nil); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("服务端的重名错误应当是 ErrExists：%v", err)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "a\x01"); err == nil {
		t.Fatal("非法名字应当报错")
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不能删除根目录")
	}
	f.mu.Lock()
	for id, n := range f.nodes {
		if n.name == "n3.txt" {
			delete(f.nodes, id)
		}
	}
	f.mu.Unlock()
	if _, err := d.Open(ctx, driver.Ref{Path: "/docs/n3.txt"}, driver.OpenOptions{}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("外部删除后应当是 ErrNotFound：%v", err)
	}
	used, total, err := d.Space(ctx)
	if err != nil || used != 10 || total != 1000 {
		t.Fatalf("容量：%d %d %v", used, total, err)
	}
}

func TestWriteOps(t *testing.T) {
	f, d, _ := setup(t, Config{})
	ctx := context.Background()
	for _, n := range []string{"a", "b"} {
		if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, n); err != nil {
			t.Fatal(err)
		}
	}
	small, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s 1.txt", Size: 3, Reader: strings.NewReader("abc")})
	if err != nil || small.Size != 3 || small.ID == "" {
		t.Fatalf("小文件上传：%+v %v", small, err)
	}
	big := []byte("0123456789abcdefghij!")
	e, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "big.bin", Size: int64(len(big)), Reader: bytes.NewReader(big)})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := append([]byte(nil), f.nodes[e.ID].data...)
	parts := f.calls["/part/"]
	f.mu.Unlock()
	if !bytes.Equal(got, big) || parts != 1+6 {
		t.Fatalf("分片拼起来不对：%q（分片请求 %d）", got, parts)
	}
	// 同样内容、大小未知：秒传。
	if _, err := d.Put(ctx, driver.Ref{Path: "/b"}, driver.Upload{Name: "copy.bin", Size: -1, Reader: bytes.NewReader(big)}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.calls["/part/"] != parts {
		t.Fatal("秒传命中时不应再传数据")
	}
	f.mu.Unlock()
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s 1.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应当 ErrExists：%v", err)
	}
	ow, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "s 1.txt", Size: 1, Reader: strings.NewReader("x"), Overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	_, oldLeft := f.nodes[small.ID]
	nn := f.nodes[ow.ID]
	f.mu.Unlock()
	if oldLeft || nn == nil || nn.name != "s 1.txt" || string(nn.data) != "x" {
		t.Fatalf("覆盖上传应当替换旧文件：%+v", nn)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/a"}, driver.Upload{Name: "empty", Size: 0, Reader: bytes.NewReader(nil)}); err != nil {
		t.Fatalf("空文件：%v", err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a/big.bin"}, "big2.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/b"}, "b2"); err != nil {
		t.Fatalf("目录改名：%v", err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/a/big2.bin"}, "empty"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改名重名应当 ErrExists：%v", err)
	}
	if _, err := d.Move(ctx, driver.Ref{Path: "/a/big2.bin"}, driver.Ref{Path: "/b2"}); err != nil {
		t.Fatal(err)
	}
	c, err := d.Copy(ctx, driver.Ref{Path: "/b2/big2.bin"}, driver.Ref{Path: "/a"})
	if err != nil || c.ID == "" || c.ID == e.ID {
		t.Fatalf("复制：%+v %v", c, err)
	}
	if _, err := d.Copy(ctx, driver.Ref{Path: "/b2/big2.bin"}, driver.Ref{Path: "/a"}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("复制到已有同名的目录应当 ErrExists：%v", err)
	}
	// 绕过缓存时由服务端报冲突（批量任务状态 2）。
	if err := d.batch(ctx, "COPY", driver.Entry{ID: e.ID, Name: "big2.bin"}, f.nodes["-11"].id, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.batch(ctx, "COPY", driver.Entry{ID: e.ID, Name: "big2.bin"}, "-11", ""); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("批量任务冲突应当 ErrExists：%v", err)
	}
	if err := d.Remove(ctx, driver.Ref{Path: "/b2/big2.bin"}); err != nil {
		t.Fatal(err)
	}
	d.tree.Drop("/")
	if _, err := d.Stat(ctx, driver.Ref{Path: "/b2/big2.bin"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应当 ErrNotFound：%v", err)
	}
	if _, err := d.Stat(ctx, driver.Ref{Path: "/a/big2.bin"}); err != nil {
		t.Fatalf("复制出来的文件应当还在：%v", err)
	}
}

func TestFamily(t *testing.T) {
	f, d, _ := setup(t, Config{Type: "family"})
	ctx := context.Background()
	if d.cfg.FamilyID != "777" {
		t.Fatalf("应当自动选家庭云：%q", d.cfg.FamilyID)
	}
	if _, err := d.Mkdir(ctx, driver.Ref{Path: "/"}, "fam"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Put(ctx, driver.Ref{Path: "/fam"}, driver.Upload{Name: "x.bin", Size: 9, Reader: strings.NewReader("123456789")}); err != nil {
		t.Fatal(err)
	}
	es, err := d.List(ctx, driver.Ref{Path: "/fam"})
	if err != nil || len(es) != 1 || es[0].Size != 9 {
		t.Fatalf("家庭云列目录：%+v %v", es, err)
	}
	if _, err := d.Rename(ctx, driver.Ref{Path: "/fam/x.bin"}, "y.bin"); err != nil {
		t.Fatal(err)
	}
	used, total, err := d.Space(ctx)
	if err != nil || used != 20 || total != 2000 {
		t.Fatalf("家庭云容量：%d %d %v", used, total, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls["/family/file/listFiles.action"] == 0 || f.calls["/upl/family/initMultiUpload"] == 0 {
		t.Fatal("家庭云应当走家庭云的接口")
	}
}

func TestSliceSize(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct{ size, want int64 }{
		{0, 10 * mb}, {10 * mb * 999, 10 * mb}, {10*mb*999 + 1, 20 * mb}, {20 * mb * 999, 20 * mb},
		{20*mb*999 + 1, 50 * mb}, {1999 * 60 * mb, 60 * mb}, {1999*60*mb + 1, 70 * mb},
	} {
		if got := sliceSize(c.size); got != c.want {
			t.Fatalf("sliceSize(%d) = %d，应为 %d", c.size, got, c.want)
		}
	}
}

func TestCancelUpload(t *testing.T) {
	_, d, _ := setup(t, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "c", Size: 10, Reader: bytes.NewReader(make([]byte, 10))})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应当返回 context.Canceled：%v", err)
	}
}
