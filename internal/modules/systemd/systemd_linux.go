//go:build linux

// Package systemd lists and (optionally) controls systemd services through
// the systemctl binary. No dbus dependency: a subprocess only runs when the
// module is enabled, and its output is cached.
package systemd

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func init() { api.Register(func() api.Module { return &Module{} }) }

const (
	listTTL    = 10 * time.Second
	listTimout = 8 * time.Second
	runTimeout = 20 * time.Second
)

// unitRe is deliberately strict: unit names go into an argv and into the
// panel HTML.
var unitRe = regexp.MustCompile(`^[A-Za-z0-9@._:\\-]+$`)

var actions = map[string]bool{"start": true, "stop": true, "restart": true}

// Unit is one row of `systemctl list-units`.
type Unit struct {
	Name        string `json:"name"`
	Load        string `json:"load"`
	Active      string `json:"active"`
	Sub         string `json:"sub"`
	Description string `json:"description"`
}

// Module implements api.Module.
type Module struct {
	mu      sync.Mutex
	host    api.Host
	state   api.Status
	control bool
	allowed map[string]bool

	cache   []Unit
	cacheAt time.Time
	cacheEr string
}

func (m *Module) Name() string { return "systemd" }
func (m *Module) Description() string {
	return "systemd services: list state, optional start/stop/restart for allowlisted units"
}

func (m *Module) Init(h api.Host) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fmt.Errorf("systemctl not found: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.host = h
	m.control = h.SettingBool("allow_control", false)
	m.allowed = parseAllowlist(h.Setting("units"))
	return nil
}

// Settings describes the module's config.json settings for the UI form.
func (m *Module) Settings() []api.Field {
	return []api.Field{
		{Key: "allow_control", Label: "Allow control", Type: "bool", Default: "false",
			Help: "allow start/stop/restart for allowlisted units"},
		{Key: "units", Label: "Allowed units", Type: "list", Default: "",
			Help: "comma-separated unit names, e.g. nginx.service,ssh.service"},
	}
}

func (m *Module) Start(ctx context.Context) error {
	m.mu.Lock()
	m.state = api.Status{State: "running", Since: time.Now()}
	m.cacheAt = time.Time{}
	m.mu.Unlock()

	if m.host != nil {
		m.host.Log().Info("service listed", "control", m.control, "allowlisted", len(m.allowed))
	}
	// Prime the cache so the first dashboard poll has data.
	go func() {
		_, _ = m.units(ctx, true)
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	m.mu.Lock()
	m.state = api.Status{State: "stopped", Since: time.Now()}
	m.mu.Unlock()
	return nil
}

func (m *Module) Status() api.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Module) Widget() (api.Widget, bool) {
	m.mu.Lock()
	units, at := m.cache, m.cacheAt
	m.mu.Unlock()
	if at.IsZero() {
		return api.Widget{}, false
	}

	var active, failed int
	for _, u := range units {
		switch {
		case u.Active == "failed":
			failed++
		case u.Active == "active":
			active++
		}
	}
	hint := "ok"
	if failed > 0 {
		hint = "crit"
	}
	return api.Widget{
		Title: "Services",
		Rows: []api.Row{
			{Label: "Active", Value: fmt.Sprintf("%d / %d", active, len(units))},
			{Label: "Failed", Value: fmt.Sprintf("%d", failed), Hint: hint},
			{Label: "Control", Value: m.controlLabel()},
		},
	}, true
}

func (m *Module) controlLabel() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.control {
		return "disabled"
	}
	if len(m.allowed) == 0 {
		return "no units allowlisted"
	}
	return fmt.Sprintf("%d units", len(m.allowed))
}

// Metrics publishes service counters for alerts and /metrics.
func (m *Module) Metrics() map[string]float64 {
	m.mu.Lock()
	units, at := m.cache, m.cacheAt
	m.mu.Unlock()
	if at.IsZero() {
		return nil
	}
	var active, failed float64
	for _, u := range units {
		switch u.Active {
		case "failed":
			failed++
		case "active":
			active++
		}
	}
	return map[string]float64{
		"units_total":  float64(len(units)),
		"units_active": active,
		"units_failed": failed,
	}
}

func (m *Module) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"units":  m.handleUnits,
		"action": m.handleAction,
		"panel":  m.handlePanel,
	}
}

func (m *Module) handleUnits(w http.ResponseWriter, r *http.Request) {
	units, err := m.units(r.Context(), false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, units)
}

type actionReq struct {
	Unit   string `json:"unit"`
	Action string `json:"action"`
}

