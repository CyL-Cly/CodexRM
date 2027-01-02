package desktopapp

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

const sessionCookie = "codexrm_desktop_session"
const prefix = "/api/desktop/"

func newToken() string {
	var token [32]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

type guard struct{ host, token string }

func (g guard) matches(value string) bool {
	return subtle.ConstantTimeCompare([]byte(value), []byte(g.token)) == 1 && value != ""
}

func (g guard) allowed(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return r.Host == g.host && len(origins) <= 1 && (r.Header.Get("Origin") == "" || r.Header.Get("Origin") == "http://"+g.host)
}

func (g guard) protect(api, static http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		if !g.allowed(r) {
			fail(w, 403, "forbidden host or origin")
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != "GET" && r.Method != "HEAD" {
				fail(w, 405, "method not allowed")
				return
			}
			static.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == prefix+"auth" && r.Method == "POST" {
			var in struct {
				Token string `json:"token"`
			}
			if !decode(w, r, &in, 4096) {
				return
			}
			if !g.matches(in.Token) {
				fail(w, 401, "unauthorized")
				return
			}
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: g.token, Path: prefix, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			ok(w)
			return
		}
		scheme, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		cookie, _ := r.Cookie(sessionCookie)
		if !(strings.EqualFold(scheme, "Bearer") && g.matches(bearer)) && !g.matches(r.URL.Query().Get("token")) && !(cookie != nil && g.matches(cookie.Value)) {
			fail(w, 401, "unauthorized")
			return
		}
		api.ServeHTTP(w, r)
	})
}
