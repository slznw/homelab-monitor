package alerts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func newTestModule(rules []api.Rule, repeat time.Duration) *Module {
	return &Module{
		rules:    buildRules(rules),
		sent:     map[string]time.Time{},
		cfg:      settings{repeat: repeat},
		hostname: "testhost",
		client:   &http.Client{Timeout: time.Second},
	}
}

func TestCompare(t *testing.T) {
	cases := []struct {
		v    float64
		op   string
		x    float64
		want bool
	}{
		{95, ">", 90, true},
		{90, ">", 90, false},
		{90, ">=", 90, true},
		{89, "<", 90, true},
		{90, "<=", 90, true},
		{90, "==", 90, true},
		{91, "!=", 90, true},
		{90, "~", 90, false},
	}
	for _, c := range cases {
		if got := compare(c.v, c.op, c.x); got != c.want {
			t.Errorf("compare(%v %s %v) = %v, want %v", c.v, c.op, c.x, got, c.want)
		}
	}
}

func TestBuildRulesValidation(t *testing.T) {
	rules := buildRules([]api.Rule{
		{Metric: "system.disk_used_pct", Op: ">", Value: 90, For: "10m"}, // 0 valid
		{Metric: "system.cpu_percent", Op: "~", Value: 1},                // 1 bad op
		{Metric: "x", Op: ">", Value: 1, For: "banana"},                  // 2 bad for
		{Event: "module_error", Metric: "x"},                             // 3 both
		{},                                                               // 4 empty
		{Event: "module_error", For: "-1s"},                              // 5 valid, for ignored
	})
	if !rules[0].Valid || rules[0].forDur != 10*time.Minute {
		t.Fatalf("rule 0: %+v", rules[0])
	}
	for _, i := range []int{1, 2, 3, 4} {
		if rules[i].Valid {
			t.Fatalf("rule %d should be invalid: %+v", i, rules[i])
		}
		if rules[i].Error == "" {
			t.Fatalf("rule %d: empty error", i)
		}
	}
	if !rules[5].Valid {
		t.Fatalf("event rule should be valid regardless of for: %+v", rules[5])
	}
}

func TestMetricHoldFireAndRepeat(t *testing.T) {
	m := newTestModule([]api.Rule{
		{Metric: "system.disk_used_pct", Op: ">", Value: 90, For: "10m"},
	}, 30*time.Minute)

	t0 := time.Unix(1_700_000_000, 0).UTC()
	high := map[string]float64{"system.disk_used_pct": 95}
	low := map[string]float64{"system.disk_used_pct": 80}

	// below threshold: nothing, not pending
	if n := m.evaluate(t0, low, nil); len(n) != 0 {
		t.Fatalf("below threshold fired: %+v", n)
	}
	if rs := m.rules[0]; rs.Firing || !rs.PendingSince.IsZero() {
		t.Fatalf("below threshold left state: %+v", rs)
	}

	// crosses threshold: pending, no notice before hold expires
	if n := m.evaluate(t0, high, nil); len(n) != 0 {
		t.Fatalf("fired too early: %+v", n)
	}
	if n := m.evaluate(t0.Add(9*time.Minute), high, nil); len(n) != 0 {
		t.Fatalf("fired before for=10m: %+v", n)
	}
	if !m.rules[0].Firing {
		// not yet, should become firing at 10m below
	}

	// 10m reached -> fire once
	n := m.evaluate(t0.Add(10*time.Minute), high, nil)
	if len(n) != 1 || n[0].Kind != "metric" || n[0].Value != 95 {
		t.Fatalf("expected one metric notice, got %+v", n)
	}
	if !m.rules[0].Firing {
		t.Fatalf("rule should be firing")
	}
	if !strings.Contains(n[0].Message, "system.disk_used_pct = 95.00") {
		t.Fatalf("message: %q", n[0].Message)
	}

	// still firing inside repeat window -> silent
	if n := m.evaluate(t0.Add(25*time.Minute), high, nil); len(n) != 0 {
		t.Fatalf("re-notified inside window: %+v", n)
	}
	// repeat window (30m since last send at +10m) -> notify again at +40m
	if n := m.evaluate(t0.Add(40*time.Minute), high, nil); len(n) != 1 {
		t.Fatalf("expected repeat notice at +40m, got %+v", n)
	}

	// recovers -> resets firing
	if n := m.evaluate(t0.Add(41*time.Minute), low, nil); len(n) != 0 {
		t.Fatalf("recovery produced notice: %+v", n)
	}
	if m.rules[0].Firing || !m.rules[0].PendingSince.IsZero() {
		t.Fatalf("recovery did not reset state: %+v", m.rules[0])
	}

	// flaps back within the dedup window: pending restarts, no immediate notice
	if n := m.evaluate(t0.Add(45*time.Minute), high, nil); len(n) != 0 {
		t.Fatalf("premature notice: %+v", n)
	}
	t55 := t0.Add(55 * time.Minute) // hold satisfied, but only 15m since last send -> deduped
	if n := m.evaluate(t55, high, nil); len(n) != 0 {
		t.Fatalf("dedup window violated: %+v", n)
	}
	if !m.rules[0].Firing {
		t.Fatalf("dedup should still mark rule firing")
	}
	// at +70m the 30m window since +40m has passed -> notify
	if n := m.evaluate(t0.Add(70*time.Minute), high, nil); len(n) != 1 {
		t.Fatalf("expected notice after dedup window, got %+v", n)
	}
}

