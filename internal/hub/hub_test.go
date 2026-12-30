package hub

import (
	"context"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/slznw/homelab-monitor/internal/config"
	"github.com/slznw/homelab-monitor/pkg/api"
)

type fakeMod struct {
	name string
	m    map[string]float64
}

func (f *fakeMod) Name() string                        { return f.name }
func (f *fakeMod) Description() string                 { return "fake" }
func (f *fakeMod) Init(api.Host) error                 { return nil }
func (f *fakeMod) Start(context.Context) error         { return nil }
func (f *fakeMod) Stop(context.Context) error          { return nil }
func (f *fakeMod) Status() api.Status                  { return api.Status{State: "running"} }
func (f *fakeMod) Routes() map[string]http.HandlerFunc { return nil }
func (f *fakeMod) Widget() (api.Widget, bool)          { return api.Widget{}, false }
func (f *fakeMod) Metrics() map[string]float64         { return f.m }

func TestEventRingWrap(t *testing.T) {
	h := &Hub{eventRing: make([]api.Event, 3)}
	for i := 0; i < 5; i++ {
		h.emitEvent("module_error", "m", "x")
	}
	all := h.events(0)
	if len(all) != 3 || all[0].Seq != 3 || all[2].Seq != 5 {
		t.Fatalf("ring wrap: %+v", all)
	}
	part := h.events(3)
	if len(part) != 2 || part[0].Seq != 4 || part[1].Seq != 5 {
		t.Fatalf("after=3: %+v", part)
	}
	if none := h.events(5); len(none) != 0 {
		t.Fatalf("after=5: %+v", none)
	}
}

func TestMetricsSnapshotPrefixAndFilter(t *testing.T) {
	h := &Hub{insts: map[string]*Instance{}, files: map[string]string{}}
	in := h.add(&fakeMod{name: "fake", m: map[string]float64{"cpu": 42, "nan": math.NaN(), "inf": math.Inf(1)}}, "builtin")
	in.mu.Lock()
	in.state = "running"
	in.mu.Unlock()

	snap := h.metricsSnapshot()
	if snap["fake.cpu"] != 42 {
		t.Fatalf("missing prefix key: %+v", snap)
	}
	if _, ok := snap["fake.nan"]; ok {
		t.Fatalf("NaN leaked: %+v", snap)
	}
	if _, ok := snap["fake.inf"]; ok {
		t.Fatalf("Inf leaked: %+v", snap)
	}

	// stopped modules disappear from the next snapshot
	in.mu.Lock()
	in.state = "stopped"
	in.mu.Unlock()
	h.metricsMu.Lock()
	h.metricsAt = time.Time{}
	h.metricsMu.Unlock()
	if _, ok := h.metricsSnapshot()["fake.cpu"]; ok {
		t.Fatalf("stopped module still in snapshot")
	}
}

func TestSettingsHashCoversRules(t *testing.T) {
	a := settingsHash(config.Module{Enabled: true, Rules: []api.Rule{{Metric: "x", Op: ">", Value: 1}}})
	b := settingsHash(config.Module{Enabled: true, Rules: []api.Rule{{Metric: "x", Op: ">", Value: 2}}})
	if a == b {
		t.Fatalf("rules change did not change the hash")
	}
}

type schemaMod struct {
	fakeMod
	fields []api.Field
}

func (s *schemaMod) Settings() []api.Field { return s.fields }

func TestHubSchema(t *testing.T) {
	h := &Hub{insts: map[string]*Instance{}, files: map[string]string{}}
	fields := []api.Field{{Key: "x", Type: "int"}}
	h.add(&schemaMod{fakeMod: fakeMod{name: "withschema"}, fields: fields}, "builtin")
	h.add(&fakeMod{name: "noschema"}, "builtin")

	got, ok := h.Schema("withschema")
	if !ok || len(got) != 1 || got[0].Key != "x" {
		t.Fatalf("Schema(withschema) = %+v, %v", got, ok)
	}
	if _, ok := h.Schema("noschema"); ok {
		t.Fatal("module without schema reported ok")
	}
	if _, ok := h.Schema("missing"); ok {
		t.Fatal("missing module reported ok")
	}

	infos := h.Infos()
	for _, in := range infos {
		switch in.Name {
		case "withschema":
			if !in.HasSchema {
				t.Fatal("withschema: has_schema = false")
			}
		case "noschema":
			if in.HasSchema {
				t.Fatal("noschema: has_schema = true")
			}
		}
	}
}
