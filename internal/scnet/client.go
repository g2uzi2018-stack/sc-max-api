package scnet

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// 与桌面客户端 4.5.1 对齐的默认指纹（2026-12-31 app.asar 实测）。
//
// 4.5.1（app.asar）里模型面 OpenAI SDK（Stainless 7.59.0）的 defaultHeaders 由
// pi/<agentVersion> (<process.platform>; node/<process.version>; <process.arch>)
// 组成；agentVersion 运行值为 0.0.0，平台面 axios 版本仍为 axios/1.20.0。
const (
	officialClientVersion    = "4.5.1"
	officialAgentVersion     = "0.0.0"
	officialNodeVersion      = "v24.21.0"
	officialStainlessVersion = "7.59.0"
	// officialLLMTimeoutSec 是 agent runtime 默认 httpIdleTimeoutMs=300000
	// 换算出的 X-Stainless-Timeout（秒）。
	officialLLMTimeoutSec = "300"
	// officialAxiosVersion 是 4.5.1 捆绑的 axios 版本（UA 形如 axios/1.20.0）。
	officialAxiosVersion = "axios/1.20.0"
)

// Client 是 SCNet 上游客户端（协议层，可安全并发复用）。
type Client struct {
	WebOrigin string
	APIOrigin string
	// HTTP 是模型面（api.scnet.cn）客户端：保持 keep-alive，便于流式复用。
	HTTP *http.Client
	// PlatformHTTP 是平台面（/ac、/acx）客户端：对齐桌面端 axios 的
	// keepAlive=false + 60s 超时 + HTTP/1.1，连接用完即关。
	PlatformHTTP *http.Client
	// UserAgent 是平台面（/ac、/acx）的 UA。桌面端走 axios（默认 UA），
	// 因此这里默认仿照 axios/1.20.0（客户端 4.2.1 捆绑版本）。
	UserAgent string
	// LLMUserAgent 是模型面（api.scnet.cn）的 UA。桌面端 agent runtime
	// 会把它作为 OpenAI 兼容 SDK 的 defaultHeaders 传入，形如
	// `pi/0.0.0 (win32; node/v24.21.0; x64)`。
	LLMUserAgent string
	// AnonID 是登录表单里的 sensors_anon_id（桌面端 Sensors SDK 的匿名 ID）。
	AnonID  string
	Version string
	Source  string

	mu              sync.Mutex
	clients         map[string]*http.Client // 按代理串复用模型面 Transport
	platformClients map[string]*http.Client // 按代理串复用平台面 Transport
}

// NewClient 构造默认客户端（遵循环境代理）。
func NewClient() *Client {
	return NewClientWithProxy("")
}

// NewClientWithProxy 构造走指定代理的客户端。
func NewClientWithProxy(proxyRaw string) *Client {
	return &Client{
		WebOrigin:       strings.TrimRight(EnvOr("SCNET2API_WEB_ORIGIN", WebOrigin), "/"),
		APIOrigin:       strings.TrimRight(EnvOr("SCNET2API_API_ORIGIN", APIOrigin), "/"),
		HTTP:            newHTTPClient(proxyRaw),
		PlatformHTTP:    newPlatformHTTPClient(proxyRaw),
		UserAgent:       EnvOr("SCNET2API_USER_AGENT", officialAxiosVersion),
		LLMUserAgent:    EnvOr("SCNET2API_LLM_USER_AGENT", DefaultLLMUserAgent()),
		AnonID:          EnvOr("SCNET2API_SENSORS_ANON_ID", newAnonID()),
		Version:         EnvOr("SCNET2API_CLIENT_VERSION", officialClientVersion),
		Source:          "Electron",
		clients:         map[string]*http.Client{},
		platformClients: map[string]*http.Client{},
	}
}

// DefaultLLMUserAgent 返回模型面的默认 UA，与 4.2.1 agent runtime 的
// OpenAI SDK defaultHeaders 同构：
//
//	pi/<agent> (<platform>; node/<node>; <arch>)
//
// Node 的 platform/arch 命名与 Go 不同（windows→win32、amd64→x64），
// 这里做一次归一化。版本均可用环境变量覆盖。
func DefaultLLMUserAgent() string {
	agent := EnvOr("SCNET2API_LLM_AGENT_VERSION", officialAgentVersion)
	node := EnvOr("SCNET2API_LLM_NODE_VERSION", officialNodeVersion)
	return fmt.Sprintf("pi/%s (%s; node/%s; %s)", agent, nodePlatform(), node, nodeArch())
}

func nodePlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "win32"
	case "darwin":
		return "darwin"
	case "linux":
		return "linux"
	default:
		return runtime.GOOS
	}
}

