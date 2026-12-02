package cloud189

// 登录与会话：账号密码按官方网页的方式（RSA 公钥加密）提交给天翼账号中心，换到访问令牌和刷新令牌，
// 再用访问令牌换取接口会话（sessionKey/sessionSecret）。会话失效时依次尝试：访问令牌 → 刷新令牌 → 账号密码。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/189pc：登录页参数的取法、加密配置、登录表单字段、
// 刷新令牌和换取会话的接口。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

const (
	appID       = "9317140619"
	clientType  = "10020"
	accountType = "02"
	pcClient    = "TELEPC"
	version     = "7.2.4.0" // hygiene:allow（版本号，不是 IP）
	channelID   = "web_cloud.189.cn"
	returnURL   = "https://m.cloud.189.cn/zhuanti/2020/loginErrorPc/index.html"
)

// session 是一次登录得到的会话和令牌。
type session struct {
	SessionKey          string `json:"sessionKey"`
	SessionSecret       string `json:"sessionSecret"`
	FamilySessionKey    string `json:"familySessionKey"`
	FamilySessionSecret string `json:"familySessionSecret"`
	LoginName           string `json:"loginName"`
	AccessToken         string `json:"accessToken"`
	RefreshToken        string `json:"refreshToken"`
}

// clientSuffix 是每个接口请求都要带的客户端参数。
func clientSuffix() url.Values {
	var b [8]byte
	_, _ = rand.Read(b[:])
	n := binary.BigEndian.Uint64(b[:])
	return url.Values{
		"clientType": {pcClient}, "version": {version}, "channelId": {channelID},
		"rand": {fmt.Sprintf("%d_%d", n%100000, (n>>17)%10000000000)},
	}
}

// resCode 取出 res_code（可能是数字也可能是字符串），0 和空都算成功。
func resCode(raw json.RawMessage) string {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "0" || s == "null" {
		return ""
	}
	return s
}

// sessionByAccess 用访问令牌换取会话。
func (d *Cloud189) sessionByAccess(ctx context.Context, access string) (session, error) {
	q := clientSuffix()
	q.Set("appId", appID)
	q.Set("accessToken", access)
	q.Set("returnType", "JSON")
	return d.getSession(ctx, http.MethodGet, q)
}

// getSession 调用 getSessionForPC.action（用访问令牌或者登录跳转地址）。
func (d *Cloud189) getSession(ctx context.Context, method string, q url.Values) (session, error) {
	req, err := http.NewRequestWithContext(ctx, method, d.api+"/getSessionForPC.action?"+q.Encode(), nil)
	if err != nil {
		return session{}, err
	}
	req.Header.Set("Accept", "application/json;charset=UTF-8")
	req.Header.Set("X-Request-ID", reqID())
	status, _, b, err := cnbase.Do(d.http, req)
	if err != nil {
		return session{}, err
	}
	var r struct {
		ResCode    json.RawMessage `json:"res_code"`
		ResMessage string          `json:"res_message"`
		session
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return session{}, fmt.Errorf("网盘的响应格式不对（%d）", status)
	}
	if c := resCode(r.ResCode); c != "" || r.SessionKey == "" {
		return session{}, &cnbase.APIError{Code: c, Msg: r.ResMessage}
	}
	return r.session, nil
}

