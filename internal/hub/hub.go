// Package hub owns every module instance: built-in ones registered through
// api.Register and hot-loaded ones from plugins_dir.
package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/slznw/homelab-monitor/internal/config"
	"github.com/slznw/homelab-monitor/internal/logbuf"
	"github.com/slznw/homelab-monitor/pkg/api"
)

const (
	callTimeout   = 10 * time.Second
	widgetTimeout = 3 * time.Second

	eventRingCap = 256
	metricsTTL   = 5 * time.Second
)

// Info is the JSON shape of one module for /api/modules and the UI.
type Info struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Source      string    `json:"source"`
	Enabled     bool      `json:"enabled"`
	State       string    `json:"state"`
	Message     string    `json:"message,omitempty"`
	Since       time.Time `json:"since"`
	HasPanel    bool      `json:"has_panel"`
	HasSchema   bool      `json:"has_schema"`
}

// WidgetOut is a dashboard card tagged with its module.
type WidgetOut struct {
	Module string    `json:"module"`
	Title  string    `json:"title"`
	Rows   []api.Row `json:"rows"`
}

// Instance is one module plus its lifecycle state.
type Instance struct {
	Name   string
	Desc   string
	Source string

	module api.Module
	host   *host
	hub    *Hub
	log    *logbuf.Buffer

	mu      sync.Mutex
	enabled bool
	inited  bool
	state   string // stopped | running | error
	msg     string
	since   time.Time
	hash    string
	cancel  context.CancelFunc
	routes  map[string]http.HandlerFunc
}

// Hub wires config, log and modules together.
type Hub struct {
	store *config.Store
	log   *logbuf.Buffer

	applyMu sync.Mutex
	mu      sync.RWMutex
	insts   map[string]*Instance
	files   map[string]string // plugin path -> module name ("" = failed to load)

	eventMu   sync.Mutex
	eventSeq  uint64
	eventRing []api.Event
	eventHead int
	eventN    int

	metricsMu sync.Mutex
	metricsAt time.Time
	metrics   map[string]float64
}

// New registers all built-in modules. Call Boot or Apply afterwards.
func New(store *config.Store, log *logbuf.Buffer) *Hub {
	h := &Hub{
		store:     store,
		log:       log,
		insts:     make(map[string]*Instance),
		files:     make(map[string]string),
		eventRing: make([]api.Event, eventRingCap),
	}
	for _, build := range api.All() {
		h.add(build(), "builtin")
	}
	return h
}

// Boot logs the environment, loads plugins and applies cfg.
func (h *Hub) Boot(cfg config.Config) {
	if !pluginsSupported {
		h.note(api.LevelWarn, "plugins disabled: this binary was built without cgo or on an unsupported OS")
	}
	h.Apply(cfg)
}

func (h *Hub) note(level api.Level, msg string) {
	h.log.Add(logbuf.Entry{Level: level, Module: "core", Message: msg})
}

func (h *Hub) add(m api.Module, source string) *Instance {
	if m == nil {
		h.note(api.LevelError, "module builder returned nil")
		return nil
	}
	name := m.Name()
	if name == "" {
		h.note(api.LevelError, "module with empty name ignored")
		return nil
	}
	in := &Instance{
		Name:   name,
		Desc:   m.Description(),
		Source: source,
		module: m,
		hub:    h,
		log:    h.log,
		state:  "stopped",
	}
	in.host = &host{name: name, store: h.store, log: h.log, hub: h}

	h.mu.Lock()
	defer h.mu.Unlock()
	if _, dup := h.insts[name]; dup {
		h.log.Add(logbuf.Entry{Level: api.LevelError, Module: "core", Message: "duplicate module name ignored: " + name})
		return nil
	}
	h.insts[name] = in
	return in
}

