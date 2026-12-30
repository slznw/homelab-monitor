package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/slznw/homelab-monitor/internal/logbuf"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
}

func TestNewAuthEmptyDisables(t *testing.T) {
	if a := NewAuth(""); a != nil {
		t.Fatalf("empty token must disable auth, got %+v", a)
	}
	if a := NewAuth("  \n\t"); a != nil {
		t.Fatalf("blank token must disable auth, got %+v", a)
	}
}

func TestTokenAndCookieDerivation(t *testing.T) {
	a := NewAuth("s3cret-token\n")
	if a == nil {
		t.Fatal("auth is nil")
	}
	if !a.CheckToken("s3cret-token") {
		t.Fatal("correct token rejected")
	}
	for _, bad := range []string{"", "s3cret", "s3cret-token ", "S3CRET-TOKEN"} {
		if a.CheckToken(bad) {
			t.Fatalf("bad token %q accepted", bad)
		}
	}
	cv := a.CookieValue()
	if cv == "" || cv == "s3cret-token" {
		t.Fatalf("cookie value must be derived, got %q", cv)
	}
	if len(cv) != 64 { // hex(sha256)
		t.Fatalf("cookie value length %d", len(cv))
	}
	// deterministic for the same token, different for another token
	if NewAuth("s3cret-token").CookieValue() != cv {
		t.Fatal("cookie derivation is not deterministic")
	}
	if NewAuth("other-token").CookieValue() == cv {
		t.Fatal("different tokens share a cookie value")
	}
}

func TestMiddlewareOpenWithoutAuth(t *testing.T) {
	var a *Auth // nil: auth disabled
	h := a.Middleware(okHandler())
	for _, target := range []string{"http://lan/api/status", "http://lan/metrics"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("open mode blocked %s: %d", target, rec.Code)
		}
	}
}

