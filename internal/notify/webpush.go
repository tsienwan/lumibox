package notify

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 手机和电脑的推送（Web Push）：一个渠道就是一台设备上的一个浏览器，名字是 push- 加上推送地址的指纹。
//
// 浏览器打开推送时，从它自己厂商的推送服务（谷歌、苹果、Mozilla、微软）那里得到一个地址和一对密钥交给我们；
// 我们用这对密钥把内容加密（RFC 8291）再发到那个地址，推送服务只能转发，看不到内容。
// 服务器自己的身份是一对签名密钥（VAPID，RFC 8292），第一次用到时生成，存在凭据库里。

const (
	pushPrefix  = "push-"
	vapidSecret = "notify/vapid"
	// vapidContact 是推送服务要求带上的联系地址。用项目主页，不把这个站点的域名告诉推送服务。
	vapidContact = "https://github.com/tsienwan/lumibox"
	pushTTL      = 24 * time.Hour
	pushMaxBody  = 3000 // 明文的上限：各家推送服务只保证收 4 KB
	maxDevices   = 20
)

// 只认各家浏览器的推送服务，不能随便填一个地址，免得推送被拿来让服务器去访问内网。
var pushEndpointRe = regexp.MustCompile(`^https://(fcm\.googleapis\.com|updates\.push\.services\.mozilla\.com|(?:[a-z0-9-]+\.)*push\.apple\.com|(?:[a-z0-9-]+\.)*notify\.windows\.com)/[!-~]{8,900}$`)

var pushNameRe = regexp.MustCompile(`^push-[0-9a-f]{16}$`)

var b64url = base64.RawURLEncoding

// errPushGone：浏览器关了通知、清了网站数据或者卸载了，这个地址永远不会再有用。
var errPushGone = errors.New("这台设备的推送已经失效（关了通知权限或清了网站数据），在那台设备上重新开启一次")

// IsPush 报告渠道是不是一台设备的推送。
func IsPush(name string) bool { return pushNameRe.MatchString(name) }

func pushName(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return pushPrefix + hex.EncodeToString(sum[:8])
}

func pushKeys(c map[string]string) (pub, auth []byte, err error) {
	pub, err1 := b64url.DecodeString(strings.TrimRight(c["p256dh"], "="))
	auth, err2 := b64url.DecodeString(strings.TrimRight(c["auth"], "="))
	if err1 == nil && err2 == nil && len(auth) == 16 {
		if _, err := ecdh.P256().NewPublicKey(pub); err == nil {
			return pub, auth, nil
		}
	}
	return nil, nil, errors.New("浏览器给的推送密钥不对")
}

func checkPush(c map[string]string) error {
	if !pushEndpointRe.MatchString(c["endpoint"]) {
		return errors.New("不认识这个浏览器的推送服务")
	}
	if len([]rune(c["device"])) > 60 {
		return errors.New("名字太长")
	}
	_, _, err := pushKeys(c)
	return err
}

// vapidKey 取出服务器的签名密钥，没有就生成一对。
func (n *Notifier) vapidKey() (*ecdsa.PrivateKey, error) {
	n.vapidMu.Lock()
	defer n.vapidMu.Unlock()
	if n.secrets.Has(vapidSecret) {
		raw, err := n.secrets.Get(vapidSecret)
		if err != nil {
			return nil, err
		}
		k, err := x509.ParseECPrivateKey(raw)
		if err != nil {
			return nil, errors.New("推送用的签名密钥已损坏")
		}
		return k, nil
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return k, n.secrets.Put(vapidSecret, raw)
}

// PushKey 返回浏览器打开推送时要的公钥。
func (n *Notifier) PushKey() (string, error) {
	k, err := n.vapidKey()
	if err != nil {
		return "", err
	}
	pub, err := k.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return b64url.EncodeToString(pub), nil
}

// vapidHeader 签一个 12 小时有效、只对这个推送服务有效的凭证。
func vapidHeader(k *ecdsa.PrivateKey, endpoint string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": vapidContact})
	body := b64url.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64url.EncodeToString(claims)
	sum := sha256.Sum256([]byte(body))
	r, s, err := ecdsa.Sign(rand.Reader, k, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	pub, err := k.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return "vapid t=" + body + "." + b64url.EncodeToString(sig) + ", k=" + b64url.EncodeToString(pub), nil
}

// encryptPush 按 RFC 8291 加密：只有收通知的那个浏览器解得开。local 和 salt 每条通知都重新生成。
func encryptPush(plain, uaPub, auth, salt []byte, local *ecdh.PrivateKey) ([]byte, error) {
	remote, err := ecdh.P256().NewPublicKey(uaPub)
	if err != nil {
		return nil, err
	}
	shared, err := local.ECDH(remote)
	if err != nil {
		return nil, err
	}
	localPub := local.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(uaPub)+string(localPub), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(out, byte(len(localPub)))
	out = append(out, localPub...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plain...), 2), nil), nil
}

// pushPayload 是送到浏览器里的内容，由 web/public/sw.js 显示。
type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Link  string `json:"link"` // 站内的路径，点开就去那一页
	Icon  string `json:"icon"`
	Tag   string `json:"tag"` // 同一个标签的通知，新的替换旧的
}

func (n *Notifier) pushMessage(m Message) []byte {
	p := pushPayload{Title: m.Title, Body: m.Text, Link: m.path, Icon: "/apple-touch-icon.png", Tag: m.Event + strconv.FormatInt(m.Time.UnixNano(), 36)}
	if v := n.set.LogoVersion(); v > 0 {
		p.Icon = "/api/v1/site/logo?v=" + strconv.FormatInt(v, 36)
	}
	if m.Event == "test" {
		p.Tag = "test"
	}
	raw, _ := json.Marshal(p)
	for r := []rune(m.Text); len(raw) > pushMaxBody && len(r) > 0; raw, _ = json.Marshal(p) {
		r = r[:len(r)*3/4]
		p.Body = string(r) + "…"
	}
	return raw
}

func (n *Notifier) sendPush(ctx context.Context, c map[string]string, m Message) error {
	key, err := n.vapidKey()
	if err != nil {
		return err
	}
	uaPub, auth, err := pushKeys(c)
	if err != nil {
		return err
	}
	local, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	body, err := encryptPush(n.pushMessage(m), uaPub, auth, salt, local)
	if err != nil {
		return err
	}
	cred, err := vapidHeader(key, c["endpoint"], time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c["endpoint"], bytes.NewReader(body))
	if err != nil {
		return errors.New("不认识这个浏览器的推送服务")
	}
	req.Header.Set("Authorization", cred)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(pushTTL/time.Second)))
	req.Header.Set("Urgency", map[bool]string{true: "normal", false: "high"}[m.Event == Offline || m.Event == Receive])
	resp, err := n.push.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 2:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return errPushGone
	}
	return fmt.Errorf("推送服务返回 %d", resp.StatusCode)
}

// dropped 停用一台推送已经失效的设备，留着让人看得到是哪一台。
func (n *Notifier) dropped(name string) {
	c, ok := n.set.Notify().Channels[name]
	if !ok {
		return
	}
	c.Enabled, c.Config = false, map[string]string{"device": c.Config["device"], "gone": "1"}
	if err := n.set.SetNotifyChannel(name, &c); err != nil {
		n.log.Warn("没有停用失效的推送", "channel", name, "err", err)
	}
}