func (h *Hub) remove(name string) {
	h.mu.Lock()
	in := h.insts[name]
	delete(h.insts, name)
	h.mu.Unlock()
	if in == nil {
		return
	}
	in.mu.Lock()
	if in.state == "running" {
		in.stopLocked()
	}
	in.enabled = false
	in.mu.Unlock()
	h.note(api.LevelInfo, "module removed: "+name)
}

// Apply reconciles plugins and module state against cfg. Safe to call on
// every config change.
func (h *Hub) Apply(cfg config.Config) {
	h.applyMu.Lock()
	defer h.applyMu.Unlock()

	h.reconcilePlugins(cfg.PluginsDir)

	h.mu.RLock()
	list := make([]*Instance, 0, len(h.insts))
	for _, in := range h.insts {
		list = append(list, in)
	}
	h.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	for _, in := range list {
		mc, ok := cfg.Modules[in.Name]
		if !ok {
			mc = config.Module{Enabled: false}
		}
		in.apply(mc)
	}
}

func (h *Hub) reconcilePlugins(dir string) {
	if !pluginsSupported {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			h.note(api.LevelWarn, fmt.Sprintf("plugins dir %q: %v", dir, err))
		}
		return
	}

	present := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".so") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		present[path] = true

		h.mu.RLock()
		_, known := h.files[path]
		h.mu.RUnlock()
		if known {
			continue
		}

		m, err := loadPluginFile(path)
		if err != nil {
			h.note(api.LevelError, fmt.Sprintf("plugin %s: %v", e.Name(), err))
			h.mu.Lock()
			h.files[path] = "" // remember the failure, do not retry every tick
			h.mu.Unlock()
			continue
		}
		in := h.add(m, "plugin:"+e.Name())
		h.mu.Lock()
		if in != nil {
			h.files[path] = in.Name
		} else {
			h.files[path] = ""
		}
		h.mu.Unlock()
		if in != nil {
			h.note(api.LevelInfo, fmt.Sprintf("plugin loaded: %s (%s)", in.Name, e.Name()))
		}
	}

	h.mu.Lock()
	var dead []string
	for path, name := range h.files {
		if present[path] || name == "" {
			continue
		}
		dead = append(dead, name)
		delete(h.files, path)
	}
	h.mu.Unlock()

	for _, name := range dead {
		h.remove(name)
	}
}

// Infos returns a snapshot of every module, sorted by name.
func (h *Hub) Infos() []Info {
	h.mu.RLock()
	list := make([]*Instance, 0, len(h.insts))
	for _, in := range h.insts {
		list = append(list, in)
	}
	h.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })

	out := make([]Info, 0, len(list))
	for _, in := range list {
		out = append(out, in.info())
	}
	return out
}

// Widgets returns dashboard cards for every running module.
func (h *Hub) Widgets() []WidgetOut {
	h.mu.RLock()
	list := make([]*Instance, 0, len(h.insts))
	for _, in := range h.insts {
		list = append(list, in)
	}
	h.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })

	out := make([]WidgetOut, 0, len(list))
	for _, in := range list {
		w, ok := in.widget()
		if !ok {
			continue
		}
		out = append(out, WidgetOut{Module: in.Name, Title: w.Title, Rows: w.Rows})
	}
	return out
}

