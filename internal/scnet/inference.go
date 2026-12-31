package scnet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
)

// Protocol 是模型网关支持的三类协议。
type Protocol string

const (
	// ProtoChat 是 OpenAI Chat Completions。
	ProtoChat Protocol = "chat"
	// ProtoResponses 是 OpenAI Responses。
	ProtoResponses Protocol = "responses"
	// ProtoAnthropic 是 Anthropic Messages。
	ProtoAnthropic Protocol = "anthropic"
)

// LLMRequest 发起一次模型网关请求（API Key 鉴权）。
//
// 请求头尽量贴近桌面端 agent runtime 的 OpenAI 兼容 SDK（Stainless 7.19.0
// + defaultHeaders User-Agent=pi/…）：UA 用 LLMUserAgent，并补上
// X-Stainless-* 指纹头。extra 中的头会覆盖默认值
// （例如客户端传入的 anthropic-version）。
func (c *Client) LLMRequest(ctx context.Context, cred *Credential, method, path string, body []byte, extra http.Header) (*http.Response, error) {
	if cred == nil || cred.APIKey == "" {
		return nil, fmt.Errorf("模型凭据不可用，请先刷新账号")
	}
	url := strings.TrimRight(cred.BaseURL, "/") + path
	var reader *bytes.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// 官方 agent 走 Node fetch（undici），默认会带这三个头。
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Accept-Language", "*")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	// 显式声明后 Go 不再自动解压，由 decompressResponse 处理。
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	for k, v := range StainlessHeaders() {
		// 直接写 map 以保留官方 SDK 的原始大小写（X-Stainless-OS 不会被
		// Header.Set 规范成 X-Stainless-Os）。
		req.Header[k] = []string{v}
	}
	if c.LLMUserAgent != "" {
		req.Header.Set("User-Agent", c.LLMUserAgent)
	}
	for k, values := range extra {
		for _, v := range values {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if err := decompressResponse(resp); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// StainlessHeaders 返回桌面端 agent runtime 的 OpenAI 兼容 SDK
// （Stainless 生成代码，package 7.19.0，Node runtime）默认携带的指纹头。
//
// 桌面端 agent 的默认 httpIdleTimeoutMs 是 300000，SDK 会把它换算成
// X-Stainless-Timeout=300；三个版本号都可用环境变量覆盖。
func StainlessHeaders() map[string]string {
	return map[string]string{
		"X-Stainless-Lang":            "js",
		"X-Stainless-Package-Version": EnvOr("SCNET2API_LLM_STAINLESS_VERSION", officialStainlessVersion),
		"X-Stainless-OS":              stainlessOS(),
		"X-Stainless-Arch":            stainlessArch(),
		"X-Stainless-Runtime":         "node",
		"X-Stainless-Runtime-Version": EnvOr("SCNET2API_LLM_NODE_VERSION", officialNodeVersion),
		"X-Stainless-Retry-Count":     "0",
		"X-Stainless-Timeout":         EnvOr("SCNET2API_LLM_TIMEOUT_SEC", officialLLMTimeoutSec),
	}
}

// stainlessOS / stainlessArch 按 SDK 的平台归一化（Stainless codegen 约定）。
func stainlessOS() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	default:
		return "Unknown"
	}
}

func stainlessArch() string { return nodeArch() }

// Chat 发起 OpenAI Chat Completions 请求。
func (c *Client) Chat(ctx context.Context, cred *Credential, body []byte, extra http.Header) (*http.Response, error) {
	return c.LLMRequest(ctx, cred, http.MethodPost, "/chat/completions", body, extra)
}

// Responses 发起 OpenAI Responses 请求。
func (c *Client) Responses(ctx context.Context, cred *Credential, body []byte, extra http.Header) (*http.Response, error) {
	return c.LLMRequest(ctx, cred, http.MethodPost, "/responses", body, extra)
}

// Messages 发起 Anthropic Messages 请求。
func (c *Client) Messages(ctx context.Context, cred *Credential, body []byte, extra http.Header) (*http.Response, error) {
	if cred.AnthropicBaseURL == "" {
		return nil, fmt.Errorf("账号缺少 Anthropic 基地址")
	}
	cp := *cred
	cp.BaseURL = cred.AnthropicBaseURL
	h := http.Header{}
	for k, v := range extra {
		h[k] = v
	}
	h.Set("x-api-key", cred.APIKey)
	if h.Get("anthropic-version") == "" {
		h.Set("anthropic-version", "2023-06-01")
	}
	return c.LLMRequest(ctx, &cp, http.MethodPost, "/v1/messages", body, h)
}

// ParseUsage 从 OpenAI / Anthropic 响应中解析 token 用量。
func ParseUsage(raw json.RawMessage) (in, out int) {
	var payload struct {
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			InputTokens      int `json:"input_tokens"`
			OutputTokens     int `json:"output_tokens"`
		} `json:"usage"`
	}
	if DecodeJSON(raw, &payload) != nil {
		return 0, 0
	}
	in = payload.Usage.PromptTokens
	if in == 0 {
		in = payload.Usage.InputTokens
	}
	out = payload.Usage.CompletionTokens
	if out == 0 {
		out = payload.Usage.OutputTokens
	}
	return in, out
}
