package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"scnet2api/internal/store"
)

// loginCookie 登录并返回会话 Cookie。
func loginCookie(t *testing.T, h http.Handler, password string) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/login",
		strings.NewReader(`{"password":"`+password+`"}`))
	req.RemoteAddr = "127.0.0.1:1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == adminSessionCookie {
			return c
		}
	}
	t.Fatal("login did not set session cookie")
	return nil
}

func TestAdminSessionLoginAndLogout(t *testing.T) {
	s := tempServer(t)
	s.Store.UpdateSettings(func(st *store.Settings) { st.AdminPassword = "secret" })
	h := s.Handler()

	// 未登录访问管理接口被拒绝。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/state", nil)
	req.RemoteAddr = "127.0.0.1:1"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("state without session: want 401, got %d", rec.Code)
	}

	// 错误口令不能换取会话。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"password":"bad"}`))
	req.RemoteAddr = "127.0.0.1:1"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad password: want 401, got %d", rec.Code)
	}

	cookie := loginCookie(t, h, "secret")

	// 携带会话 Cookie 可访问。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/api/state", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("state with session: want 200, got %d %s", rec.Code, rec.Body.String())
	}

	// 退出后旧会话立即失效。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/logout", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout: want 200, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/api/state", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("state after logout: want 401, got %d", rec.Code)
	}
}

func TestAdminLoginWithoutPassword(t *testing.T) {
	s := tempServer(t)
	h := s.Handler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:1"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("loopback login without password: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"auth":"loopback"`) {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{}`))
	req.RemoteAddr = "192.168.1.10:5555"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback login without password: want 403, got %d", rec.Code)
	}
}

func TestAdminSessionInvalidAfterPasswordChange(t *testing.T) {
	s := tempServer(t)
	s.Store.UpdateSettings(func(st *store.Settings) { st.AdminPassword = "old" })
	h := s.Handler()

	cookie := loginCookie(t, h, "old")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/settings", strings.NewReader(`{"admin_password":"new"}`))
	req.RemoteAddr = "127.0.0.1:1"
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings: want 200, got %d %s", rec.Code, rec.Body.String())
	}

	// 旧会话已被注销。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/api/state", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("state with revoked session: want 401, got %d", rec.Code)
	}

	// 新口令可以重新登录。
	_ = loginCookie(t, h, "new")
}

func TestAdminConsoleEntryPoints(t *testing.T) {
	s := tempServer(t)
	h := s.Handler()

	for _, path := range []string{"/", "/admin", "/admin/"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:1"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("%s: content-type=%q", path, ct)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/nope", nil)
	req.RemoteAddr = "127.0.0.1:1"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown admin api: want 404, got %d", rec.Code)
	}
}