// Route resolves a module handler by relative path.
func (h *Hub) Route(module, path string) (http.HandlerFunc, bool) {
	h.mu.RLock()
	in := h.insts[module]
	h.mu.RUnlock()
	if in == nil {
		return nil, false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.state != "running" {
		return nil, false
	}
	fn, ok := in.routes[path]
	return fn, ok
}

// SetEnabled flips a module in config.json and applies it immediately.
func (h *Hub) SetEnabled(name string, on bool) error {
	h.mu.RLock()
	_, known := h.insts[name]
	h.mu.RUnlock()
	if !known {
		return fmt.Errorf("unknown module %q", name)
	}
	if _, err := h.store.Update(func(c *config.Config) error {
		mc, ok := c.Modules[name]
		if !ok {
			mc = config.Module{}
		}
		mc.Enabled = on
		if mc.Settings == nil {
			mc.Settings = map[string]string{}
		}
		c.Modules[name] = mc
		return nil
	}); err != nil {
		return err
	}
	h.Apply(h.store.Get())
	return nil
}

// Restart stops and starts a module, picked up by the retry button in the UI.
func (h *Hub) Restart(name string) error {
	h.mu.RLock()
	in := h.insts[name]
	h.mu.RUnlock()
	if in == nil {
		return fmt.Errorf("unknown module %q", name)
	}
	cfg := h.store.Get()
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.state == "running" {
		in.stopLocked()
	}
	in.state = "stopped"
	in.msg = ""
	if in.enabled {
		in.startLocked(settingsHash(cfg.Modules[name]))
	}
	return nil
}

// Shutdown stops every running module. Plugins stay loaded: Go cannot unload
// them, the process is expected to exit right after.
func (h *Hub) Shutdown() {
	h.mu.RLock()
	list := make([]*Instance, 0, len(h.insts))
	for _, in := range h.insts {
		list = append(list, in)
	}
	h.mu.RUnlock()
	var wg sync.WaitGroup
	for _, in := range list {
		wg.Add(1)
		go func(in *Instance) {
			defer wg.Done()
			in.mu.Lock()
			defer in.mu.Unlock()
			if in.state == "running" {
				in.stopLocked()
			}
		}(in)
	}
	wg.Wait()
}

// --- Instance ---------------------------------------------------------------

func (i *Instance) apply(mc config.Module) {
	i.mu.Lock()
	defer i.mu.Unlock()

	want := settingsHash(mc)
	i.enabled = mc.Enabled

	switch {
	case !mc.Enabled:
		if i.state == "running" {
			i.stopLocked()
		}
		i.state = "stopped"
		i.msg = ""
		i.hash = want
	case i.state == "running" && i.hash == want:
		// already where we want to be
	case i.state == "running":
		i.stopLocked()
		i.startLocked(want)
	default:
		i.startLocked(want)
	}
}

func (i *Instance) startLocked(want string) {
	if !i.inited {
		if err := guardedCall(callTimeout, func() error { return i.module.Init(i.host) }); err != nil {
			i.fail("init: "+err.Error(), want)
			return
		}
		i.inited = true
		i.routes = safeRoutes(i.module)
	}
	ctx, cancel := context.WithCancel(context.Background())
	i.cancel = cancel
	if err := guardedCall(callTimeout, func() error { return i.module.Start(ctx) }); err != nil {
		cancel()
		i.cancel = nil
		i.fail("start: "+err.Error(), want)
		return
	}
	i.state = "running"
	i.msg = ""
	i.since = time.Now()
	i.hash = want
}

func (i *Instance) stopLocked() {
	if i.cancel != nil {
		i.cancel()
		i.cancel = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := guardedCall(callTimeout, func() error { return i.module.Stop(ctx) }); err != nil {
		i.log.Add(logbuf.Entry{Level: api.LevelWarn, Module: i.Name, Message: "stop: " + err.Error()})
	}
	i.state = "stopped"
	i.since = time.Now()
}

func (i *Instance) fail(what, want string) {
	i.state = "error"
	i.msg = what
	i.since = time.Now()
	i.hash = want
	i.log.Add(logbuf.Entry{Level: api.LevelError, Module: i.Name, Message: what})
	if i.hub != nil {
		i.hub.emitEvent("module_error", i.Name, what)
	}
}

// --- core events and metrics ------------------------------------------------

func (h *Hub) emitEvent(kind, module, text string) {
	h.eventMu.Lock()
	if h.eventRing == nil {
		h.eventRing = make([]api.Event, eventRingCap)
	}
	h.eventSeq++
	ev := api.Event{Seq: h.eventSeq, Time: time.Now(), Kind: kind, Module: module, Text: text}
	h.eventRing[h.eventHead] = ev
	h.eventHead = (h.eventHead + 1) % len(h.eventRing)
	if h.eventN < len(h.eventRing) {
		h.eventN++
	}
	h.eventMu.Unlock()
}

// events returns buffered events with Seq > after, oldest first.
func (h *Hub) events(after uint64) []api.Event {
	h.eventMu.Lock()
	defer h.eventMu.Unlock()
	out := make([]api.Event, 0, h.eventN)
	if len(h.eventRing) == 0 {
		return out
	}
	start := (h.eventHead - h.eventN + len(h.eventRing)) % len(h.eventRing)
	for i := 0; i < h.eventN; i++ {
		ev := h.eventRing[(start+i)%len(h.eventRing)]
		if ev.Seq > after {
			out = append(out, ev)
		}
	}
	return out
}

// metricsSnapshot returns the cached snapshot of every running module that
// implements api.Metrics, rebuilding it at most once per metricsTTL.
func (h *Hub) metricsSnapshot() map[string]float64 {
	h.metricsMu.Lock()
	if !h.metricsAt.IsZero() && time.Since(h.metricsAt) < metricsTTL {
		out := cloneMetrics(h.metrics)
		h.metricsMu.Unlock()
		return out
	}
	h.metricsMu.Unlock()

	snap := h.collectMetrics()

	h.metricsMu.Lock()
	h.metrics = snap
	h.metricsAt = time.Now()
	out := cloneMetrics(snap)
	h.metricsMu.Unlock()
	return out
}

func (h *Hub) collectMetrics() map[string]float64 {
	h.mu.RLock()
	list := make([]*Instance, 0, len(h.insts))
	for _, in := range h.insts {
		list = append(list, in)
	}
	h.mu.RUnlock()

	out := make(map[string]float64)
	for _, in := range list {
		mp, ok := in.moduleMetrics()
		if !ok {
			continue
		}
		for k, v := range mp {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			out[in.Name+"."+k] = v
		}
	}
	return out
}

func cloneMetrics(in map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Metrics returns the cached metrics snapshot (see host.Metrics); exported
// for the Prometheus /metrics handler.
func (h *Hub) Metrics() map[string]float64 {
	return h.metricsSnapshot()
}

// Schema returns the settings form description of a module that implements
// api.Schema. ok is false when the module is unknown or has no schema.
func (h *Hub) Schema(name string) (fields []api.Field, ok bool) {
	h.mu.RLock()
	in := h.insts[name]
	h.mu.RUnlock()
	if in == nil {
		return nil, false
	}
	in.mu.Lock()
	m := in.module
	in.mu.Unlock()
	sc, isSchema := m.(api.Schema)
	if !isSchema {
		return nil, false
	}

	type res struct {
		fields []api.Field
		ok     bool
	}
	ch := make(chan res, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- res{}
			}
		}()
		ch <- res{fields: sc.Settings(), ok: true}
	}()
	select {
	case r := <-ch:
		return r.fields, r.ok
	case <-time.After(widgetTimeout):
		return nil, false
	}
}

func (i *Instance) moduleMetrics() (map[string]float64, bool) {
	i.mu.Lock()
	m, running := i.module, i.state == "running"
	i.mu.Unlock()
	if !running {
		return nil, false
	}
	mp, ok := m.(api.Metrics)
	if !ok {
		return nil, false
	}
	ch := make(chan map[string]float64, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- nil
			}
		}()
		ch <- mp.Metrics()
	}()
	select {
	case v := <-ch:
		return v, v != nil
	case <-time.After(widgetTimeout):
		return nil, false
	}
}

