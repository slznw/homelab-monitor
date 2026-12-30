// Package web serves the JSON API, the SSE log stream and the embedded UI.
package web

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/slznw/homelab-monitor/internal/config"
	"github.com/slznw/homelab-monitor/internal/hub"
	"github.com/slznw/homelab-monitor/internal/logbuf"
)

//go:embed static
var staticFiles embed.FS

// Server is the HTTP surface. With Auth == nil there is no auth by design:
// bind it to the LAN. With Auth set, /api/* needs a bearer token or the
// session cookie from POST /api/login.
type Server struct {
	Hub     *hub.Hub
	Store   *config.Store
	Log     *logbuf.Buffer
	Auth    *Auth
	Version string

	started time.Time
}

// New builds the router.
func New(h *hub.Hub, s *config.Store, l *logbuf.Buffer, version string, auth *Auth) http.Handler {
	srv := &Server{Hub: h, Store: s, Log: l, Auth: auth, Version: version, started: time.Now()}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", srv.handleStatus)
	mux.HandleFunc("POST /api/login", srv.handleLogin)
	mux.HandleFunc("POST /api/logout", srv.handleLogout)
	mux.HandleFunc("GET /api/modules", srv.handleModules)
	mux.HandleFunc("GET /api/modules/{name}/schema", srv.handleModuleSchema)
	mux.HandleFunc("POST /api/modules/{name}/{op}", srv.handleModuleOp)
	mux.HandleFunc("GET /api/widgets", srv.handleWidgets)
	mux.HandleFunc("GET /api/logs", srv.handleLogs)
	mux.HandleFunc("GET /api/logs/stream", srv.handleLogStream)
	mux.HandleFunc("GET /api/config", srv.handleConfigGet)
	mux.HandleFunc("PUT /api/config", srv.handleConfigPut)
	mux.HandleFunc("/api/mod/{name}/{rest...}", srv.handleModule)
	mux.HandleFunc("GET /metrics", srv.handleMetrics)
	mux.Handle("/", srv.handleStatic())

	return recoverMW(auth.Middleware(mux))
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth": "disabled"})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody(err))
		return
	}
	if !s.Auth.CheckToken(req.Token) {
		s.Log.Add(logbuf.Entry{Level: "warn", Module: "core", Message: "ui login failed from " + r.RemoteAddr})
		writeJSON(w, http.StatusUnauthorized, errBody(errors.New("invalid token")))
		return
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    s.Auth.CookieValue(),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
	})
	s.Log.Add(logbuf.Entry{Level: "info", Module: "core", Message: "ui login ok from " + r.RemoteAddr})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	infos := s.Hub.Infos()
	running := 0
	for _, in := range infos {
		if in.State == "running" {
			running++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": s.Version,
		"go":      runtime.Version(),
		"started": s.started,
		"uptime":  time.Since(s.started).Truncate(time.Second).String(),
		"listen":  s.Store.Get().Listen,
		"auth":    s.Auth != nil,
		"mem": map[string]any{
			"heap_alloc": ms.HeapAlloc,
			"sys":        ms.Sys,
			"num_gc":     ms.NumGC,
		},
		"modules": map[string]int{
			"total":   len(infos),
			"running": running,
		},
	})
}

func (s *Server) handleModules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Hub.Infos())
}

func (s *Server) handleModuleOp(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var err error
	switch r.PathValue("op") {
	case "enable":
		err = s.Hub.SetEnabled(name, true)
	case "disable":
		err = s.Hub.SetEnabled(name, false)
	case "restart":
		err = s.Hub.Restart(name)
	default:
		writeJSON(w, http.StatusBadRequest, errBody(fmt.Errorf("unknown op %q", r.PathValue("op"))))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWidgets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Hub.Widgets())
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > s.Log.Cap() {
		limit = s.Log.Cap()
	}
	writeJSON(w, http.StatusOK, s.Log.Recent(limit))
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer

	// Replay the tail so a fresh page is not empty.
	for _, e := range s.Log.Recent(100) {
		if b, err := json.Marshal(e); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
	}
	flusher.Flush()

	ch, unsub := s.Log.Subscribe()
	defer unsub()

	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			b, err := json.Marshal(e)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Store.Get())
}

func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	var next config.Config
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody(err))
		return
	}
	if err := s.validateConfig(next); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody(err))
		return
	}
	saved, err := s.Store.Save(next)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody(err))
		return
	}
	s.Hub.Apply(saved)
	s.Log.Add(logbuf.Entry{Level: "info", Module: "core", Message: "config saved from ui"})
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleModule(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rest := r.PathValue("rest")
	fn, ok := s.Hub.Route(name, rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	fn(w, r)
}

func (s *Server) handleStatic() http.Handler {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err) // embed layout is compile-time fixed
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ".js"), strings.HasSuffix(r.URL.Path, ".css"):
			w.Header().Set("Cache-Control", "public, max-age=300")
		default:
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func errBody(err error) map[string]string {
	return map[string]string{"error": err.Error()}
}
