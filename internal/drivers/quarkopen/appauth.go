package quarkopen

// 用夸克 App 授权：和夸克官方网盘 Skill 一样，用公共应用（应用 ID 和签名密钥由用户自己填写，仓库里不带）
// 向夸克要一个授权页，用户在夸克 App 或网页里点同意，服务器拿到授权码换成令牌。之后令牌由设备 ID
// 绑定，过期前用 /agent/v1/oauth/access_token/rotate 轮换。整个过程只在服务器和夸克官方接口之间进行，
// 令牌不经过浏览器。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

const (
	authPagePath   = "/agent/v1/get_authorize_page_url"
	authPollPath   = "/agent/v1/oauth/get_aac_by_pagecode"
	authCodePath   = "/agent/v1/oauth/agent_auth_code"
	rotatePath     = "/agent/v1/oauth/access_token/rotate"
	authScope      = "clouddrive.base clouddrive.netdisk"
	authDeviceName = "Lumibox"
	authAgentID    = "lumibox"
)

// appAuth 实现 driver.Authorizer。
type appAuth struct{ api string }

func (a appAuth) base() string {
	if a.api != "" {
		return a.api
	}
	return defaultAPI
}

// agentCall 发出一次签名的授权类请求，返回 data 部分。
func agentCall(ctx context.Context, c *http.Client, api, appID, signKey, method, uri string, q url.Values, body any, out any) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("req_id", reqID())
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, api+uri+"?"+q.Encode(), rd)
	if err != nil {
		return err
	}
	tm := strconv.FormatInt(time.Now().UnixMilli(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("x-pan-client-id", appID)
	req.Header.Set("x-pan-tm", tm)
	req.Header.Set("x-pan-token", signWith(signKey, method, uri, tm))
	status, _, b, err := cnbase.Do(c, req)
	if err != nil {
		return err
	}
	var r baseResp
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("夸克的响应格式不对（%d）", status)
	}
	if status >= 400 || r.Errno != 0 || (r.Status != 0 && r.Status != 200) || len(r.Data) == 0 || string(r.Data) == "null" {
		msg := r.ErrorInfo
		if msg == "" {
			msg = "状态 " + strconv.Itoa(status)
		}
		return fmt.Errorf("夸克拒绝了请求：%s", msg)
	}
	return json.Unmarshal(r.Data, out)
}

func authKeys(cfg map[string]string) (string, string, error) {
	id, key := strings.TrimSpace(cfg["app_id"]), cfg["sign_key"]
	if id == "" || key == "" {
		return "", "", errors.New("请先填写应用 ID 和签名密钥")
	}
	return id, key, nil
}

// AuthBegin 向夸克要一个授权页地址；state 是轮询用的页面码。
func (a appAuth) AuthBegin(ctx context.Context, c *http.Client, cfg map[string]string) (string, string, error) {
	id, key, err := authKeys(cfg)
	if err != nil {
		return "", "", err
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	client := "lumibox-" + hex.EncodeToString(b[:])
	var got struct {
		URL      string `json:"authorize_page_url"`
		PageCode string `json:"page_code"`
		DeviceID string `json:"device_id"`
	}
	err = agentCall(ctx, c, a.base(), id, key, http.MethodPost, authPagePath, nil, map[string]string{
		"client_device_id": client, "device_name": authDeviceName, "agent_id": authAgentID, "client_id": id,
		"work_dir": "/", "is_cloud_agent": "true", "is_unsure_agent": "true",
	}, &got)
	if err != nil {
		return "", "", err
	}
	if got.URL == "" || got.PageCode == "" {
		return "", "", errors.New("夸克没有返回授权页地址")
	}
	u, err := url.Parse(got.URL)
	if err != nil || (u.Scheme != "https" && a.api == "") {
		return "", "", errors.New("夸克返回的授权页地址不对")
	}
	q := u.Query()
	q.Set("client_id", id)
	q.Set("scope", authScope)
	q.Set("redirect_uri", "")
	if got.DeviceID != "" && q.Get("device_id") == "" {
		q.Set("device_id", got.DeviceID)
	}
	for k, v := range map[string]string{"client_device_id": client, "device_name": authDeviceName, "agent_id": authAgentID} {
		if q.Get(k) == "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), got.PageCode, nil
}

// AuthPoll 查询授权结果。用户同意后用授权码换取令牌，返回要写进配置的字段。
func (a appAuth) AuthPoll(ctx context.Context, c *http.Client, cfg map[string]string, state string) (map[string]string, bool, error) {
	id, key, err := authKeys(cfg)
	if err != nil {
		return nil, false, err
	}
	var page struct {
		Status string `json:"status"`
		Code   string `json:"agent_auth_code"`
	}
	if err := agentCall(ctx, c, a.base(), id, key, http.MethodGet, authPollPath, url.Values{"page_code": {state}}, nil, &page); err != nil {
		return nil, false, err
	}
	if page.Status != "success" || page.Code == "" {
		return nil, false, nil
	}
	var tok struct {
		Status       string `json:"status"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		DeviceID     string `json:"device_id"`
	}
	if err := agentCall(ctx, c, a.base(), id, key, http.MethodGet, authCodePath, url.Values{"agent_auth_code": {page.Code}}, nil, &tok); err != nil {
		return nil, false, err
	}
	if tok.Status == "expired" {
		return nil, false, errors.New("授权码已过期，请重新授权")
	}
	if tok.AccessToken == "" || tok.RefreshToken == "" || tok.DeviceID == "" {
		return nil, false, errors.New("夸克没有返回令牌，请重新授权")
	}
	return map[string]string{"access_token": tok.AccessToken, "refresh_token": tok.RefreshToken, "device_id": tok.DeviceID}, true, nil
}