func (i *Instance) info() Info {
	i.mu.Lock()
	info := Info{
		Name:        i.Name,
		Description: i.Desc,
		Source:      i.Source,
		Enabled:     i.enabled,
		State:       i.state,
		Message:     i.msg,
		Since:       i.since,
	}
	if i.routes != nil {
		_, info.HasPanel = i.routes["panel"]
	}
	_, info.HasSchema = i.module.(api.Schema)
	m, running := i.module, i.state == "running"
	i.mu.Unlock()

	if !running {
		return info
	}
	if st, ok := safeStatus(m); ok {
		if st.State == "error" {
			info.State = "error"
		}
		if st.Message != "" {
			info.Message = st.Message
		}
	}
	return info
}

func (i *Instance) widget() (api.Widget, bool) {
	i.mu.Lock()
	m, running := i.module, i.state == "running"
	i.mu.Unlock()
	if !running {
		return api.Widget{}, false
	}

	type result struct {
		w  api.Widget
		ok bool
	}
	ch := make(chan result, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- result{}
			}
		}()
		w, ok := m.Widget()
		ch <- result{w, ok}
	}()
	select {
	case r := <-ch:
		return r.w, r.ok
	case <-time.After(widgetTimeout):
		return api.Widget{}, false
	}
}

// --- host -------------------------------------------------------------------

