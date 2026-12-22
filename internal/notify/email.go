package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

// tlsConfig 只在测试里换成信任测试证书的。
var tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}

func sendEmail(ctx context.Context, c map[string]string, m Message) error {
	from, err := mail.ParseAddress(c["from"])
	if err != nil {
		return err
	}
	to, err := mail.ParseAddressList(c["to"])
	if err != nil {
		return err
	}
	tc := tlsConfig.Clone()
	tc.ServerName = c["host"]
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(c["host"], c["port"]))
	if err != nil {
		return fmt.Errorf("连不上邮件服务器：%w", err)
	}
	defer conn.Close()
	if d, ok := ctx.Deadline(); ok {
		conn.SetDeadline(d)
	}
	if c["security"] == "tls" {
		conn = tls.Client(conn, tc)
	}
	s, err := smtp.NewClient(conn, c["host"])
	if err != nil {
		return fmt.Errorf("邮件服务器没有正常应答：%w", err)
	}
	defer s.Close()
	if c["security"] == "starttls" {
		if err := s.StartTLS(tc); err != nil {
			return fmt.Errorf("STARTTLS 失败：%w", err)
		}
	}
	if c["user"] != "" {
		if err := login(s, c); err != nil {
			return fmt.Errorf("登录邮件服务器失败：%w", err)
		}
	}
	if err := s.Mail(from.Address); err != nil {
		return err
	}
	for _, a := range to {
		if err := s.Rcpt(a.Address); err != nil {
			return fmt.Errorf("邮件服务器不接受收件人：%w", err)
		}
	}
	w, err := s.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(mimeText(from, to, m)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	s.Quit()
	return nil
}

// login 按服务器支持的方式登录：优先 PLAIN，只支持 LOGIN 的（例如 Outlook）用 LOGIN。
func login(s *smtp.Client, c map[string]string) error {
	_, mechs := s.Extension("AUTH")
	if strings.Contains(mechs, "PLAIN") || !strings.Contains(mechs, "LOGIN") {
		return s.Auth(smtp.PlainAuth("", c["user"], c["password"], c["host"]))
	}
	return s.Auth(&loginAuth{c["user"], c["password"]})
}

type loginAuth struct{ user, pass string }

func (a *loginAuth) Start(si *smtp.ServerInfo) (string, []byte, error) {
	if !si.TLS && !loopback(si.Name) {
		return "", nil, errors.New("连接没有加密，不发送密码")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(prompt []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.Contains(strings.ToLower(string(prompt)), "user") {
		return []byte(a.user), nil
	}
	return []byte(a.pass), nil
}

// mimeText 写出一封纯文本邮件，正文用 base64，中文和长行都不会被改坏。
func mimeText(from *mail.Address, to []*mail.Address, m Message) []byte {
	var b bytes.Buffer
	names := make([]string, len(to))
	for i, a := range to {
		names[i] = a.String()
	}
	subject := m.Title
	if m.Site != "" {
		subject = "[" + m.Site + "] " + subject
	}
	head := func(k, v string) {
		b.WriteString(k + ": " + strings.NewReplacer("\r", " ", "\n", " ").Replace(v) + "\r\n")
	}
	head("From", from.String())
	head("To", strings.Join(names, ", "))
	head("Subject", mime.BEncoding.Encode("utf-8", subject))
	head("Date", m.Time.Format(time.RFC1123Z))
	head("MIME-Version", "1.0")
	head("Content-Type", "text/plain; charset=utf-8")
	head("Content-Transfer-Encoding", "base64")
	b.WriteString("\r\n")
	text := m.Text
	if m.Link != "" {
		text += "\n\n" + m.Link
	}
	enc := base64.StdEncoding.EncodeToString([]byte(text + "\n"))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.Bytes()
}
