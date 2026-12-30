// Command echo-module is the reference hot-loaded module. Build it with:
//
//	CGO_ENABLED=1 go build -buildmode=plugin -o plugins/echo.so ./examples/echo-module
//
// A plugin is package main with an exported symbol:
//
//	var Module = func() api.Module { return &myModule{} }
//
// Everything else is the same as a built-in module.
package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

// Module is the symbol the core looks for. Keep the name and the type.
var Module = func() api.Module { return &echo{} }

type echo struct {
	host  api.Host
	state api.Status
	hits  atomic.Int64
}

func (m *echo) Name() string { return "echo" }
func (m *echo) Description() string {
	return "Reference plugin: widget, panel and a JSON route"
}

func (m *echo) Init(h api.Host) error {
	m.host = h
	return nil
}

func (m *echo) Start(context.Context) error {
	m.state = api.Status{State: "running", Since: time.Now()}
	m.host.Log().Info("started", "greeting", m.host.Setting("greeting"))
	return nil
}

func (m *echo) Stop(context.Context) error {
	m.state = api.Status{State: "stopped", Since: time.Now()}
	return nil
}

func (m *echo) Status() api.Status { return m.state }

func (m *echo) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"ping": func(w http.ResponseWriter, r *http.Request) {
			n := m.hits.Add(1)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			fmt.Fprintf(w, `{"pong":true,"hits":%d}`, n)
		},
		"panel": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w,
				`<p class="muted">greeting: <b>%s</b> · hits: %d</p>`+
					`<button class="btn mini" data-hl-action="/api/mod/echo/ping" data-hl-method="GET">ping</button>`,
				html.EscapeString(m.host.Setting("greeting")), m.hits.Load())
		},
	}
}

// Metrics publishes the ping counter as an example of the optional
// api.Metrics interface (alerts can watch "echo.pings").
func (m *echo) Metrics() map[string]float64 {
	return map[string]float64{"pings": float64(m.hits.Load())}
}

func (m *echo) Widget() (api.Widget, bool) {
	greeting := ""
	if m.host != nil {
		greeting = m.host.Setting("greeting")
	}
	return api.Widget{
		Title: "Echo",
		Rows: []api.Row{
			{Label: "greeting", Value: greeting},
			{Label: "pings", Value: fmt.Sprintf("%d", m.hits.Load())},
		},
	}, true
}
