package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"scnet2api/internal/store"
)

type authedKeyContextKey struct{}

func withAuthedKey(ctx context.Context, k *store.APIKey) context.Context {
	return context.WithValue(ctx, authedKeyContextKey{}, k)
}

func authedKeyFrom(r *http.Request) *store.APIKey {
	if r == nil {
		return nil
	}
	k, _ := r.Context().Value(authedKeyContextKey{}).(*store.APIKey)
	return k
}

// 管理面会话：登录后以 HttpOnly Cookie 保存不透明 token，
// 服务端只保留 token 的 SHA-256，进程重启即全部失效。
const (
	adminSessionCookie = "scnet2api_admin_session"
	adminSessionTTL    = 12 * time.Hour
)

// withAuth 校验网关 API 密钥。
//
// 尚未签发任何有效密钥时：仅当网关自身以回环模式启动（LoopbackOnly=true）且请求来自回环地址时放行自举；
// 非回环监听模式（如 Docker 0.0.0.0）在无有效密钥时对所有来源返回 503 setup_required。
// 一旦签发有效密钥，所有来源均原子校验并把密钥快照注入请求上下文。
func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.Store.HasKeys() {
			if s.LoopbackOnly && isLoopbackAddr(r.RemoteAddr) {
				next(w, r)
				return
			}
			writeErr(w, http.StatusServiceUnavailable,
				"网关尚未签发有效的 API 密钥，请先在控制台创建密钥（/admin）", "setup_required")
			return
		}
		key := extractKey(r)
		if key == "" {
			writeErr(w, http.StatusUnauthorized, "缺少 API 密钥", "invalid_request_error")
			return
		}
		ak := s.Store.LookupValidKey(key)
		if ak == nil {
			writeErr(w, http.StatusUnauthorized, "API 密钥无效或已停用", "invalid_request_error")
			return
		}
		next(w, r.WithContext(withAuthedKey(r.Context(), ak)))
	}
}

// withAdminAuth 保护控制台接口。
func (s *Server) withAdminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.adminAuthed(r) {
			if s.Store.Settings().AdminPassword == "" {
				writeErr(w, http.StatusForbidden, "未设置管理密码，管理接口仅允许本机访问", "invalid_request_error")
			} else {
				writeErr(w, http.StatusUnauthorized, "管理口令缺失或错误", "invalid_request_error")
			}
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !s.adminSameOrigin(r) {
				writeErr(w, http.StatusForbidden, "跨站请求被拒绝", "invalid_request_error")
				return
			}
		}
		next(w, r)
	}
}

// adminAuthed 判断请求是否通过管理面鉴权：
// 未设管理密码时仅回环放行；设置后接受口令头或登录会话 Cookie。
func (s *Server) adminAuthed(r *http.Request) bool {
	pw := s.Store.Settings().AdminPassword
	if pw == "" {
		return isLoopbackAddr(r.RemoteAddr)
	}
	if secureEqual(adminPasswordFrom(r), pw) {
		return true
	}
	return s.validAdminSession(adminSessionTokenFrom(r))
}

// handleAdminLogin 校验管理口令并签发控制台会话。
func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "仅支持 POST", "invalid_request_error")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if raw, _ := readBodyWithLimit(w, r); len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	provided := strings.TrimSpace(req.Password)
	if provided == "" {
		provided = adminPasswordFrom(r)
	}

	pw := s.Store.Settings().AdminPassword
	if pw == "" {
		if !isLoopbackAddr(r.RemoteAddr) {
			writeErr(w, http.StatusForbidden, "未设置管理密码，管理接口仅允许本机访问", "invalid_request_error")
			return
		}
		// 未设口令时回环本身即可访问，无需签发会话。
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth": "loopback"})
		return
	}
	if !secureEqual(provided, pw) {
		writeErr(w, http.StatusUnauthorized, "管理口令错误", "invalid_request_error")
		return
	}
	token, err := s.issueAdminSession()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成管理会话失败", "internal_error")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(adminSessionTTL / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"expires_in": int(adminSessionTTL / time.Second),
	})
}

// handleAdminLogout 注销当前会话并清除 Cookie。
func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "仅支持 POST", "invalid_request_error")
		return
	}
	if token := adminSessionTokenFrom(r); token != "" {
		s.revokeAdminSession(token)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// issueAdminSession 生成随机 token 并登记其哈希（同时清理过期项）。
func (s *Server) issueAdminSession() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	key := adminSessionKey(token)
	now := time.Now()

	s.adminSessMu.Lock()
	defer s.adminSessMu.Unlock()
	for k, exp := range s.adminSessions {
		if !now.Before(exp) {
			delete(s.adminSessions, k)
		}
	}
	s.adminSessions[key] = now.Add(adminSessionTTL)
	return token, nil
}

func (s *Server) validAdminSession(token string) bool {
	if token == "" {
		return false
	}
	key := adminSessionKey(token)
	s.adminSessMu.Lock()
	defer s.adminSessMu.Unlock()
	exp, ok := s.adminSessions[key]
	if !ok {
		return false
	}
	if !time.Now().Before(exp) {
		delete(s.adminSessions, key)
		return false
	}
	return true
}

func (s *Server) revokeAdminSession(token string) {
	key := adminSessionKey(token)
	s.adminSessMu.Lock()
	delete(s.adminSessions, key)
	s.adminSessMu.Unlock()
}

// clearAdminSessions 在管理密码变更后使所有已签发会话失效。
func (s *Server) clearAdminSessions() {
	s.adminSessMu.Lock()
	clear(s.adminSessions)
	s.adminSessMu.Unlock()
}

func adminSessionKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func adminSessionTokenFrom(r *http.Request) string {
	c, err := r.Cookie(adminSessionCookie)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(c.Value)
}

func adminPasswordFrom(r *http.Request) string {
	if v := r.Header.Get("X-Admin-Password"); v != "" {
		return v
	}
	if h := r.Header.Get("Authorization"); h != "" {
		if v, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(h)
	}
	return ""
}

func secureEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// adminSameOrigin 阻断跨站写请求。
func (s *Server) adminSameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	cfg := strings.TrimSpace(s.Store.Settings().CORSOrigin)
	for _, entry := range strings.Split(cfg, ",") {
		entry = strings.TrimSpace(entry)
		if entry != "" && !hasWildcard(entry) && strings.EqualFold(entry, origin) {
			return true
		}
	}
	return false
}

// extractKey 从 Authorization / x-api-key 中取密钥。
func extractKey(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if v, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(h)
	}
	if v := r.Header.Get("x-api-key"); v != "" {
		return strings.TrimSpace(v)
	}
	return ""
}
