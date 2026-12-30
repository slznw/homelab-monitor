// Command homelab-monitor serves a small LAN dashboard and module host.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/slznw/homelab-monitor/internal/config"
	"github.com/slznw/homelab-monitor/internal/hub"
	"github.com/slznw/homelab-monitor/internal/logbuf"
	"github.com/slznw/homelab-monitor/internal/web"

	_ "github.com/slznw/homelab-monitor/internal/modules/alerts"
	_ "github.com/slznw/homelab-monitor/internal/modules/storage"
	_ "github.com/slznw/homelab-monitor/internal/modules/system"
	_ "github.com/slznw/homelab-monitor/internal/modules/systemd"
)

// version is stamped by the Makefile: -X main.version=...
var version = "dev"

func main() {
	var (
		cfgPath   = flag.String("config", "config.json", "path to config.json")
		listen    = flag.String("listen", "", "override listen address for this run only")
		plugins   = flag.String("plugins", "", "override plugins directory for this run only")
		tokenFile = flag.String("token-file", "", "read the API token from this file; enables auth on /api/*")
		tlsCert   = flag.String("tls-cert", "", "TLS certificate (PEM); needs -tls-key, enables HTTPS")
		tlsKey    = flag.String("tls-key", "", "TLS private key (PEM); needs -tls-cert")
		showVer   = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *showVer {
		fmt.Println(version)
		return
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		log.Fatalf("-tls-cert and -tls-key must be set together")
	}

	store, err := config.Open(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	cfg := store.Get()
	if *listen != "" || *plugins != "" {
		cfg = store.Override(func(c *config.Config) {
			if *listen != "" {
				c.Listen = *listen
			}
			if *plugins != "" {
				c.PluginsDir = *plugins
			}
		})
	}

	buf := logbuf.New(cfg.LogBuffer)
	buf.Add(logbuf.Entry{Level: "info", Module: "core", Message: fmt.Sprintf("homelab-monitor %s starting, config %s", version, store.Path())})

	var auth *web.Auth
	if *tokenFile != "" {
		tok, err := readToken(*tokenFile)
		if err != nil {
			log.Fatalf("token-file: %v", err)
		}
		auth = web.NewAuth(tok)
		if auth == nil {
			log.Fatalf("token-file: %s is empty", *tokenFile)
		}
		buf.Add(logbuf.Entry{Level: "info", Module: "core", Message: "api auth enabled, token from " + *tokenFile})
		if fi, err := os.Stat(*tokenFile); err == nil && runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
			buf.Add(logbuf.Entry{Level: "warn", Module: "core", Message: fmt.Sprintf("token file %s is readable by group/others (chmod 600)", *tokenFile)})
		}
	}

	h := hub.New(store, buf)
	h.Boot(cfg)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           web.New(h, store, buf, version, auth),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
		// no WriteTimeout: the SSE log stream is long-lived
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go store.Watch(ctx, 2*time.Second, func(c config.Config) {
		buf.Add(logbuf.Entry{Level: "info", Module: "core", Message: "config.json changed on disk, applying"})
		h.Apply(c)
	}, func(err error) {
		buf.Add(logbuf.Entry{Level: "error", Module: "core", Message: "config reload: " + err.Error()})
	})

	serveErr := make(chan error, 1)
	if *tlsCert != "" {
		go func() { serveErr <- srv.ListenAndServeTLS(*tlsCert, *tlsKey) }()
		buf.Add(logbuf.Entry{Level: "info", Module: "core", Message: "listening on https://" + cfg.Listen})
	} else {
		go func() { serveErr <- srv.ListenAndServe() }()
		buf.Add(logbuf.Entry{Level: "info", Module: "core", Message: "listening on http://" + cfg.Listen})
	}

	select {
	case <-ctx.Done():
		buf.Add(logbuf.Entry{Level: "info", Module: "core", Message: "shutting down"})
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen %s: %v", cfg.Listen, err)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	h.Shutdown()
}

// readToken reads the API token from a file: a single line, surrounding
// whitespace (including the trailing newline editors add) is trimmed.
func readToken(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", errors.New("token is empty")
	}
	if strings.ContainsAny(tok, " \t\r\n") {
		return "", errors.New("token must be a single line without spaces")
	}
	return tok, nil
}
