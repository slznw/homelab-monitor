// Package alerts evaluates alert rules on the core metrics snapshot and core
// lifecycle events, and delivers notifications to a generic JSON webhook,
// ntfy or Telegram Bot API. It never reaches into other modules: values come
// from api.Metrics through Host.Metrics, events from Host.Events.
package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func init() { api.Register(func() api.Module { return &Module{} }) }

const (
	pollEvery     = 5 * time.Second
	sendTimeout   = 10 * time.Second
	sendAttempts  = 4
	queueLen      = 32
	defaultRepeat = 30 * time.Minute
	defaultAPI    = "https://api.telegram.org"
)

// RuleState is one configured rule plus its live evaluation state.
type RuleState struct {
	Index int `json:"index"`
	api.Rule
	Valid        bool      `json:"valid"`
	Error        string    `json:"error,omitempty"`
	PendingSince time.Time `json:"pending_since,omitempty"`
	Firing       bool      `json:"firing"`
	HasValue     bool      `json:"has_value"`
	LastValue    float64   `json:"last_value,omitempty"`
	LastSent     time.Time `json:"last_sent,omitempty"`
	forDur       time.Duration
}

// notice is one notification. It is the JSON payload of the generic webhook.
type notice struct {
	Time     time.Time `json:"time"`
	Host     string    `json:"host,omitempty"`
	Kind     string    `json:"kind"` // metric | event | test
	Rule     *api.Rule `json:"rule,omitempty"`
	Subject  string    `json:"subject,omitempty"`
	Value    float64   `json:"value,omitempty"`
	HasValue bool      `json:"has_value,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Message  string    `json:"message"`
}

type target struct {
	name  string
	kind  string // webhook | ntfy | telegram
	url   string // webhook URL, ntfy URL or telegram API base
	token string
	chat  string
}

type settings struct {
	webhook string
	ntfy    string
	tgToken string
	tgChat  string
	tgAPI   string
	repeat  time.Duration
}

// Module implements api.Module.
type Module struct {
	mu     sync.Mutex
	host   api.Host
	state  api.Status
	client *http.Client

	cfg      settings
	rules    []*RuleState
	sent     map[string]time.Time
	lastSeq  uint64
	lastSent time.Time
	lastErr  string
	queue    chan notice
	hostname string
}

func (m *Module) Name() string { return "alerts" }
func (m *Module) Description() string {
	return "Alert rules on metrics and module events, delivered to webhook / ntfy / Telegram"
}

func (m *Module) Init(h api.Host) error {
	m.mu.Lock()
	m.host = h
	m.client = &http.Client{Timeout: sendTimeout}
	m.mu.Unlock()
	return nil
}

// Settings describes the module's config.json settings for the UI form.
func (m *Module) Settings() []api.Field {
	return []api.Field{
		{Key: "webhook_url", Label: "Webhook URL", Type: "string",
			Help: "generic webhook: JSON payload POSTed on every alert"},
		{Key: "ntfy_url", Label: "ntfy URL", Type: "string",
			Help: "topic URL, e.g. https://ntfy.sh/homelab-alerts"},
		{Key: "telegram_token", Label: "Telegram bot token", Type: "secret",
			Help: "Token from @BotFather"},
		{Key: "telegram_chat_id", Label: "Telegram chat id", Type: "string",
			Help: "target chat; needs telegram_token"},
		{Key: "telegram_api", Label: "Telegram API base", Type: "string", Default: "https://api.telegram.org",
			Help: "change only for a self-hosted Bot API server"},
		{Key: "repeat_after", Label: "Repeat after", Type: "duration", Default: "30m",
			Help: "dedup window: the same alert is sent at most once per window"},
	}
}

func (m *Module) Start(ctx context.Context) error {
	h := m.host

	var cfg settings
	var rawRules []api.Rule
	if h != nil {
		cfg = settings{
			webhook: strings.TrimSpace(h.Setting("webhook_url")),
			ntfy:    strings.TrimSpace(h.Setting("ntfy_url")),
			tgToken: strings.TrimSpace(h.Setting("telegram_token")),
			tgChat:  strings.TrimSpace(h.Setting("telegram_chat_id")),
			tgAPI:   strings.TrimSpace(h.Setting("telegram_api")),
		}
		if d, err := time.ParseDuration(strings.TrimSpace(h.Setting("repeat_after"))); err == nil && d > 0 {
			cfg.repeat = d
		}
		rawRules = h.Rules()
	}
	if cfg.repeat <= 0 {
		cfg.repeat = defaultRepeat
	}
	if cfg.tgAPI == "" {
		cfg.tgAPI = defaultAPI
	}

	rules := buildRules(rawRules)
	hostname, _ := os.Hostname()

	// Events that happened before this start are history, not news.
	var baseline uint64
	if h != nil {
		for _, ev := range h.Events(0) {
			if ev.Seq > baseline {
				baseline = ev.Seq
			}
		}
	}

	m.mu.Lock()
	m.cfg = cfg
	m.rules = rules
	m.sent = make(map[string]time.Time, len(rules))
	m.lastSeq = baseline
	m.lastSent = time.Time{}
	m.lastErr = ""
	m.hostname = hostname
	m.queue = make(chan notice, queueLen)
	q := m.queue
	m.state = api.Status{State: "running", Since: time.Now()}
	m.mu.Unlock()

	for _, rs := range rules {
		if !rs.Valid && h != nil {
			h.Log().Warn("invalid alert rule ignored", "index", rs.Index, "err", rs.Error)
		}
	}
	if h != nil {
		h.Log().Info("alerts started", "rules", len(rules), "channels", strings.Join(channelsOf(cfg), ","))
	}

	go m.sender(ctx, q)
	go m.loop(ctx)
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

func (m *Module) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"status": func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, m.snapshot()) },
		"test":   m.handleTest,
		"panel":  m.handlePanel,
	}
}

func (m *Module) Widget() (api.Widget, bool) {
	m.mu.Lock()
	if m.state.State != "running" {
		m.mu.Unlock()
		return api.Widget{}, false
	}
	rules := make([]RuleState, 0, len(m.rules))
	for _, rs := range m.rules {
		rules = append(rules, *rs)
	}
	channels := channelsOf(m.cfg)
	lastSent := m.lastSent
	m.mu.Unlock()

	valid, firing := 0, 0
	for _, rs := range rules {
		if rs.Valid {
			valid++
		}
		if rs.Firing {
			firing++
		}
	}
	firingHint := ""
	if firing > 0 {
		firingHint = "crit"
	}
	ch, chHint := "none", "warn"
	if len(channels) > 0 {
		ch, chHint = strings.Join(channels, ", "), ""
	}
	return api.Widget{Title: "Alerts", Rows: []api.Row{
		{Label: "Rules", Value: fmt.Sprintf("%d valid / %d", valid, len(rules))},
		{Label: "Firing", Value: fmt.Sprintf("%d", firing), Hint: firingHint},
		{Label: "Channels", Value: ch, Hint: chHint},
		{Label: "Last sent", Value: fmtLastSent(lastSent)},
	}}, true
}

// --- evaluation loop --------------------------------------------------------

func (m *Module) loop(ctx context.Context) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	m.tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.tick()
		}
	}
}

func (m *Module) tick() {
	h := m.host
	if h == nil {
		return
	}
	now := time.Now()
	snap := h.Metrics()

	m.mu.Lock()
	events := h.Events(m.lastSeq)
	for _, ev := range events {
		if ev.Seq > m.lastSeq {
			m.lastSeq = ev.Seq
		}
	}
	notices := m.evaluate(now, snap, events)
	q := m.queue
	m.mu.Unlock()

	for _, n := range notices {
		if q == nil {
			return
		}
		select {
		case q <- n:
		default:
			h.Log().Warn("alert queue full, dropping", "subject", n.Subject, "message", n.Message)
		}
	}
}

// evaluate advances every rule to time now and returns the notices to send.
// Caller must hold m.mu.
func (m *Module) evaluate(now time.Time, snap map[string]float64, events []api.Event) []notice {
	var out []notice

	for _, rs := range m.rules {
		if !rs.Valid || rs.Rule.Event != "" {
			continue
		}
		v, ok := snap[rs.Rule.Metric]
		rs.HasValue = ok
		if ok {
			rs.LastValue = v
		}
		if !ok || !compare(v, rs.Rule.Op, rs.Rule.Value) {
			rs.PendingSince = time.Time{}
			rs.Firing = false
			continue
		}
		if rs.PendingSince.IsZero() {
			rs.PendingSince = now
		}
		if now.Sub(rs.PendingSince) < rs.forDur {
			continue
		}

		key := m.dedupKey(rs, "metric")
		if !rs.Firing {
			rs.Firing = true
			if t, seen := m.sent[key]; seen && now.Sub(t) < m.cfg.repeat {
				rs.LastSent = t
				continue
			}
			m.sent[key] = now
			rs.LastSent = now
			out = append(out, m.metricNotice(rs, v, now))
			continue
		}
		// still firing: re-notify once per repeat window
		if now.Sub(rs.LastSent) < m.cfg.repeat {
			continue
		}
		m.sent[key] = now
		rs.LastSent = now
		out = append(out, m.metricNotice(rs, v, now))
	}

	for _, ev := range events {
		for _, rs := range m.rules {
			if !rs.Valid || rs.Rule.Event == "" || rs.Rule.Event != ev.Kind {
				continue
			}
			key := m.dedupKey(rs, "event:"+ev.Module)
			if t, seen := m.sent[key]; seen && now.Sub(t) < m.cfg.repeat {
				continue
			}
			m.sent[key] = now
			rs.LastSent = now
			out = append(out, m.eventNotice(rs, ev, now))
		}
	}
	return out
}

func (m *Module) dedupKey(rs *RuleState, subject string) string {
	return fmt.Sprintf("%d|%s", rs.Index, subject)
}

func (m *Module) metricNotice(rs *RuleState, v float64, now time.Time) notice {
	r := rs.Rule
	n := notice{
		Time: now, Host: m.hostname, Kind: "metric", Rule: &r,
		Subject: r.Metric, Value: v, HasValue: true,
	}
	n.Message = fmt.Sprintf("homelab-monitor: %s = %.2f (%s %g%s)",
		r.Metric, v, r.Op, r.Value, forSuffix(r.For))
	return n
}

func (m *Module) eventNotice(rs *RuleState, ev api.Event, now time.Time) notice {
	r := rs.Rule
	n := notice{
		Time: now, Host: m.hostname, Kind: "event", Rule: &r,
		Subject: ev.Module, Detail: ev.Text,
	}
	n.Message = "homelab-monitor: event " + ev.Kind
	if ev.Module != "" {
		n.Message += " (" + ev.Module + ")"
	}
	if ev.Text != "" {
		n.Message += ": " + ev.Text
	}
	return n
}

func buildRules(raw []api.Rule) []*RuleState {
	out := make([]*RuleState, 0, len(raw))
	for i, r := range raw {
		r.For = strings.TrimSpace(r.For)
		r.Metric = strings.TrimSpace(r.Metric)
		r.Event = strings.TrimSpace(r.Event)
		rs := &RuleState{Index: i, Rule: r, Valid: true}
		switch {
		case r.Event != "" && r.Metric != "":
			rs.Valid = false
			rs.Error = "event and metric are mutually exclusive"
		case r.Event != "":
			// event rules fire immediately; for is ignored
		case r.Metric != "":
			switch r.Op {
			case ">", ">=", "<", "<=", "==", "!=":
			default:
				rs.Valid = false
				rs.Error = "op must be one of > >= < <= == !="
			}
			if rs.Valid {
				d, err := parseFor(r.For)
				if err != nil {
					rs.Valid = false
					rs.Error = err.Error()
				} else {
					rs.forDur = d
				}
			}
		default:
			rs.Valid = false
			rs.Error = "rule needs metric or event"
		}
		out = append(out, rs)
	}
	return out
}

func parseFor(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("for: %v", err)
	}
	if d < 0 {
		return 0, fmt.Errorf("for must not be negative")
	}
	return d, nil
}

func compare(v float64, op string, x float64) bool {
	switch op {
	case ">":
		return v > x
	case ">=":
		return v >= x
	case "<":
		return v < x
	case "<=":
		return v <= x
	case "==":
		return v == x
	case "!=":
		return v != x
	}
	return false
}

func forSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " for " + s
}

// --- delivery ---------------------------------------------------------------

func (m *Module) sender(ctx context.Context, q <-chan notice) {
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-q:
			m.deliver(ctx, n)
		}
	}
}

func (m *Module) deliver(ctx context.Context, n notice) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()

	targets := targetsOf(cfg)
	if len(targets) == 0 {
		m.recordResult("", fmt.Errorf("no delivery channels configured"), n)
		return
	}
	for _, t := range targets {
		err := m.sendWithRetry(ctx, t, n)
		m.recordResult(t.name, err, n)
	}
}

func channelsOf(c settings) []string {
	out := make([]string, 0, 3)
	if c.webhook != "" {
		out = append(out, "webhook")
	}
	if c.ntfy != "" {
		out = append(out, "ntfy")
	}
	if c.tgToken != "" && c.tgChat != "" {
		out = append(out, "telegram")
	}
	return out
}

func targetsOf(c settings) []target {
	var out []target
	if c.webhook != "" {
		out = append(out, target{name: "webhook", kind: "webhook", url: c.webhook})
	}
	if c.ntfy != "" {
		out = append(out, target{name: "ntfy", kind: "ntfy", url: c.ntfy})
	}
	if c.tgToken != "" && c.tgChat != "" {
		out = append(out, target{name: "telegram", kind: "telegram", url: c.tgAPI, token: c.tgToken, chat: c.tgChat})
	}
	return out
}

func (m *Module) sendWithRetry(ctx context.Context, t target, n notice) error {
	delay := 500 * time.Millisecond
	var lastErr error
	for attempt := 1; attempt <= sendAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := m.sendOnce(ctx, t, n)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == sendAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
	}
	return lastErr
}

func (m *Module) sendOnce(ctx context.Context, t target, n notice) error {
	cctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	client := m.client
	if client == nil {
		client = &http.Client{Timeout: sendTimeout}
	}

	switch t.kind {
	case "ntfy":
		return post(cctx, client, t.url, map[string]string{
			"Content-Type": "text/plain; charset=utf-8",
			"Title":        "homelab-monitor",
		}, []byte(n.Message))
	case "telegram":
		body, _ := json.Marshal(map[string]any{
			"chat_id":                  t.chat,
			"text":                     n.Message,
			"disable_web_page_preview": true,
		})
		endpoint := strings.TrimRight(t.url, "/") + "/bot" + url.PathEscape(t.token) + "/sendMessage"
		return post(cctx, client, endpoint, map[string]string{"Content-Type": "application/json"}, body)
	default: // generic webhook: the notice struct as JSON
		body, err := json.Marshal(n)
		if err != nil {
			return err
		}
		return post(cctx, client, t.url, map[string]string{"Content-Type": "application/json"}, body)
	}
}

func post(ctx context.Context, client *http.Client, endpoint string, headers map[string]string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "homelab-monitor")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (m *Module) recordResult(channel string, err error, n notice) {
	m.mu.Lock()
	if err == nil {
		m.lastSent = time.Now()
		m.lastErr = ""
	} else if channel == "" {
		m.lastErr = err.Error()
	} else {
		m.lastErr = channel + ": " + err.Error()
	}
	m.mu.Unlock()

	h := m.host
	if h == nil {
		return
	}
	if err != nil {
		h.Log().Error("delivery failed", "channel", channel, "err", err.Error(), "message", n.Message)
		return
	}
	h.Log().Info("alert sent", "channel", channel, "message", n.Message)
}

// --- status / panel ---------------------------------------------------------

type statusOut struct {
	At          time.Time   `json:"at"`
	Channels    []string    `json:"channels"`
	RepeatAfter string      `json:"repeat_after"`
	Rules       []RuleState `json:"rules"`
	LastSent    time.Time   `json:"last_sent,omitempty"`
	LastError   string      `json:"last_error,omitempty"`
	Queued      int         `json:"queued"`
}

func (m *Module) snapshot() statusOut {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := statusOut{
		At:          time.Now(),
		Channels:    channelsOf(m.cfg),
		RepeatAfter: m.cfg.repeat.String(),
		LastSent:    m.lastSent,
		LastError:   m.lastErr,
		Queued:      len(m.queue),
	}
	for _, rs := range m.rules {
		out.Rules = append(out.Rules, *rs)
	}
	if out.Rules == nil {
		out.Rules = []RuleState{}
	}
	return out
}

func (m *Module) handleTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	m.mu.Lock()
	cfg, q := m.cfg, m.queue
	hostname := m.hostname
	m.mu.Unlock()

	if len(targetsOf(cfg)) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "no channels configured: set webhook_url, ntfy_url or telegram_token + telegram_chat_id",
		})
		return
	}
	if q == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "alerts module is not running"})
		return
	}
	n := notice{Time: time.Now(), Host: hostname, Kind: "test", Message: "homelab-monitor: test notification"}
	select {
	case q <- n:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channels": channelsOf(cfg)})
	default:
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "delivery queue is full"})
	}
}

func (m *Module) handlePanel(w http.ResponseWriter, r *http.Request) {
	st := m.snapshot()
	channels := "none configured"
	if len(st.Channels) > 0 {
		channels = strings.Join(st.Channels, ", ")
	}

	var b strings.Builder
	b.WriteString(`<div class="mpanel">`)
	b.WriteString(`<div class="kv">`)
	fmt.Fprintf(&b, `<div class="kvr"><span>channels</span><b>%s</b></div>`, html.EscapeString(channels))
	fmt.Fprintf(&b, `<div class="kvr"><span>repeat after</span><b>%s</b></div>`, html.EscapeString(st.RepeatAfter))
	fmt.Fprintf(&b, `<div class="kvr"><span>last sent</span><b>%s</b></div>`, html.EscapeString(fmtLastSent(st.LastSent)))
	if st.LastError != "" {
		fmt.Fprintf(&b, `<div class="kvr"><span>last error</span><b class="crit">%s</b></div>`, html.EscapeString(st.LastError))
	}
	b.WriteString(`</div>`)
	b.WriteString(`<div class="actions" style="margin:8px 0">`)
	b.WriteString(`<button class="btn mini" data-hl-action="/api/mod/alerts/test" data-hl-method="POST">send test</button>`)
	b.WriteString(`</div>`)

	if len(st.Rules) == 0 {
		b.WriteString(`<p class="muted">no rules — add them to modules.alerts.rules in config.json</p>`)
	} else {
		b.WriteString(`<table><thead><tr><th>rule</th><th>for</th><th>state</th><th>value</th><th>last sent</th></tr></thead><tbody>`)
		for _, rs := range st.Rules {
			ruleTxt := "event " + rs.Rule.Event
			if rs.Rule.Event == "" {
				ruleTxt = fmt.Sprintf("%s %s %g", rs.Rule.Metric, rs.Rule.Op, rs.Rule.Value)
			}
			state, hint := ruleStatus(rs)
			val := "-"
			if rs.HasValue {
				val = fmt.Sprintf("%.2f", rs.LastValue)
			}
			fmt.Fprintf(&b, `<tr><td>%s</td><td>%s</td><td><span class="badge %s">%s</span> %s</td><td>%s</td><td>%s</td></tr>`,
				html.EscapeString(ruleTxt), html.EscapeString(rs.Rule.For), hint, html.EscapeString(state),
				html.EscapeString(rs.Error), val, html.EscapeString(fmtLastSent(rs.LastSent)))
		}
		b.WriteString(`</tbody></table>`)
	}
	b.WriteString(`<p class="muted">raw: <code>/api/mod/alerts/status</code></p></div>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

func ruleStatus(rs RuleState) (string, string) {
	switch {
	case !rs.Valid:
		return "invalid", "crit"
	case rs.Rule.Event != "":
		return "armed", "muted"
	case rs.Firing:
		return "firing", "crit"
	case !rs.PendingSince.IsZero():
		return "pending", "warn"
	default:
		return "ok", "ok"
	}
}

func fmtLastSent(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
