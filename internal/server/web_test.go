package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"scnet2api/internal/scnet"
	"scnet2api/internal/store"
)

func TestAdminConsoleHeadersAndAppleLightUI(t *testing.T) {
	s := tempServer(t)
	h := s.Handler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:1"
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin: want 200, got %d", rec.Code)
	}
	wantHeaders := map[string]string{
		"Content-Type":           "text/html; charset=utf-8",
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
	}
	for k, want := range wantHeaders {
		if got := rec.Header().Get(k); got != want {
			t.Fatalf("header %s = %q, want %q", k, got, want)
		}
	}

	body := rec.Body.String()

	// 必须包含 Apple 浅色核心设计 token 与关键交互结构。
	mustContain := []string{
		`name="color-scheme" content="light"`,
		`#F5F5F7`,
		`#0071E3`,
		`#1D1D1F`,
		`backdrop-filter: saturate(180%) blur(20px)`,
		`font-variant-numeric: tabular-nums`,
		`id="gate"`,
		`id="pwToggle"`,
		`id="confirmModal"`,
		`id="acctSeg"`,
		`id="modelSearch"`,
		`id="modelFilters"`,
		`id="logSearch"`,
		`id="logStatus"`,
		`id="logClearBtn"`,
		`id="setAutoCheckin"`,
		`c.status === 'review'`,
		`checkinDetails(a.checkin)`,
		`item.change_day`,
		`id="setEnforceOnlyFree"`,
		`data-copy="all"`,
		`@media (max-width: 860px)`,
		`class="switch-track"`,
		`class="segmented"`,
		`role="alertdialog"`,
		`document.execCommand('copy')`,
	}
	for _, needle := range mustContain {
		if !strings.Contains(body, needle) {
			t.Errorf("console HTML missing expected token: %q", needle)
		}
	}

	// 安全与 UX 约束：零原生 confirm()、零内联事件属性、零 innerHTML、零外部 CDN 引用。
	mustNotContain := []string{
		"confirm(",
		"onclick=",
		"onchange=",
		"onkeydown=",
		"innerHTML",
		"https://",
	}
	for _, bad := range mustNotContain {
		if strings.Contains(body, bad) {
			t.Errorf("console HTML must not contain %q", bad)
		}
	}
	// 仅允许内联 SVG 命名空间 xmlns='http://www.w3.org/2000/svg'，不允许其它 http:// 外链。
	cleaned := strings.ReplaceAll(body, "http://www.w3.org/2000/svg", "")
	if strings.Contains(cleaned, "http://") {
		t.Errorf("console HTML must not contain external http:// reference")
	}
}