func TestMetricMissingResets(t *testing.T) {
	m := newTestModule([]api.Rule{
		{Metric: "system.mem_used_pct", Op: ">", Value: 50, For: "0s"},
	}, time.Minute)
	t0 := time.Unix(1_700_000_000, 0).UTC()

	if n := m.evaluate(t0, map[string]float64{"system.mem_used_pct": 60}, nil); len(n) != 1 {
		t.Fatalf("want notice, got %+v", n)
	}
	// metric disappears (module stopped): condition is false, firing resets
	if n := m.evaluate(t0.Add(time.Second), map[string]float64{}, nil); len(n) != 0 {
		t.Fatalf("unexpected notice: %+v", n)
	}
	if m.rules[0].Firing || m.rules[0].HasValue {
		t.Fatalf("state not reset: %+v", m.rules[0])
	}
}

func TestEventRuleDedupPerModule(t *testing.T) {
	m := newTestModule([]api.Rule{{Event: "module_error"}}, 30*time.Minute)
	t0 := time.Unix(1_700_000_000, 0).UTC()

	ev := api.Event{Seq: 1, Time: t0, Kind: "module_error", Module: "system", Text: "boom"}
	n := m.evaluate(t0, nil, []api.Event{ev})
	if len(n) != 1 || n[0].Kind != "event" || n[0].Subject != "system" {
		t.Fatalf("event notice: %+v", n)
	}
	if !strings.Contains(n[0].Message, "module_error (system): boom") {
		t.Fatalf("message: %q", n[0].Message)
	}

	// same module error again within the window: deduped
	if n := m.evaluate(t0.Add(5*time.Minute), nil, []api.Event{{Seq: 2, Kind: "module_error", Module: "system"}}); len(n) != 0 {
		t.Fatalf("dedup failed: %+v", n)
	}
	// a different module is a different subject: fires
	if n := m.evaluate(t0.Add(6*time.Minute), nil, []api.Event{{Seq: 3, Kind: "module_error", Module: "storage"}}); len(n) != 1 {
		t.Fatalf("other module should fire: %+v", n)
	}
	// unrelated event kind: ignored
	if n := m.evaluate(t0.Add(7*time.Minute), nil, []api.Event{{Seq: 4, Kind: "other"}}); len(n) != 0 {
		t.Fatalf("unrelated event fired: %+v", n)
	}
	// same module again after the window: fires
	if n := m.evaluate(t0.Add(31*time.Minute), nil, []api.Event{{Seq: 5, Kind: "module_error", Module: "system"}}); len(n) != 1 {
		t.Fatalf("expected refire after window: %+v", n)
	}
}

