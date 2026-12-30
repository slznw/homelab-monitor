// Package api is the contract between the homelab-monitor core and its
// modules. It is the only package a third-party module has to import.
//
// Nothing in this package may import internal packages: modules are built
// separately and the path/type identity must stay identical between core and
// module, otherwise a .so will not load.
package api

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// ContractVersion is bumped on incompatible changes to this package.
// A core of version N loads modules built against version N only.
// 2: Host.Metrics/Rules/Events, api.Metrics, api.Rule, api.Event.
// 3: api.Schema / api.Field (settings form description).
const ContractVersion = 3

// Level is log severity. Values match the strings used by the UI.
type Level string

const (
	LevelDebug Level = "debug"
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
)

// Logger writes into the core ring buffer. It never touches the disk, so a
// noisy module cannot grow the log file without bound.
type Logger interface {
	Debug(msg string, kv ...any)
	Info(msg string, kv ...any)
	Warn(msg string, kv ...any)
	Error(msg string, kv ...any)
}

// Host is the module's handle on the core.
type Host interface {
	// Log returns a logger tagged with the module name.
	Log() Logger
	// Setting returns a module-scoped setting from config.json ("modules" ->
	// "<name>" -> "settings" -> key). Returns "" when unset.
	Setting(key string) string
	// SettingBool parses a setting as a bool and returns def when unset or
	// unparsable.
	SettingBool(key string, def bool) bool
	// Rules returns this module's rules from config.json ("modules" ->
	// "<name>" -> "rules").
	Rules() []Rule
	// Metrics returns the core snapshot of every running module that
	// implements Metrics, keys prefixed with "<module>." (e.g.
	// "system.disk_used_pct"). The snapshot is refreshed at most every 5s.
	Metrics() map[string]float64
	// Events returns core lifecycle events with Seq > after, oldest first.
	// Known kinds: "module_error".
	Events(after uint64) []Event
}

// Metrics is an optional interface a module may implement to publish numeric
// values for alerts and /metrics. Keys are module-local; the core prefixes
// them with "<module>.".
type Metrics interface {
	Metrics() map[string]float64
}

// Field describes one module setting for the UI form. Type is one of:
// string, bool, int, duration, list, secret. Options, when set, turns the
// field into a fixed-choice list.
type Field struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Help    string   `json:"help,omitempty"`
	Type    string   `json:"type"`
	Default string   `json:"default,omitempty"`
	Options []string `json:"options,omitempty"`
}

// Schema is an optional interface a module may implement to describe its
// settings. The core serves it on GET /api/modules/{name}/schema, renders a
// form in the UI and validates PUT /api/config against it (known keys only;
// unknown keys are preserved). The module still reads values through
// Host.Setting / Host.SettingBool.
type Schema interface {
	Settings() []Field
}

// Rule is one alert rule from config.json ("modules" -> "alerts" -> "rules").
// A rule is either a metric condition (Metric + Op + Value, held for For) or a
// core event (Event).
type Rule struct {
	Metric string  `json:"metric,omitempty"`
	Op     string  `json:"op,omitempty"` // > >= < <= == !=
	Value  float64 `json:"value,omitempty"`
	For    string  `json:"for,omitempty"`   // duration the metric condition must hold, e.g. "10m"
	Event  string  `json:"event,omitempty"` // core event kind, e.g. "module_error"
}

// Event is a core lifecycle occurrence modules can alert on.
type Event struct {
	Seq    uint64    `json:"seq"`
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"` // module_error
	Module string    `json:"module,omitempty"`
	Text   string    `json:"text,omitempty"`
}

// Status is the module's self-report, polled by the core.
type Status struct {
	State   string    `json:"state"` // running | stopped | error
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
}

// Row is one line of a dashboard widget.
type Row struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Hint  string `json:"hint,omitempty"` // "", "ok", "warn", "crit"
}

// Widget is a dashboard card.
type Widget struct {
	Title string `json:"title"`
	Rows  []Row  `json:"rows"`
}

// Module is what every module implements, built-in or .so.
//
// Optional interfaces:
//   - Metrics: numeric values for alerts and /metrics.
//   - Schema: settings form description for the UI and config validation.
//
// Lifecycle: Init once, then Start/Stop for every enable/disable cycle, then
// Status/Widget/Routes while running. Routes may be called concurrently and
// must be safe for that. Widget is called on a timer and must return fast or
// it will be dropped from the dashboard.
//
// Routes keys are paths relative to /api/mod/<name>/. The key "panel" is
// special: it must return an HTML fragment that the UI renders inside the
// module card. Any other key is served raw.
type Module interface {
	Name() string
	Description() string
	Init(Host) error
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Status() Status
	Routes() map[string]http.HandlerFunc
	Widget() (Widget, bool)
}

var (
	regMu    sync.Mutex
	builders []func() Module
)

// Register adds a statically linked module builder. Call it from init().
func Register(build func() Module) {
	regMu.Lock()
	defer regMu.Unlock()
	builders = append(builders, build)
}

// All returns the registered builders in registration order.
func All() []func() Module {
	regMu.Lock()
	defer regMu.Unlock()
	out := make([]func() Module, len(builders))
	copy(out, builders)
	return out
}