func (m *Module) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	var req actionReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	req.Unit = strings.TrimSpace(req.Unit)
	req.Action = strings.TrimSpace(req.Action)

	m.mu.Lock()
	control := m.control
	allowed := m.allowed[req.Unit]
	m.mu.Unlock()

	switch {
	case !control:
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "control disabled: set allow_control=true"})
		return
	case !allowed:
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "unit is not in the allowlist"})
		return
	case !unitRe.MatchString(req.Unit):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid unit name"})
		return
	case !actions[req.Action]:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be start, stop or restart"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), runTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", req.Action, req.Unit).CombinedOutput()
	m.mu.Lock()
	m.cacheAt = time.Time{} // force refresh
	m.mu.Unlock()

	if m.host != nil {
		m.host.Log().Info("action", "unit", req.Unit, "action", req.Action, "err", err != nil)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error(), "output": strings.TrimSpace(string(out))})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "output": strings.TrimSpace(string(out))})
}

func (m *Module) handlePanel(w http.ResponseWriter, r *http.Request) {
	units, err := m.units(r.Context(), false)

	m.mu.Lock()
	control := m.control
	allowed := make(map[string]bool, len(m.allowed))
	for k := range m.allowed {
		allowed[k] = true
	}
	m.mu.Unlock()

	var b strings.Builder
	b.WriteString(`<div class="mpanel">`)
	if !control {
		b.WriteString(`<p class="muted">control disabled вЂ” <code>modules.systemd.settings.allow_control=true</code> plus an allowlist is required to start/stop units</p>`)
	} else if len(allowed) == 0 {
		b.WriteString(`<p class="muted">control enabled but allowlist is empty вЂ” nothing can be touched</p>`)
	}
	if err != nil {
		fmt.Fprintf(&b, `<p class="crit">systemctl: %s</p>`, html.EscapeString(err.Error()))
		b.WriteString(`</div>`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
		return
	}

	b.WriteString(`<table><thead><tr><th>unit</th><th>active</th><th>sub</th><th>description</th><th></th></tr></thead><tbody>`)
	for _, u := range units {
		fmt.Fprintf(&b, `<tr><td>%s</td><td><span class="badge %s">%s</span></td><td>%s</td><td class="muted">%s</td><td class="acts">`,
			html.EscapeString(u.Name), badge(u.Active), html.EscapeString(u.Active),
			html.EscapeString(u.Sub), html.EscapeString(u.Description))
		if control && allowed[u.Name] {
			for _, act := range []string{"restart", "stop", "start"} {
				fmt.Fprintf(&b,
					`<button class="btn mini" data-hl-action="/api/mod/systemd/action" data-hl-method="POST" data-hl-body='{"unit":%q,"action":%q}'>%s</button>`,
					u.Name, act, act)
			}
		}
		b.WriteString(`</td></tr>`)
	}
	b.WriteString(`</tbody></table></div>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

// units returns the service list, cached for listTTL.
func (m *Module) units(ctx context.Context, force bool) ([]Unit, error) {
	m.mu.Lock()
	if !force && time.Since(m.cacheAt) < listTTL {
		units, cerr := m.cache, m.cacheEr
		m.mu.Unlock()
		if cerr != "" {
			return units, fmt.Errorf("%s", cerr)
		}
		return units, nil
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, listTimout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl",
		"list-units", "--type=service", "--all", "--no-pager", "--plain", "--no-legend").Output()

	var units []Unit
	var cacheErr string
	if err != nil {
		cacheErr = err.Error()
	} else {
		units = parseUnitList(out)
	}

	m.mu.Lock()
	m.cache = units
	m.cacheAt = time.Now()
	m.cacheEr = cacheErr
	m.mu.Unlock()

	if err != nil {
		return units, fmt.Errorf("%s", cacheErr)
	}
	return units, nil
}

func parseUnitList(out []byte) []Unit {
	var units []Unit
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || !strings.Contains(f[0], ".") {
			continue
		}
		u := Unit{Name: f[0], Load: f[1], Active: f[2], Sub: f[3]}
		if len(f) > 4 {
			u.Description = strings.Join(f[4:], " ")
		}
		units = append(units, u)
	}
	return units
}

func parseAllowlist(raw string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		part = strings.TrimSpace(part)
		if part != "" && unitRe.MatchString(part) {
			out[part] = true
		}
	}
	return out
}

func badge(active string) string {
	switch active {
	case "active":
		return "ok"
	case "failed":
		return "crit"
	case "activating", "deactivating", "reloading":
		return "warn"
	default:
		return "muted"
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