func TestDeliverWebhookNtfyTelegram(t *testing.T) {
	type hit struct {
		path string
		ct   string
		body string
	}
	var (
		mu   sync.Mutex
		hits []hit
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits = append(hits, hit{path: r.URL.Path, ct: r.Header.Get("Content-Type"), body: string(b)})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	r := api.Rule{Metric: "system.disk_used_pct", Op: ">", Value: 90, For: "10m"}
	n := notice{
		Time: time.Unix(1, 0).UTC(), Kind: "metric", Rule: &r, Host: "h",
		Subject: "system.disk_used_pct", Value: 95, HasValue: true,
		Message: "homelab-monitor: system.disk_used_pct = 95.00 (> 90 for 10m)",
	}

	m := &Module{
		client:   srv.Client(),
		hostname: "h",
		cfg: settings{
			webhook: srv.URL + "/hook",
			ntfy:    srv.URL + "/topic",
			tgToken: "tok",
			tgChat:  "42",
			tgAPI:   srv.URL,
			repeat:  time.Minute,
		},
	}
	m.deliver(context.Background(), n)

	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 3 {
		t.Fatalf("expected 3 hits, got %d: %+v", len(hits), hits)
	}

	wh := hits[0]
	if wh.path != "/hook" || !strings.HasPrefix(wh.ct, "application/json") {
		t.Fatalf("webhook hit: %+v", wh)
	}
	var got notice
	if err := json.Unmarshal([]byte(wh.body), &got); err != nil {
		t.Fatalf("webhook body is not json: %v: %s", err, wh.body)
	}
	if got.Kind != "metric" || got.Subject != "system.disk_used_pct" || got.Value != 95 {
		t.Fatalf("webhook payload: %+v", got)
	}

	nt := hits[1]
	if nt.path != "/topic" || !strings.HasPrefix(nt.ct, "text/plain") || nt.body != n.Message {
		t.Fatalf("ntfy hit: %+v", nt)
	}

	tg := hits[2]
	if tg.path != "/bottok/sendMessage" {
		t.Fatalf("telegram path: %+v", tg)
	}
	var tgBody map[string]any
	if err := json.Unmarshal([]byte(tg.body), &tgBody); err != nil {
		t.Fatalf("telegram body: %v", err)
	}
	if tgBody["chat_id"] != "42" || tgBody["text"] != n.Message {
		t.Fatalf("telegram payload: %+v", tgBody)
	}
	if m.lastErr != "" {
		t.Fatalf("lastErr: %s", m.lastErr)
	}
	if m.lastSent.IsZero() {
		t.Fatalf("lastSent not recorded")
	}
}

func TestDeliverNoChannels(t *testing.T) {
	m := &Module{client: &http.Client{Timeout: time.Second}}
	m.deliver(context.Background(), notice{Kind: "test", Message: "x"})
	if !strings.Contains(m.lastErr, "no delivery channels") {
		t.Fatalf("lastErr = %q", m.lastErr)
	}
}

func TestDeliverHTTPErrorRecorded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	m := &Module{
		client: srv.Client(),
		cfg:    settings{webhook: srv.URL, repeat: time.Minute},
	}
	// call sendOnce directly to avoid the retry backoff in tests
	err := m.sendOnce(context.Background(), target{name: "webhook", kind: "webhook", url: srv.URL}, notice{Kind: "test", Message: "x"})
	if err == nil || !strings.Contains(err.Error(), "http 500") {
		t.Fatalf("expected http 500 error, got %v", err)
	}
}
