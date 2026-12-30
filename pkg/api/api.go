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
const ContractVersion = 1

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
