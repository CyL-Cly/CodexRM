package remoteclient

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
)

const sessionCookieName = "codexrm_client_session"

type guardConfig struct {
	host  string
	token string
}

func (g guardConfig) allowed(r *http.Request) bool {
	host := strings.ToLower(r.Host)
	want := strings.ToLower(g.host)
	if host != want {
		h1, p1, err1 := net.SplitHostPort(host)
		h2, p2, err2 := net.SplitHostPort(want)
		if err1 != nil || err2 != nil || p1 != p2 {
			return false
		}
		if (h1 != "127.0.0.1" && h1 != "localhost") || (h2 != "127.0.0.1" && h2 != "localhost") {
			return false
		}
	}
	if len(r.Header.Values("Origin")) != 0 && !g.sameOrigin(r) {
		return false
	}
	return true
}

func tokenFromRequest(r *http.Request) string {
	if r.URL.Path != "/api/client/ws" {
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(auth, "Bearer ") {
			if t := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")); t != "" {
				return t
			}
		}
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

func checkToken(r *http.Request, g guardConfig) bool {
	t := tokenFromRequest(r)
	if t == "" || len(t) != len(g.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(g.token)) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	if err == nil {
		writeJSON(w, status, map[string]any{"error": "请求失败"})
		return
	}
	code := -32000
	if re, ok := err.(*rpcError); ok {
		code = re.Code
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": err.Error(),
		},
		"message": err.Error(),
	})
}

func (s *Server) guardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		if !s.guard.allowed(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "request origin is not allowed"})
			return
		}
		cleaned := path.Clean("/" + strings.TrimLeft(r.URL.Path, "/"))
		isAPI := cleaned == "/api" || strings.HasPrefix(cleaned, "/api/") || strings.HasPrefix(strings.ToLower(cleaned), "/api/")
		if isAPI {
			if r.URL.Path != cleaned {
				r2 := r.Clone(r.Context())
				u := *r.URL
				u.Path = cleaned
				u.RawPath = ""
				r2.URL = &u
				r = r2
			}
			if cleaned == "/api/client/ws" && !s.guard.sameOrigin(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "websocket origin is required"})
				return
			}
			switch cleaned {
			case "/api/client/auth", "/api/client/health", "/api/client/visualization/frame":
			default:
				if !checkToken(r, s.guard) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "session is required"})
					return
				}
			}
			if allowed := routeMethods(cleaned); len(allowed) > 0 && !methodAllowed(r.Method, allowed...) {
				writeMethodNotAllowed(w, allowed...)
				return
			}
			publicMutation := cleaned == "/api/client/auth" || cleaned == "/api/client/pair/preview" || cleaned == "/api/client/pair" || cleaned == "/api/client/visualization/frame"
			if isMutatingHTTPMethod(r.Method) && !publicMutation && !s.guard.mutationAllowed(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "csrf check failed"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isMutatingHTTPMethod(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete
}

func (g guardConfig) sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" || len(r.Header.Values("Origin")) != 1 {
		return false
	}
	u, err := url.Parse(origin)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if err != nil || u.Scheme != scheme || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (g guardConfig) mutationAllowed(r *http.Request) bool {
	if _, err := r.Cookie(sessionCookieName); err == nil && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		csrf := r.Header.Values("X-CodexRM-CSRF")
		return len(csrf) == 1 && csrf[0] == "1" && g.sameOrigin(r)
	}
	return true
}

func setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}