type host struct {
	name  string
	store *config.Store
	log   *logbuf.Buffer
	hub   *Hub
}

func (h *host) Log() api.Logger { return logger{h: h} }

func (h *host) Rules() []api.Rule {
	cfg := h.store.Get()
	mc, ok := cfg.Modules[h.name]
	if !ok || len(mc.Rules) == 0 {
		return nil
	}
	out := make([]api.Rule, len(mc.Rules))
	copy(out, mc.Rules)
	return out
}

func (h *host) Metrics() map[string]float64 {
	if h.hub == nil {
		return nil
	}
	return h.hub.metricsSnapshot()
}

func (h *host) Events(after uint64) []api.Event {
	if h.hub == nil {
		return nil
	}
	return h.hub.events(after)
}

func (h *host) Setting(key string) string {
	cfg := h.store.Get()
	mc, ok := cfg.Modules[h.name]
	if !ok {
		return ""
	}
	return mc.Settings[key]
}

func (h *host) SettingBool(key string, def bool) bool {
	v := strings.TrimSpace(h.Setting(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

type logger struct{ h *host }

func (l logger) log(level api.Level, msg string, kv ...any) {
	var fields map[string]any
	for i := 0; i+1 < len(kv); i += 2 {
		if fields == nil {
			fields = make(map[string]any, len(kv)/2)
		}
		fields[fmt.Sprint(kv[i])] = kv[i+1]
	}
	l.h.log.Add(logbuf.Entry{Level: level, Module: l.h.name, Message: msg, Fields: fields})
}

func (l logger) Debug(msg string, kv ...any) { l.log(api.LevelDebug, msg, kv...) }
func (l logger) Info(msg string, kv ...any)  { l.log(api.LevelInfo, msg, kv...) }
func (l logger) Warn(msg string, kv ...any)  { l.log(api.LevelWarn, msg, kv...) }
func (l logger) Error(msg string, kv ...any) { l.log(api.LevelError, msg, kv...) }

// --- helpers ----------------------------------------------------------------

func settingsHash(mc config.Module) string {
	b, _ := json.Marshal(struct {
		Settings map[string]string `json:"settings"`
		Rules    []api.Rule        `json:"rules"`
	}{mc.Settings, mc.Rules})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func guardedCall(d time.Duration, fn func() error) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v", r)
			}
		}()
		done <- fn()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		return fmt.Errorf("timed out after %s", d)
	}
}

func safeRoutes(m api.Module) (routes map[string]http.HandlerFunc) {
	defer func() {
		if r := recover(); r != nil {
			routes = nil
		}
	}()
	return m.Routes()
}

func safeStatus(m api.Module) (st api.Status, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			st = api.Status{State: "error", Message: fmt.Sprintf("panic: %v", r)}
			ok = true
		}
	}()
	return m.Status(), true
}
