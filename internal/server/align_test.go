package server

import "testing"

func TestAlignSCNetMaxPayload(t *testing.T) {
	payload := map[string]any{
		"model":                 "SCNet-Max",
		"stream":                true,
		"reasoning_effort":      "xhigh",
		"reasoning":             map[string]any{"effort": "xhigh"},
		"thinking":              map[string]any{"type": "enabled"},
		"enable_thinking":       true,
		"max_completion_tokens": float64(128000),
		"tools":                 []any{map[string]any{"type": "function"}},
	}
	alignChatPayload(payload, true, "SCNet-Max")

	if got := payload["reasoning_effort"]; got != "max" {
		t.Fatalf("reasoning_effort=%v", got)
	}
	for _, key := range []string{"reasoning", "thinking", "enable_thinking"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("%s 应被删除", key)
		}
	}
	if got := payload["parallel_tool_calls"]; got != false {
		t.Fatalf("parallel_tool_calls=%v", got)
	}
	if got := payload["max_completion_tokens"]; got != float64(32768) {
		t.Fatalf("max_completion_tokens=%v", got)
	}
	if got := payload["store"]; got != false {
		t.Fatalf("store=%v", got)
	}
	if _, ok := payload["stream_options"]; !ok {
		t.Fatal("stream_options 缺失")
	}
}

func TestAlignMovesMaxTokens(t *testing.T) {
	payload := map[string]any{"max_tokens": float64(128000)}
	alignChatPayload(payload, false, "SCNet-Max")
	if _, ok := payload["max_tokens"]; ok {
		t.Fatal("max_tokens 应被移除")
	}
	if got := payload["max_completion_tokens"]; got != float64(32768) {
		t.Fatalf("max_completion_tokens=%v", got)
	}
}

func TestAlignKeepsExplicitParallelToolCalls(t *testing.T) {
	payload := map[string]any{
		"parallel_tool_calls": true,
		"tools":               []any{map[string]any{"type": "function"}},
	}
	alignChatPayload(payload, false, "SCNet-Max")
	if got := payload["parallel_tool_calls"]; got != true {
		t.Fatalf("显式值被覆盖: %v", got)
	}
}

func TestAlignLeavesOtherModels(t *testing.T) {
	payload := map[string]any{
		"thinking":        map[string]any{"type": "enabled"},
		"enable_thinking": true,
	}
	alignChatPayload(payload, false, "GLM-5.3")
	if _, ok := payload["thinking"]; !ok {
		t.Fatal("非 SCNet-Max 不应删除 thinking")
	}
	if _, ok := payload["enable_thinking"]; !ok {
		t.Fatal("非 SCNet-Max 不应删除 enable_thinking")
	}
}

func TestOfficialEffortMapping(t *testing.T) {
	cases := map[string]string{
		"minimal": "low",
		"low":     "low",
		"medium":  "high",
		"high":    "high",
		"xhigh":   "max",
		"max":     "max",
		"off":     "none",
		"none":    "none",
		"bogus":   "",
	}
	for in, want := range cases {
		payload := map[string]any{"reasoning_effort": in}
		if got := officialEffort(payload); got != want {
			t.Fatalf("%s -> %q want %q", in, got, want)
		}
	}
	if got := officialEffort(map[string]any{"thinking": map[string]any{"type": "enabled"}}); got != "high" {
		t.Fatalf("thinking enabled -> %q", got)
	}
	if got := officialEffort(map[string]any{"enable_thinking": false}); got != "none" {
		t.Fatalf("enable_thinking=false -> %q", got)
	}
}
