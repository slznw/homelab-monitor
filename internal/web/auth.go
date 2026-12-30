package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const cookieName = "hl_session"

// Auth is static-token auth for /api/*: either Authorization: Bearer <token>
// or an HttpOnly cookie obtained from POST /api/login. A nil *Auth means the
// server is open (LAN-only mode, the default).
type Auth struct {
	token  []byte
	cookie string
}

// NewAuth derives the cookie value from the token; an empty token disables
// auth and returns nil.
func NewAuth(token string) *Auth {
	t := strings.TrimSpace(token)
	if t == "" {
		return nil
	}
	mac := hmac.New(sha256.New, []byte(t))
	mac.Write([]byte("homelab-monitor-session-v1"))
	return &Auth{token: []byte(t), cookie: hex.EncodeToString(mac.Sum(nil))}
}

// CookieValue is what goes into the session cookie. It is an HMAC of a fixed
// string under the token, so the raw token never sits in the browser jar.
func (a *Auth) CookieValue() string {
	if a == nil {
		return ""
	}
	return a.cookie
}

// CheckToken compares a candidate token in constant time.
func (a *Auth) CheckToken(candidate string) bool {
	if a == nil {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(candidate), a.token) == 1
}

// authorize reports whether r carries valid credentials, and whether they came
// from the cookie (as opposed to an Authorization header).
func (a *Auth) authorize(r *http.Request) (viaCookie, ok bool) {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		if subtle.ConstantTimeCompare([]byte(tok), a.token) == 1 {
			return false, true
		}
	}
	if c, err := r.Cookie(cookieName); err == nil {
		if subtle.ConstantTimeCompare([]byte(c.Value), []byte(a.cookie)) == 1 {
			return true, true
		}
	}
	return false, false
}

// Middleware guards /api/* and /metrics except login/logout. Cookie-authenticated unsafe
// methods additionally require Origin (or Referer) to match Host: the cookie
// is SameSite=Strict, this is the second CSRF layer.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		guarded := strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/metrics"
		if a == nil || !guarded || r.URL.Path == "/api/login" || r.URL.Path == "/api/logout" {
			next.ServeHTTP(w, r)
			return
		}
		viaCookie, ok := a.authorize(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="homelab-monitor"`)
			writeJSON(w, http.StatusUnauthorized, errBody(errors.New("unauthorized")))
			return
		}
		if viaCookie && unsafeMethod(r.Method) && !sameOrigin(r) {
			writeJSON(w, http.StatusForbidden, errBody(errors.New("cross-origin request rejected")))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func unsafeMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = r.Header.Get("Referer")
	}
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}