// refreshTokens 用刷新令牌换新的访问令牌和刷新令牌。
func (d *Cloud189) refreshTokens(ctx context.Context, refresh string) (access, newRefresh string, err error) {
	form := url.Values{"clientId": {appID}, "refreshToken": {refresh}, "grantType": {"refresh_token"}, "format": {"json"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.auth+"/api/oauth2/refreshToken.do", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json;charset=UTF-8")
	_, _, b, err := cnbase.Do(d.http, req)
	if err != nil {
		return "", "", err
	}
	var r struct {
		AccessToken  string     `json:"accessToken"`
		RefreshToken string     `json:"refreshToken"`
		Result       cnbase.Num `json:"result"`
		Msg          string     `json:"msg"`
	}
	_ = json.Unmarshal(b, &r)
	if r.Result != 0 || r.AccessToken == "" {
		return "", "", fmt.Errorf("刷新令牌失败：%w", &cnbase.APIError{Code: strconv.Itoa(int(r.Result)), Msg: r.Msg})
	}
	if r.RefreshToken == "" {
		r.RefreshToken = refresh
	}
	return r.AccessToken, r.RefreshToken, nil
}

// loginParams 是登录页给出的一组参数。
type loginParams struct {
	lt, reqID, paramID, referer, captchaToken string
}

// userFinger 是登录时上报的设备指纹。由账号推出，同一账号每次都一样，避免被当成陌生设备。
func userFinger(user string) string {
	sum := md5.Sum([]byte("lumibox:" + user))
	return strconv.FormatUint(binary.BigEndian.Uint64(sum[:8])%9_000_000_000+1_000_000_000, 10)
}

// loginByPassword 用账号密码登录，返回会话。
func (d *Cloud189) loginByPassword(ctx context.Context) (session, error) {
	jar, _ := cookiejar.New(nil)
	c := *d.http
	c.Jar = jar
	lp, err := d.loginPage(ctx, &c)
	if err != nil {
		return session{}, err
	}
	hdr := func(req *http.Request) {
		req.Header.Set("REQID", lp.reqID)
		req.Header.Set("lt", lp.lt)
		req.Header.Set("user-finger", userFinger(d.cfg.Username))
		req.Header.Set("Referer", lp.referer)
		req.Header.Set("Accept", "application/json;charset=UTF-8")
	}
	post := func(uri string, form url.Values) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.auth+uri, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		hdr(req)
		_, _, b, err := cnbase.Do(&c, req)
		return b, err
	}
	if lp.paramID == "" {
		b, err := post("/api/logbox/oauth2/appConf.do", url.Values{"version": {"2.0"}, "appKey": {appID}})
		if err != nil {
			return session{}, err
		}
		var r struct {
			Data struct {
				ParamID string `json:"paramId"`
			} `json:"data"`
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(b, &r)
		if r.Data.ParamID == "" {
			return session{}, fmt.Errorf("读取登录参数失败：%w", &cnbase.APIError{Code: "appConf", Msg: r.Msg})
		}
		lp.paramID = r.Data.ParamID
	}
	b, err := post("/api/logbox/config/encryptConf.do", url.Values{"appId": {appID}})
	if err != nil {
		return session{}, err
	}
	var ec struct {
		Data struct {
			Pre    string `json:"pre"`
			PubKey string `json:"pubKey"`
		} `json:"data"`
	}
	_ = json.Unmarshal(b, &ec)
	pub, err := parsePubKey(ec.Data.PubKey)
	if err != nil {
		return session{}, err
	}
	encUser, err := rsaEncrypt(pub, ec.Data.Pre, d.cfg.Username)
	if err != nil {
		return session{}, err
	}
	encPass, err := rsaEncrypt(pub, ec.Data.Pre, d.cfg.Password)
	if err != nil {
		return session{}, err
	}
	b, err = post("/api/logbox/oauth2/needcaptcha.do", url.Values{"appKey": {appID}, "accountType": {accountType}, "userName": {encUser}})
	if err != nil {
		return session{}, err
	}
	if strings.TrimSpace(string(b)) != "0" {
		return session{}, errors.New("天翼账号要求输入图形验证码，暂时无法自动登录；请先在官方网页或客户端登录一次再试，或者改填刷新令牌")
	}
	b, err = post("/api/logbox/oauth2/loginSubmit.do", url.Values{
		"version": {"v2.0"}, "apToken": {""}, "appKey": {appID}, "pageKey": {"normal"}, "accountType": {accountType},
		"userName": {encUser}, "password": {encPass}, "epd": {encPass}, "validateCode": {""}, "captchaToken": {lp.captchaToken},
		"returnUrl": {returnURL}, "dynamicCheck": {"FALSE"}, "clientType": {clientType}, "cb_SaveName": {"1"},
		"isOauth2": {"false"}, "state": {""}, "paramId": {lp.paramID},
	})
	if err != nil {
		return session{}, err
	}
	var lr struct {
		Result cnbase.Num `json:"result"`
		Msg    string     `json:"msg"`
		ToURL  string     `json:"toUrl"`
	}
	_ = json.Unmarshal(b, &lr)
	if lr.Result == -133 {
		return session{}, errors.New("天翼账号要求短信验证这台设备，暂时无法自动登录；请改填刷新令牌")
	}
	if lr.ToURL == "" {
		return session{}, fmt.Errorf("登录失败：%w", &cnbase.APIError{Code: strconv.Itoa(int(lr.Result)), Msg: lr.Msg})
	}
	q := clientSuffix()
	q.Set("redirectURL", lr.ToURL)
	q.Set("returnType", "JSON")
	return d.getSession(ctx, http.MethodPost, q)
}

// loginPage 打开统一登录页，取出 lt、reqId（以及老页面里的 paramId、captchaToken）。
func (d *Cloud189) loginPage(ctx context.Context, c *http.Client) (loginParams, error) {
	q := url.Values{"appId": {appID}, "clientType": {clientType}, "returnURL": {returnURL}, "timeStamp": {strconv.FormatInt(time.Now().UnixMilli(), 10)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.web+"/api/portal/unifyLoginForPC.action?"+q.Encode(), nil)
	if err != nil {
		return loginParams{}, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return loginParams{}, cnbase.NetErr(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	final := resp.Request.URL
	if lt, rid := final.Query().Get("lt"), final.Query().Get("reqId"); lt != "" && rid != "" {
		// 新版登录页把参数放在跳转地址上，paramId 另外问 appConf.do。
		return loginParams{lt: lt, reqID: rid, referer: final.String()}, nil
	}
	// 老版登录页把参数写在页内变量里。
	find := func(expr string) string {
		if m := regexp.MustCompile(expr).FindSubmatch(body); len(m) == 2 {
			return string(m[1])
		}
		return ""
	}
	lp := loginParams{lt: find(`lt = "(.+?)"`), reqID: find(`reqId = "(.+?)"`), paramID: find(`paramId = "(.+?)"`), captchaToken: find(`'captchaToken' value='(.+?)'`)}
	if lp.lt == "" || lp.reqID == "" || lp.paramID == "" {
		return loginParams{}, errors.New("打不开天翼账号的登录页")
	}
	lp.referer = d.auth + "/api/logbox/separate/web/index.html?appId=" + appID + "&lt=" + url.QueryEscape(lp.lt) + "&reqId=" + url.QueryEscape(lp.reqID)
	return lp, nil
}

func parsePubKey(b64 string) (*rsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, errors.New("天翼账号返回的加密公钥不对")
	}
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errors.New("天翼账号返回的加密公钥不对")
	}
	pub, ok := k.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("天翼账号返回的加密公钥不对")
	}
	return pub, nil
}

// rsaEncrypt 按官方网页的做法加密：前缀 + 大写十六进制的 RSA（PKCS#1 v1.5）密文。
func rsaEncrypt(pub *rsa.PublicKey, prefix, s string) (string, error) {
	out, err := rsa.EncryptPKCS1v15(rand.Reader, pub, []byte(s))
	if err != nil {
		return "", err
	}
	return prefix + strings.ToUpper(hex.EncodeToString(out)), nil
}

// aesECB 用 AES-ECB（PKCS#7 填充）加密，返回大写十六进制。上传接口的参数要这样加密。
func aesECB(data, key string) (string, error) {
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return "", err
	}
	bs := block.BlockSize()
	pad := bs - len(data)%bs
	src := append([]byte(data), bytes.Repeat([]byte{byte(pad)}, pad)...)
	dst := make([]byte, len(src))
	for i := 0; i < len(src); i += bs {
		block.Encrypt(dst[i:i+bs], src[i:i+bs])
	}
	return strings.ToUpper(hex.EncodeToString(dst)), nil
}

// reqID 生成随机的请求 ID（UUID v4 格式）。
func reqID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// renew 取得新的会话。used 是调用方刚才用过的 sessionKey：别的请求已经换过了就不再换。
// 依次尝试访问令牌、刷新令牌、账号密码；令牌有变化时写回凭据库。
func (d *Cloud189) renew(ctx context.Context, used string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sess.SessionKey != "" && d.sess.SessionKey != used {
		return nil
	}
	// 不跟随调用方取消：刷新令牌一旦换新，旧的就作废了，必须把新令牌收下并保存。
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	var errs []error
	if d.cfg.AccessToken != "" {
		s, err := d.sessionByAccess(rctx, d.cfg.AccessToken)
		if err == nil {
			s.AccessToken, s.RefreshToken = d.cfg.AccessToken, d.cfg.RefreshToken
			d.sess = s
			return nil
		}
		errs = append(errs, err)
	}
	if d.cfg.RefreshToken != "" {
		access, refresh, err := d.refreshTokens(rctx, d.cfg.RefreshToken)
		if err == nil {
			d.saveTokens(access, refresh)
			s, err := d.sessionByAccess(rctx, access)
			if err == nil {
				s.AccessToken, s.RefreshToken = access, refresh
				d.sess = s
				return nil
			}
		}
		errs = append(errs, err)
	}
	if d.cfg.Username != "" && d.cfg.Password != "" {
		s, err := d.loginByPassword(rctx)
		if err == nil {
			d.sess = s
			d.env.Logger().Info("天翼云盘已用账号密码重新登录")
			d.saveTokens(s.AccessToken, s.RefreshToken)
			return nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return errors.New("请填写账号和密码，或者刷新令牌")
	}
	return fmt.Errorf("天翼云盘登录失败：%w", errors.Join(errs...))
}

// saveTokens 记下并写回新的令牌（调用方持有 d.mu）。
func (d *Cloud189) saveTokens(access, refresh string) {
	if refresh != "" && refresh != d.cfg.RefreshToken {
		d.cfg.RefreshToken = refresh
		if err := cnbase.SaveSecret(d.env, "refresh_token", refresh); err != nil {
			d.env.Logger().Error("刷新令牌没有保存", "err", err)
		}
	}
	if access != "" && access != d.cfg.AccessToken {
		d.cfg.AccessToken = access
		if err := cnbase.SaveSecret(d.env, "access_token", access); err != nil {
			d.env.Logger().Warn("访问令牌没有保存，下次启动会重新获取", "err", err)
		}
	}
}