func nodeArch() string {
	arch := runtime.GOARCH
	// 网关可能是 32 位构建，但官方客户端是 64 位；UA 应反映操作系统架构。
	if runtime.GOOS == "windows" && arch == "386" &&
		(strings.Contains(strings.ToLower(os.Getenv("PROCESSOR_ARCHITEW6432")), "64") ||
			strings.Contains(strings.ToLower(os.Getenv("PROCESSOR_ARCHITECTURE")), "64")) {
		arch = "amd64"
	}
	switch arch {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	case "arm64":
		return "arm64"
	case "arm":
		return "arm"
	default:
		return runtime.GOARCH
	}
}

// newAnonID 生成一个 UUIDv4，作为 sensors_anon_id。
//
// 桌面端会把这个 ID 持久化在本地，登录时随表单提交；这里每个进程生成一次，
// 也可用 SCNET2API_SENSORS_ANON_ID 固定。
func newAnonID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ForProxy 返回使用指定代理的派生客户端（空代理返回自身）。
func (c *Client) ForProxy(proxyRaw string) *Client {
	proxyRaw = strings.TrimSpace(proxyRaw)
	if proxyRaw == "" {
		return c
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients == nil {
		c.clients = map[string]*http.Client{}
	}
	if c.platformClients == nil {
		c.platformClients = map[string]*http.Client{}
	}
	hc, ok := c.clients[proxyRaw]
	if !ok {
		hc = newHTTPClient(proxyRaw)
		c.clients[proxyRaw] = hc
	}
	pc, ok := c.platformClients[proxyRaw]
	if !ok {
		pc = newPlatformHTTPClient(proxyRaw)
		c.platformClients[proxyRaw] = pc
	}
	return &Client{
		WebOrigin:       c.WebOrigin,
		APIOrigin:       c.APIOrigin,
		HTTP:            hc,
		PlatformHTTP:    pc,
		UserAgent:       c.UserAgent,
		LLMUserAgent:    c.LLMUserAgent,
		AnonID:          c.AnonID,
		Version:         c.Version,
		Source:          c.Source,
		clients:         map[string]*http.Client{},
		platformClients: map[string]*http.Client{},
	}
}

// upstreamHTTP2 报告模型面是否强制走 HTTP/2。
//
// 官方 agent runtime 用 Node fetch（undici），默认 HTTP/1.1；这里默认跟随，
// 需要时可设 SCNET2API_UPSTREAM_HTTP2=1 打开 h2。
func upstreamHTTP2() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("SCNET2API_UPSTREAM_HTTP2")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// newHTTPClient 是模型面客户端：保留连接池，适配长时间 SSE。
func newHTTPClient(proxyRaw string) *http.Client {
	h2 := upstreamHTTP2()
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		ForceAttemptHTTP2:     h2,
	}
	if !h2 {
		// 置空 TLSNextProto 才能真正禁用 HTTP/2。
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	if u := ParseProxy(proxyRaw); u != nil {
		transport.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: transport}
}

// newPlatformHTTPClient 是平台面客户端，对齐桌面端 axios 实例：
// http/https Agent 均为 keepAlive=false，且强制 HTTP/1.1（axios 不走 h2）。
func newPlatformHTTPClient(proxyRaw string) *http.Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     false,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		// 置空 TLSNextProto 才能真正禁用 HTTP/2（ALPN 仍可能协商 h2）。
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	if u := ParseProxy(proxyRaw); u != nil {
		transport.Proxy = http.ProxyURL(u)
	}
	// axios.create({ timeout: 60000 })。
	return &http.Client{Transport: transport, Timeout: 60 * time.Second}
}

// platformHTTP 返回平台面客户端；测试里只注入 HTTP 时回落到它。
func (c *Client) platformHTTP() *http.Client {
	if c.PlatformHTTP != nil {
		return c.PlatformHTTP
	}
	return c.HTTP
}

// applyPlatformHeaders 写入桌面端 axios 的默认头。
//
// axios 实例统一带 source=Electron、version=<appVersion>、
// Accept: application/json, text/plain, */*，以及默认的
// Content-Type: application/x-www-form-urlencoded; charset=UTF-8。
func (c *Client) applyPlatformHeaders(req *http.Request, contentType string) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	// axios(Node) 默认声明 gzip/deflate/br；这里去掉 br（Go 侧无透明解压），
	// 由 decompressResponse 处理 gzip/deflate。
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	if contentType == "" {
		contentType = "application/x-www-form-urlencoded; charset=UTF-8"
	}
	req.Header.Set("Content-Type", contentType)
	if c.Source != "" {
		req.Header.Set("source", c.Source)
	}
	if c.Version != "" {
		req.Header.Set("version", c.Version)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
}

