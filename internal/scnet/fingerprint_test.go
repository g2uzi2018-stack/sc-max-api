package scnet

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultLLMUserAgent(t *testing.T) {
	t.Setenv("SCNET2API_LLM_AGENT_VERSION", "")
	t.Setenv("SCNET2API_LLM_NODE_VERSION", "")

	want := fmt.Sprintf("pi/0.0.0 (%s; node/v24.21.0; %s)", nodePlatform(), nodeArch())
	if got := DefaultLLMUserAgent(); got != want {
		t.Fatalf("DefaultLLMUserAgent=%q want %q", got, want)
	}
}

func TestNodeArchUsesOSArchOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "386" {
		t.Skip("仅在 32 位 Windows 构建上验证 WoW64 修正")
	}
	t.Setenv("PROCESSOR_ARCHITEW6432", "AMD64")
	if got := nodeArch(); got != "x64" {
		t.Fatalf("nodeArch=%q", got)
	}
}

func TestDefaultLLMUserAgentOverrides(t *testing.T) {
	t.Setenv("SCNET2API_LLM_AGENT_VERSION", "1.5.2")
	t.Setenv("SCNET2API_LLM_NODE_VERSION", "v22.1.0")
	got := DefaultLLMUserAgent()
	if !strings.HasPrefix(got, "pi/1.5.2 (") || !strings.Contains(got, "; node/v22.1.0; ") {
		t.Fatalf("override UA=%q", got)
	}
}

func TestStainlessHeaders(t *testing.T) {
	t.Setenv("SCNET2API_LLM_NODE_VERSION", "")
	t.Setenv("SCNET2API_LLM_STAINLESS_VERSION", "")
	t.Setenv("SCNET2API_LLM_TIMEOUT_SEC", "")

	h := StainlessHeaders()
	checks := map[string]string{
		"X-Stainless-Lang":            "js",
		"X-Stainless-Package-Version": "7.59.0",
		"X-Stainless-OS":              stainlessOS(),
		"X-Stainless-Arch":            stainlessArch(),
		"X-Stainless-Runtime":         "node",
		"X-Stainless-Runtime-Version": "v24.21.0",
		"X-Stainless-Retry-Count":     "0",
		"X-Stainless-Timeout":         "300",
	}
	for k, want := range checks {
		if got := h[k]; got != want {
			t.Fatalf("%s=%q want %q", k, got, want)
		}
	}
}

func TestNewClientFingerprint(t *testing.T) {
	t.Setenv("SCNET2API_CLIENT_VERSION", "")
	t.Setenv("SCNET2API_USER_AGENT", "")
	t.Setenv("SCNET2API_SENSORS_ANON_ID", "")

	c := NewClient()
	if c.Version != "4.5.1" {
		t.Fatalf("version=%q", c.Version)
	}
	if c.UserAgent != "axios/1.20.0" {
		t.Fatalf("ua=%q", c.UserAgent)
	}
	if c.PlatformHTTP == nil {
		t.Fatal("PlatformHTTP 未初始化")
	}
	if len(c.AnonID) != 36 || strings.Count(c.AnonID, "-") != 4 {
		t.Fatalf("sensors_anon_id=%q", c.AnonID)
	}
}

func TestContextWindowOfficialCaps(t *testing.T) {
	if got := contextWindowOf(DefaultModel, 1024); got != 262144 {
		t.Fatalf("SCNet-Max context=%d", got)
	}
	if got := contextWindowOf("GLM-5.3", 1024); got != 1048576 {
		t.Fatalf("GLM context=%d", got)
	}
	if got := DefaultModelEntry(); got.ContextWindow != 262144 || got.MaxTokens != 32768 {
		t.Fatalf("default entry=%+v", got)
	}
}
