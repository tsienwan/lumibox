package notify

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func dec(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64url.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 8291 附录 A 的例子：同样的密钥和盐，加密出来要一字不差。
func TestPushVector(t *testing.T) {
	local, err := ecdh.P256().NewPrivateKey(dec(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := encryptPush([]byte("When I grow up, I want to be a watermelon"),
		dec(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		dec(t, "BTBZMqHH6r4Tts7J_aSIgg"), dec(t, "DGv6ra1nlYgDCS1FRnbzlw"), local)
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := b64url.EncodeToString(out); got != want {
		t.Fatalf("和 RFC 的结果不一样：\n%s\n%s", got, want)
	}
}

// pushService 顶替推送服务：发往它们的请求都到这里来。
type pushService struct {
	status atomic.Int32
	got    chan pushed
}

type pushed struct {
	*http.Request
	body []byte
}

func (p *pushService) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	// 先定下回什么再交出去：测试一收到就可能去改状态，那是给下一条用的。
	code := int(p.status.Load())
	p.got <- pushed{r, b}
	return &http.Response{StatusCode: code, Body: http.NoBody, Request: r}, nil
}

// next 等推送服务收到下一条；一直没有就算失败，不要卡到整个测试超时。
func (p *pushService) next(t *testing.T) pushed {
	t.Helper()
	select {
	case r := <-p.got:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("推送服务一直没有收到内容")
		return pushed{}
	}
}

func fakePush(n *Notifier) *pushService {
	p := &pushService{got: make(chan pushed, 10)}
	p.status.Store(201)
	n.push = &http.Client{Transport: p}
	return p
}

// device 是一台打开了推送的设备。
func device(endpoint string) (*ecdh.PrivateKey, []byte, map[string]string) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	return ua, auth, map[string]string{"device": "手机", "endpoint": endpoint, "p256dh": b64url.EncodeToString(ua.PublicKey().Bytes()), "auth": b64url.EncodeToString(auth)}
}

// 走一遍：打开推送 → 存下来 → 推送服务收到加密的内容，浏览器那边解得开、签名对得上；失效了就停用。
func TestWebPush(t *testing.T) {
	n, _, log := newTest(t)
	srv := fakePush(n)
	key, err := n.PushKey()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := n.PushKey(); again != key {
		t.Fatal("签名密钥应该只生成一次")
	}
	const endpoint = "https://fcm.googleapis.com/fcm/send/SECRETTOKEN"
	ua, auth, cfg := device(endpoint)
	name := pushName(endpoint)
	if err := n.Save(name, true, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(n.Views())
	if !strings.Contains(string(raw), `"host":"fcm.googleapis.com"`) || strings.Contains(string(raw), "SECRETTOKEN") || strings.Contains(string(raw), cfg["auth"]) {
		t.Fatalf("只应该看到推送服务的主机名：%s", raw)
	}
	n.Send(Storage, "", 0, "/@admin/storages", "存储连不上", "{list}", "list", strings.Repeat("很长", 4000))
	r := srv.next(t)
	if r.URL.String() != endpoint || r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("Urgency") != "high" || r.Header.Get("TTL") == "" || len(r.body) > 4096 {
		t.Fatalf("请求不对：%v，长度 %d", r.Header, len(r.body))
	}
	// 浏览器那边解密。
	salt, pub, sealed := r.body[:16], r.body[21:21+65], r.body[21+65:]
	remote, _ := ecdh.P256().NewPublicKey(pub)
	shared, _ := ua.ECDH(remote)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(pub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		t.Fatal(err)
	}
	var p pushPayload
	if err := json.Unmarshal(plain[:len(plain)-1], &p); err != nil || p.Title != "存储连不上" || p.Link != "/@admin/storages" || !strings.HasSuffix(p.Body, "…") {
		t.Fatalf("内容不对：%v %.200v", err, p)
	}
	// VAPID 签名用页面拿到的那把公钥核对。
	jwt, k, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
	parts := strings.Split(jwt, ".")
	pk, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), dec(t, k))
	if err != nil || k != key || len(parts) != 3 {
		t.Fatalf("签名密钥和页面拿到的不是同一把：%v", err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig := dec(t, parts[2])
	if !ecdsa.Verify(pk, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("VAPID 签名不对")
	}
	if claims := string(dec(t, parts[1])); !strings.Contains(claims, `"aud":"https://fcm.googleapis.com"`) || strings.Contains(claims, "files.example.com") {
		t.Fatalf("凭证里应该是推送服务的地址，不能有站点的域名：%s", claims)
	}

	// 推送服务说失效了：停用，不再发，也不重试。
	srv.status.Store(410)
	n.Send(Storage, "", 0, "/", "存储连不上", "")
	srv.next(t)
	for range 200 {
		if !n.Views()[name].Enabled {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v := n.Views()[name]; v.Enabled || v.Config["gone"] != "1" || v.Config["device"] != "手机" || n.Wants(Storage) {
		t.Fatalf("失效的应该停用：%+v", v)
	}
	if len(srv.got) != 0 || strings.Contains(log.String(), "SECRETTOKEN") {
		t.Fatalf("不该重试，日志里也不该有地址：%s", log)
	}
	// 在那台设备上重新打开：又能用了。
	srv.status.Store(201)
	if err := n.Save(name, true, cfg); err != nil || n.Views()[name].Config["gone"] != "" {
		t.Fatalf("重新打开：%v", err)
	}
	if err := n.Test(context.Background(), name, map[string]string{"device": "手机"}); err != nil {
		t.Fatal(err)
	}
	if err := n.Remove(name); err != nil || n.secrets.Has(secretName(name, "endpoint")) {
		t.Fatalf("移除：%v", err)
	}
}

func TestPushEndpoints(t *testing.T) {
	n, _, _ := newTest(t)
	for u, ok := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/abcdefgh:APA91b":           true,
		"https://web.push.apple.com/QGrPoUzx3abcdefgh":                  true,
		"https://updates.push.services.mozilla.com/wpush/v2/gAAAAABk":   true,
		"https://wns2-par02p.notify.windows.com/w/?token=BQYAAAabcdefg": true,
		"http://fcm.googleapis.com/fcm/send/abcdefgh":                   false,
		"https://fcm.googleapis.com.example.com/fcm/send/abcdefgh":      false,
		"https://evilpush.apple.com/abcdefghijk":                        false,
		"https://192.0.2.1/fcm/send/abcdefgh":                           false,
		"https://fcm.googleapis.com@192.0.2.1/abcdefgh":                 false,
	} {
		_, _, cfg := device(u)
		if err := n.Save(pushName(u), true, cfg); (err == nil) != ok {
			t.Errorf("%s：应为 %v，得到 %v", u, ok, err)
		}
	}
	const u = "https://web.push.apple.com/abcdefghijk"
	_, _, cfg := device(u)
	if err := n.Save("push-0123456789abcdef", true, cfg); err == nil {
		t.Error("名字和地址对不上应该拒绝")
	}
	cfg["p256dh"] = "AAAA"
	if err := n.Save(pushName(u), true, cfg); err == nil {
		t.Error("密钥不对应该拒绝")
	}
	for i := range 30 {
		u := fmt.Sprintf("https://web.push.apple.com/device-%08d", i)
		_, _, cfg := device(u)
		if err := n.Save(pushName(u), true, cfg); (err == nil) != (i < maxDevices-4) {
			t.Errorf("第 %d 台：%v", i+5, err)
		}
	}
}
