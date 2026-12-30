# Modules

[Русский](MODULES_RU.md)

TODO: the full guide on writing modules — later. Below is the skeleton: what's already fixed
in the code and what still needs to be described.

## Contract (already works)

The `pkg/api` package is the only thing a module imports.

```go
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
```

Lifecycle:

```
Init (once) → Start → Stop → Start → Stop ...
                 ↑                 │
                 └── settings changed / restart ──┘
```

- `Init` is called once per process lifetime, before the first `Start`.
- `Start` receives a `context.Context`: everything the module spawns in the background must die on `ctx.Done()`.
- `Stop` must finish within 10 seconds, otherwise the core stops waiting and considers the module stopped.
- `Widget` is called on a timer (2 s), 3-second timeout: a slow widget simply drops off the dashboard.
- `Routes` is read once after `Init`; the returned map must be immutable.

Errors:

- `Init`/`Start` returned an error → module in `error` state, the message is visible in the UI.
- a panic inside a module is caught by the core (`safe*`), the process doesn't crash.

`Host` gives the module a logger (writes to the ring buffer), reading its own settings and
access to the core without anyone else's internals:

- `h.Setting("key")`, `h.SettingBool("key", def)` — values from `modules.<name>.settings`;
- `h.Rules() []api.Rule` — rules from `modules.<name>.rules`;
- `h.Metrics() map[string]float64` — shared metric snapshot: all running modules implementing
  the optional `api.Metrics`, keyed `<module>.<key>` (updated by the core at most once per 5 s);
- `h.Events(after uint64) []api.Event` — core events with `Seq > after`: currently `module_error`
  (module failed to `Init`/`Start`), with `Module` + `Text` inside.

### Metrics for alerts (`api.Metrics`)

Optional interface, the core checks it via type assertion:

```go
type Metrics interface {
    Metrics() map[string]float64
}
```

Keys are local (`"disk_used_pct"`), the core adds the module prefix itself (`"system.disk_used_pct"`).
NaN/Inf are discarded, the call is protected by a 3 s timeout and recover, same as `Widget`.
Implemented by `system`, `storage`, `systemd` and the example plugin `echo` (`echo.pings`).

## Settings schema (`api.Schema`)

Optional interface: the module describes its own settings, the core gives the description to the UI form
and validates `PUT /api/config` against it.

```go
type Field struct {
    Key, Label, Help string
    Type             string   // string | bool | int | duration | list | secret
    Default          string
    Options          []string // fixed choice instead of free input
}
type Schema interface {
    Settings() []Field
}
```

- `GET /api/modules/{name}/schema` → JSON array of `Field` (404 if the module doesn't exist or doesn't implement `Schema`);
  in `GET /api/modules` such modules have `has_schema: true`, a **settings** button appears in the card.
- The UI draws the form (bool → select default/true/false, Options → select, secret → password),
  saves via `PUT /api/config` (reads the current config, changes only the selected module's `settings`, puts it back — other keys and `rules` are not lost).
- Validation in the core: for known fields the type (`bool`, `int`, `duration`) and `Options` are checked;
  an empty value = "not set" (the module falls back to its default). Unknown keys and unknown types don't block saving.
  Error → `400 {"error":"modules.alerts.settings.repeat_after: must be a duration like 30m or 10s"}`.
- The module still reads values via `Host.Setting` / `Host.SettingBool`.
- Currently `alerts`, `systemd`, `docker`, `smart` implement `Schema`. The JSON editor on the Settings page remains as advanced.

## Contract version

`api.ContractVersion` is currently `3` (2 added `Host.Metrics`, `Host.Rules`, `Host.Events`, the `api.Rule`,
`api.Event` types and the optional `api.Metrics` interface; 3 added `api.Schema` and `api.Field`). A `.so` plugin
built against an old version must be rebuilt — that rule existed before 2 as well, but after a contract update it's mandatory.

## Routes

The key in `Routes()` is a path relative to `/api/mod/<name>/`.

| key | what's expected |
|---|---|
| `panel` | HTML fragment, inserted into the module card on the Modules page |
| anything else | whatever, returned as-is (usually JSON) |

Panel markup: use the classes `kv`/`kvr`, `badge ok|warn|crit|muted`, `btn mini`,
`muted`, `crit`. Action buttons — no inline JS, via attributes:

```html
<button class="btn mini"
        data-hl-action="/api/mod/<name>/action"
        data-hl-method="POST"
        data-hl-body='{"unit":"nginx.service"}'>restart</button>
```

`app.js` catches such buttons, sends the request and reloads the panel. Inline `<script>`
in the panel is not executed (innerHTML).

## Built-in module

1. `internal/modules/<name>/<name>_linux.go` (+ `_other.go` with a stub, if the code is platform-specific).
2. `func init() { api.Register(func() api.Module { return &Module{} }) }`.
3. The module name is unique: a duplicate is ignored with an error in the log.
4. `_ "github.com/slznw/homelab-monitor/internal/modules/<name>"` in `cmd/homelab-monitor/main.go`.

## `.so` plugin

A separate Go module (its own `go.mod`), `package main`, exported symbol:

```go
var Module = func() api.Module { return &myModule{} }
```

Build:

```bash
CGO_ENABLED=1 go build -buildmode=plugin -o plugins/my.so .
```

Go plugin limitations to remember:

- linux only (+ cgo) — on other OSes loading is disabled, the core logs a warn;
- the toolchain and versions of all shared packages must match the core;
- **build flags must match too**: `-trimpath` on one side breaks loading
  (`plugin was built with a different version of package ...`), because it changes
  package hashes. That's why `Makefile` and `Dockerfile` build the core and plugins the same way,
  without `-trimpath`;
- `plugin.Lookup("Module")` on a variable returns a pointer, so the loader
  accepts `func() api.Module`, `*func() api.Module` and the `api.Module` value itself;
- a plugin can't be unloaded: after deleting the `.so` the module disappears from the list, but the code stays in memory;
- the same path is loaded only once (no repeated `plugin.Open`);
- a panic in a plugin is caught in the same place as for built-in modules;
- each loaded plugin brings its own copy of the shared packages: ~0.5–1 MB RSS per plugin.

Reference: `examples/echo-module/` — widget, panel, JSON route, reading a setting.

## TODO (to write later)

- [ ] "first module in 10 minutes" section with a full listing
- [ ] how to serve history metrics (currently only instant values)
- [ ] naming conventions for settings and their defaults
- [ ] how to test a module without running the core
- [ ] contract versioning (`api.ContractVersion`) and what to do on a breaking change
- [ ] review rules: what a module may do (network, files, subprocess) and what it may not
- [ ] module resource limits (currently timeouts, but not memory)