// --- 平台面（会话鉴权） ---

// envelope 是平台面的统一响应包装。
type envelope struct {
	Code any             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// LoginToken 用桌面端保存的 desktopToken 换取平台会话。
//
// 上游接口：POST /ac/api/auth/loginDesktopClientByToken.action
// 表单字段：desktopToken / sensors_anon_id。
// 返回 Cookie（Token=<uuid>; jsessionid=…）与 X-Jwt-Access-Token。
func (c *Client) LoginToken(ctx context.Context, desktopToken string) (*Session, error) {
	desktopToken = strings.TrimSpace(desktopToken)
	if desktopToken == "" {
		return nil, errors.New("desktopToken 不能为空")
	}
	form := url.Values{}
	form.Set("desktopToken", desktopToken)
	form.Set("sensors_anon_id", c.AnonID)
	resp, body, err := c.postForm(ctx, "/ac/api/auth/loginDesktopClientByToken.action", form, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Op: "SCNet 登录", Status: resp.StatusCode, Body: body}
	}
	return parseLoginEnvelope("SCNet 登录", resp, body, desktopToken)
}

// cookieHeader 从 Set-Cookie 中提取 Token 与 jsessionid。
//
// 不能只保留 Token：某些网关会同时校验 jsessionid；
// 顺序固定为 jsessionid 在前，便于日志比对。
func cookieHeader(resp *http.Response) string {
	var token, jsession string
	for _, ck := range resp.Cookies() {
		switch ck.Name {
		case "Token":
			token = ck.Value
		case "jsessionid":
			jsession = ck.Value
		}
	}
	var parts []string
	if jsession != "" {
		parts = append(parts, "jsessionid="+jsession)
	}
	if token != "" {
		parts = append(parts, "Token="+token)
	}
	return strings.Join(parts, "; ")
}

// acxRequest 发起一次平台面（/acx）JSON 请求。
func (c *Client) acxRequest(ctx context.Context, sess *Session, method, path string, query url.Values, payload any, extra http.Header) (json.RawMessage, error) {
	if sess == nil || sess.Cookie == "" || sess.AccessJWT == "" {
		return nil, &HTTPError{Op: "SCNet 平台请求", Status: http.StatusUnauthorized,
			Body: []byte(`{"code":"401","msg":"会话不可用"}`)}
	}
	u := c.WebOrigin + "/acx" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	contentType := ""
	if payload != nil {
		contentType = "application/json"
	}
	c.applyPlatformHeaders(req, contentType)
	req.Header.Set("Cookie", sess.Cookie)
	req.Header.Set("token", sess.AccessJWT)
	for k, values := range extra {
		for _, v := range values {
			req.Header.Set(k, v)
		}
	}

	resp, err := c.platformHTTP().Do(req)
	if err != nil {
		return nil, fmt.Errorf("SCNet 平台请求失败: %w", err)
	}
	defer resp.Body.Close()
	if err := decompressResponse(resp); err != nil {
		return nil, err
	}
	raw, err := LimitReader(resp.Body, maxJSONBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Op: "SCNet 平台请求", Status: resp.StatusCode, Body: raw}
	}
	var env envelope
	if err := DecodeJSON(raw, &env); err != nil {
		return nil, &HTTPError{Op: "SCNet 平台请求", Status: resp.StatusCode, Body: raw}
	}
	if code := anyString(env.Code); code != "0" && code != "200" && code != "" {
		// 平台面的 401 常见于 code=401 / 1015。
		he := &HTTPError{Op: "SCNet 平台请求", Status: resp.StatusCode, Body: raw}
		if code == "401" || code == "1015" {
			he.Status = http.StatusUnauthorized
		}
		return nil, he
	}
	return env.Data, nil
}

// ACX 暴露平台面调用（供上层做账号探测 / 凭据管理）。
func (c *Client) ACX(ctx context.Context, sess *Session, method, path string, payload any) (json.RawMessage, error) {
	return c.acxRequest(ctx, sess, method, path, nil, payload, nil)
}

// ACXQuery 带查询参数的平台面调用。
func (c *Client) ACXQuery(ctx context.Context, sess *Session, method, path string, query url.Values, payload any) (json.RawMessage, error) {
	return c.acxRequest(ctx, sess, method, path, query, payload, nil)
}

// ACXHeaders 带附加请求头的平台面调用（用于客户端福利 / 免费额度接口）。
func (c *Client) ACXHeaders(ctx context.Context, sess *Session, method, path string, query url.Values, payload any, extra http.Header) (json.RawMessage, error) {
	return c.acxRequest(ctx, sess, method, path, query, payload, extra)
}