func TestAdminFullCRUDFlows(t *testing.T) {
	s := tempServer(t)
	s.LoopbackOnly = false
	s.Store.AddKey("primary-key", "")
	s.Store.UpdateSettings(func(st *store.Settings) { st.AdminPassword = "pw" })
	s.Store.UpsertAccount(&scnet.Account{
		ID:       "acct-demo-1",
		Name:     "demo-account",
		Source:   "manual",
		Group:    "default",
		UserName: "demo",
		Enabled:  true,
		Status:   "ok",
	})
	h := s.Handler()
	cookie := loginCookie(t, h, "pw")

	call := func(method, path, payload string) *httptest.ResponseRecorder {
		t.Helper()
		var body *strings.Reader
		if payload != "" {
			body = strings.NewReader(payload)
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, body)
		req.RemoteAddr = "127.0.0.1:1"
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Key create -> disable (verify /v1/models blocked) -> enable -> delete
	rec := call(http.MethodPost, "/admin/api/keys", `{"name":"temp-ui-key","group":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create key: %d %s", rec.Code, rec.Body.String())
	}
	var keyResp struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &keyResp); err != nil || keyResp.Key == "" {
		t.Fatalf("bad create key resp: %s", rec.Body.String())
	}

	if r := call(http.MethodPost, "/admin/api/keys", `{"action":"disable","key":"`+keyResp.Key+`"}`); r.Code != http.StatusOK {
		t.Fatalf("disable key: %d %s", r.Code, r.Body.String())
	}
	reqM := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqM.RemoteAddr = "127.0.0.1:1"
	reqM.Header.Set("Authorization", "Bearer "+keyResp.Key)
	recM := httptest.NewRecorder()
	h.ServeHTTP(recM, reqM)
	if recM.Code != http.StatusUnauthorized {
		t.Fatalf("disabled key should get 401 on /v1/models, got %d", recM.Code)
	}

	if r := call(http.MethodPost, "/admin/api/keys", `{"action":"enable","key":"`+keyResp.Key+`"}`); r.Code != http.StatusOK {
		t.Fatalf("enable key: %d %s", r.Code, r.Body.String())
	}
	reqM2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqM2.RemoteAddr = "127.0.0.1:1"
	reqM2.Header.Set("Authorization", "Bearer "+keyResp.Key)
	recM2 := httptest.NewRecorder()
	h.ServeHTTP(recM2, reqM2)
	if recM2.Code != http.StatusOK {
		t.Fatalf("enabled key should get 200 on /v1/models, got %d", recM2.Code)
	}

	if r := call(http.MethodPost, "/admin/api/keys", `{"action":"delete","key":"`+keyResp.Key+`"}`); r.Code != http.StatusOK {
		t.Fatalf("delete key: %d %s", r.Code, r.Body.String())
	}

	// 2. Account disable -> enable -> delete
	if r := call(http.MethodPost, "/admin/api/accounts", `{"action":"disable","id":"acct-demo-1"}`); r.Code != http.StatusOK {
		t.Fatalf("disable acct: %d %s", r.Code, r.Body.String())
	}
	if s.Store.Account("acct-demo-1").Enabled {
		t.Fatal("account should be disabled")
	}
	if r := call(http.MethodPost, "/admin/api/accounts", `{"action":"enable","id":"acct-demo-1"}`); r.Code != http.StatusOK {
		t.Fatalf("enable acct: %d %s", r.Code, r.Body.String())
	}
	if r := call(http.MethodPost, "/admin/api/accounts", `{"action":"delete","id":"acct-demo-1"}`); r.Code != http.StatusOK {
		t.Fatalf("delete acct: %d %s", r.Code, r.Body.String())
	}
	if s.Store.AccountCount() != 0 {
		t.Fatalf("account should be deleted, got count %d", s.Store.AccountCount())
	}

	// 3. Settings save & Stats reset
	if r := call(http.MethodPost, "/admin/api/settings", `{"disable_auto_checkin":true,"enforce_only_free":true,"request_timeout":300,"model_aliases":{"gpt-4o":"SCNet-Max"}}`); r.Code != http.StatusOK {
		t.Fatalf("save settings: %d %s", r.Code, r.Body.String())
	}
	if got := s.Store.Settings(); !got.DisableAutoCheckin || !got.EnforceOnlyFree || got.RequestTimeout != 300 || got.ModelAliases["gpt-4o"] != "SCNet-Max" {
		t.Fatalf("settings not persisted: %+v", got)
	}

	s.Store.AddStats(store.LogEntry{Model: "SCNet-Max", Status: 200, TokensIn: 100, TokensOut: 50})
	if r := call(http.MethodPost, "/admin/api/stats", `{}`); r.Code != http.StatusOK {
		t.Fatalf("reset stats: %d %s", r.Code, r.Body.String())
	}
	if st := s.Store.Stats(); st.TotalRequests != 0 || st.TotalTokensIn != 0 {
		t.Fatalf("stats should be reset, got %+v", st)
	}

	// 4. Models default switch
	if r := call(http.MethodPost, "/admin/api/models", `{"action":"default","default_model":"GLM-5.3-Flash"}`); r.Code != http.StatusOK {
		t.Fatalf("set default model: %d %s", r.Code, r.Body.String())
	}
	if s.Store.DefaultModel() != "GLM-5.3-Flash" {
		t.Fatalf("default model=%q", s.Store.DefaultModel())
	}
}