func TestMiddlewareCredentialMatrix(t *testing.T) {
	a := NewAuth("topsecret")
	h := a.Middleware(okHandler())

	type tc struct {
		name   string
		method string
		target string
		header map[string]string
		bearer string
		cookie string
		want   int
	}
	cases := []tc{
		{name: "no creds", method: "GET", target: "http://lan/api/status", want: 401},
		{name: "bad bearer", method: "GET", target: "http://lan/api/status", bearer: "nope", want: 401},
		{name: "good bearer", method: "GET", target: "http://lan/api/status", bearer: "topsecret", want: 200},
		{name: "bad cookie", method: "GET", target: "http://lan/api/status", cookie: "deadbeef", want: 401},
		{name: "good cookie GET", method: "GET", target: "http://lan/api/status", cookie: a.CookieValue(), want: 200},
		{name: "good cookie POST no origin", method: "POST", target: "http://lan/api/modules/x/restart", cookie: a.CookieValue(), want: 403},
		{name: "good cookie POST same origin", method: "POST", target: "http://lan/api/modules/x/restart", cookie: a.CookieValue(),
			header: map[string]string{"Origin": "http://lan"}, want: 200},
		{name: "good cookie POST other origin", method: "POST", target: "http://lan/api/modules/x/restart", cookie: a.CookieValue(),
			header: map[string]string{"Origin": "http://evil.example"}, want: 403},
		{name: "good cookie POST null origin", method: "POST", target: "http://lan/api/modules/x/restart", cookie: a.CookieValue(),
			header: map[string]string{"Origin": "null"}, want: 403},
		{name: "good cookie POST referer fallback", method: "POST", target: "http://lan/api/modules/x/restart", cookie: a.CookieValue(),
			header: map[string]string{"Referer": "http://lan/index.html"}, want: 200},
		{name: "cookie PUT same origin", method: "PUT", target: "http://lan/api/config", cookie: a.CookieValue(),
			header: map[string]string{"Origin": "http://lan"}, want: 200},
		{name: "bearer POST skips origin check", method: "POST", target: "http://lan/api/modules/x/restart", bearer: "topsecret", want: 200},
		{name: "login exempt", method: "POST", target: "http://lan/api/login", want: 200},
		{name: "logout exempt", method: "POST", target: "http://lan/api/logout", want: 200},
		{name: "static exempt", method: "GET", target: "http://lan/app.js", want: 200},
		{name: "module route guarded", method: "GET", target: "http://lan/api/mod/alerts/status", want: 401},
		{name: "metrics guarded", method: "GET", target: "http://lan/metrics", want: 401},
		{name: "metrics bearer", method: "GET", target: "http://lan/metrics", bearer: "topsecret", want: 200},
		{name: "metrics cookie", method: "GET", target: "http://lan/metrics", cookie: a.CookieValue(), want: 200},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.target, nil)
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			if c.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+c.bearer)
			}
			if c.cookie != "" {
				req.AddCookie(&http.Cookie{Name: cookieName, Value: c.cookie})
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("%s: got %d want %d (body: %s)", c.name, rec.Code, c.want, rec.Body.String())
			}
			if c.want == 401 && !strings.Contains(rec.Header().Get("WWW-Authenticate"), "Bearer") {
				t.Fatalf("401 without WWW-Authenticate: %q", rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

func TestLoginSetsCookie(t *testing.T) {
	a := NewAuth("topsecret")
	s := &Server{Auth: a, Log: logbuf.New(16)}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://lan/api/login", strings.NewReader(`{"token":"topsecret"}`))
	s.handleLogin(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	res := rec.Result()
	var got *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == cookieName {
			got = c
		}
	}
	if got == nil {
		t.Fatal("no session cookie set")
	}
	if got.Value != a.CookieValue() {
		t.Fatalf("cookie value %q, want derived value", got.Value)
	}
	if !got.HttpOnly {
		t.Fatal("cookie is not HttpOnly")
	}
	if got.SameSite != http.SameSiteStrictMode {
		t.Fatalf("SameSite = %v, want Strict", got.SameSite)
	}
	if got.Secure {
		t.Fatal("Secure set on plain http request")
	}
	if got.Path != "/" {
		t.Fatalf("cookie path %q", got.Path)
	}
}

func TestLoginSecureBehindTLSAndProxy(t *testing.T) {
	a := NewAuth("topsecret")
	s := &Server{Auth: a, Log: logbuf.New(16)}

	// direct TLS
	req := httptest.NewRequest(http.MethodPost, "https://lan/api/login", strings.NewReader(`{"token":"topsecret"}`))
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	s.handleLogin(rec, req)
	if c := findCookie(rec.Result().Cookies()); c == nil || !c.Secure {
		t.Fatalf("Secure not set on TLS: %+v", c)
	}

	// TLS terminated by a reverse-proxy
	req = httptest.NewRequest(http.MethodPost, "http://lan/api/login", strings.NewReader(`{"token":"topsecret"}`))
	req.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	s.handleLogin(rec, req)
	if c := findCookie(rec.Result().Cookies()); c == nil || !c.Secure {
		t.Fatalf("Secure not set behind https proxy: %+v", c)
	}
}

func TestLoginWrongToken(t *testing.T) {
	s := &Server{Auth: NewAuth("topsecret"), Log: logbuf.New(16)}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://lan/api/login", strings.NewReader(`{"token":"wrong"}`))
	s.handleLogin(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", rec.Code)
	}
	if c := findCookie(rec.Result().Cookies()); c != nil {
		t.Fatalf("cookie set on failed login: %+v", c)
	}
}

func TestLoginBadBodyAndAuthDisabled(t *testing.T) {
	s := &Server{Auth: NewAuth("topsecret"), Log: logbuf.New(16)}
	rec := httptest.NewRecorder()
	s.handleLogin(rec, httptest.NewRequest(http.MethodPost, "http://lan/api/login", strings.NewReader(`{"token":"x","extra":1}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field accepted: %d", rec.Code)
	}

	open := &Server{Auth: nil, Log: logbuf.New(16)}
	rec = httptest.NewRecorder()
	open.handleLogin(rec, httptest.NewRequest(http.MethodPost, "http://lan/api/login", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"disabled"`) {
		t.Fatalf("login with auth disabled: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLogoutClearsCookie(t *testing.T) {
	s := &Server{Auth: NewAuth("topsecret"), Log: logbuf.New(16)}
	rec := httptest.NewRecorder()
	s.handleLogout(rec, httptest.NewRequest(http.MethodPost, "http://lan/api/logout", nil))
	c := findCookie(rec.Result().Cookies())
	if c == nil || c.Value != "" || c.MaxAge >= 0 {
		t.Fatalf("logout cookie: %+v", c)
	}
}

func findCookie(cs []*http.Cookie) *http.Cookie {
	for _, c := range cs {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}
