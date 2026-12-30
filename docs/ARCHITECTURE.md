# Architecture

[Русский](ARCHITECTURE_RU.md)

A document for the case "I need to figure this out without him". It covers: what the code is made of,
why it is the way it is, what happens in each scenario, and where the current version's limits are.

Code version at the time of writing: 0.1.0. Size: ~2400 lines of Go + ~540 lines of static files.

---

## 1. The big picture

```
                        ┌──────────────────────────────────────────────┐
   browser  ──────────► │  internal/web  (http.ServeMux, recoverMW)     │
   (index.html+app.js)  │    /api/status   /api/widgets   /api/logs/... │
                        │    /api/config   /api/mod/{name}/{path}       │
                        └───────┬──────────────┬────────────────┬──────┘
                                │              │                │
                    ┌───────────▼───┐  ┌───────▼──────┐  ┌──────▼─────────┐
                    │ internal/hub  │  │ logbuf.Buffer│  │ config.Store   │
                    │ registry and  │  │ log ring     │  │ file + copy    │
                    │ lifecycle     │  │ + SSE subs   │  │ + watch(2s)    │
                    └───┬───────┬───┘  └──────▲───────┘  └──────┬─────────┘
                        │       │             │                 │
        ┌───────────────▼─┐   ┌─▼─────────────┴──┐   ┌──────────▼─────────┐
        │ built-in        │   │ .so plugins      │   │ pkg/api (contract) │
        │ modules/system  │   │ plugin.Open()    │   │ Module, Host, Logger│
        │ modules/systemd │   │ symbol "Module"  │   └────────────────────┘
        └─────────────────┘   └──────────────────┘
```

Dependency rule (important, otherwise the code rots):

```
pkg/api          → stdlib only                  (imported by everything, imports nobody)
internal/*       → stdlib + pkg/api + other internal
modules/*        → stdlib + pkg/api  (NEVER internal/*: a module may be a .so)
cmd/*            → everything
```

If a module needs `internal/hub` — that's a sign the functionality should move
into `pkg/api` (a new `Host` method), not into an import.

---

## 2. Repository map

| file | lines | what it's responsible for |
|---|---:|---|
| `cmd/homelab-monitor/main.go` | 84 | flags, building the object graph, `http.Server`, signals, graceful shutdown |
| `internal/config/config.go` | 292 | config schema, defaults, clamps, atomic write, mtime watch |
| `internal/logbuf/logbuf.go` | 122 | ring log buffer, `Seq` numbering, SSE subscribers |
| `internal/hub/hub.go` | 537 | module registry, states, apply, timeouts, panic safety, host |
| `internal/hub/plugins_cgo.go` | 53 | loading `.so` (linux + cgo) |
| `internal/hub/plugins_other.go` | 10 | stub: plugins unavailable |
| `internal/web/server.go` | 218 | router, all HTTP handlers, SSE, embedded static files |
| `internal/web/static/index.html` | 24 | page skeleton: header, nav, `#view`, app.js include |
| `internal/web/static/app.js` | 315 | SPA on hash routing, polling, SSE, module panels |
| `internal/web/static/style.css` | 203 | dark theme, cards, log, badges |
| `internal/modules/system/system_linux.go` | 392 | metrics from `/proc` + statfs, widget, panel, JSON route |
| `internal/modules/system/system_other.go` | 21 | stub for non-Linux |
| `internal/modules/systemd/systemd_linux.go` | 308 | unit list, allowlist, actions via `systemctl`, panel |
| `internal/modules/systemd/systemd_other.go` | 23 | stub for non-Linux |
| `pkg/api/api.go` | 98 | `Module`, `Host`, `Logger`, `Widget`, `Status`, `Register` |
| `examples/echo-module/main.go` | 73 | reference plugin: widget, panel, `ping` route |
| `examples/echo-module/go.mod` | — | separate module, `replace` to the root |
| `Dockerfile`, `docker-compose.yml` | — | two-stage build + run |
| `deploy/*` | — | systemd unit, polkit rule, docker config |
| `docs/*` | — | this and the other little documents |

---

## 3. Process startup

`main()` step by step:

1. **flags** — `-config`, `-listen`, `-plugins`, `-version`.
2. **`config.Open(path)`** — reads the file; if it's missing, writes the default (`config.Default()`).
   Broken JSON at startup is a fatal error (`log.Fatalf`), because there's nothing to work with without a config.
3. **`-listen` / `-plugins`** — `store.Override()`: changes the config **in memory only**, not written to the file
   (so a test run doesn't ruin the production config).
4. **`logbuf.New(cfg.LogBuffer)`** — the log ring.
5. **`hub.New(store, buf)`** — registers built-in modules from `api.All()`
   (they got there via `init()` in their packages, pulled in by blank imports in `main.go`).
6. **`hub.Boot(cfg)`** — warn about plugins if the build has no cgo; `reconcilePlugins` + `Apply(cfg)`.
7. **`http.Server`** — `ReadHeaderTimeout: 5s`, `IdleTimeout: 120s`,
   **`WriteTimeout` deliberately unset**: the SSE stream lives for minutes and WriteTimeout would cut it.
8. **`signal.NotifyContext(SIGINT, SIGTERM)`**, goroutine `store.Watch(2s, ...)`.
9. `ListenAndServe` in a separate goroutine; in the main one — `select` on signal or listener error.
10. **shutdown**: `srv.Shutdown(5s)` → `hub.Shutdown()` (stop all modules in parallel).
    Plugins are not unloaded — the process is exiting anyway.

---

## 4. Config (`internal/config`)

### Model

```go
type Module struct {
    Enabled  bool
    Settings map[string]string   // flat: only the module knows the schema
}
type Config struct {
    Listen     string
    PluginsDir string
    LogBuffer  int
    Modules    map[string]Module   // keyed by module name
}
```

Why `Settings` is a flat `string→string`: the core must not know about other modules' fields.
Cost: the UI edits JSON by hand, no forms (see ROADMAP).

### Invariants

- `Normalize()` is called **after any** read/write: `listen` non-empty, `plugins_dir`
  non-empty, `log_buffer` in 50..10000, `Modules` and `Settings` not nil.
- The config is handed out as a **copy** (`clone()`): the caller can't accidentally change live
  state bypassing `Store`.
- Writes are **atomic**: temp file in the same directory → `chmod 0644` → `rename`.
  On Windows `rename` over an existing file fails, hence the `remove + rename` fallback.
  It's the same code that runs on the server, so the fallback stays.

### Watch

A goroutine, 2-second step, compares the file's `mtime + size` against the remembered fingerprint.

- Fingerprint changed and the file **parses** → `reload()` → `onChange(cfg)` (in main that's `hub.Apply`).
- Fingerprint changed and the file is **broken** → `markBad()` remembers the fingerprint, `onErr(err)` to the log.
  We don't report the same broken file again — otherwise the log turns into spam every 2 seconds.
- File returned to the previous (already applied) state → the comparison with `bad*` won't match,
  the normal branch runs; if it matches the already loaded config — it does nothing.

Note: `Save()`/`Update()` write the file **and** update the fingerprint, so our own write
doesn't count as an "external change". Races between a UI write and a manual edit in an editor
are physically possible — last writer wins; no data is lost because both writes are atomic.

---

## 5. Logs (`internal/logbuf`)

`Entry{Seq, Time, Level, Module, Message, Fields}`. Fixed-size ring
(`log_buffer`, minimum 16 entries). Memory: `cap × sizeof(Entry)`, i.e. at 500 entries — tens of KB.

- `Add()` under `mu`: assigns `Seq`, puts it in `ring[head]`, copies the subscriber list,
  releases the lock, prints to stderr (for journald), sends to subscribers.
- **A slow subscriber doesn't slow down the logger**: buffer channel is 128, on overflow the entry is dropped
  (`select` with `default`). Losing logs for one browser — fine; hanging the core — not.
- `Subscribe()` doesn't close the channel on unsubscribe: the lock is released between copying the list and sending,
  and `close` would panic with "send on closed channel". So the subscriber simply stops receiving,
  and the channel goes to GC.
- `Recent(n)` / `Since(seq, limit)` return copies in chronological order.

---

## 6. Hub (`internal/hub`) — the most important part

### Instance

One module at runtime. Key fields: `module` (implementation), `host` (access to the core),
`enabled` (from config), `state` (`stopped`/`running`/`error`), `msg`, `since`,
`hash` (settings fingerprint), `cancel` (life context), `routes` (cache of `Routes()`).

### Transition table `apply(mc)`

| enabled | state | settings hash | action |
|---|---|---|---|
| false | any | any | `stopLocked()` if running → `stopped`, `msg=""` |
| true | running | same | nothing |
| true | running | different | stop → start |
| true | stopped/error | any | start |

`apply` is called from `Apply(cfg)` for all modules; a module missing from the config = `enabled:false`.

### startLocked

1. If not yet initialized: `Init(host)` (timeout 10 s, panics caught).
   Success → `inited=true`, `routes = Routes()` (cached forever: a module can't change routes
   on the fly, this simplifies routing).
2. A `context.WithCancel` is created and passed to `Start(ctx)` (timeout 10 s).
   The module's background goroutines must die on `ctx.Done()`.
3. Success: `state=running`, `hash=hash(settings)`.

### stopLocked

`cancel()` → `Stop(ctx)` with a 10 s timeout (error goes to the log, but state is still `stopped`:
we don't let a module block shutdown).

### settingsHash

`sha256(json(settings))`, first 8 bytes in hex. Comparing hashes is the only way to tell
the settings changed without knowing their schema.

### Timeouts and panics

Any call into a module goes through `guardedCall(d, fn)`: goroutine + `select` on a timer + `recover`.
A panic inside a module = a call error, the core lives on. This is not paranoia: anyone can write a `.so`.

`widget()` separately: 3 s timeout, on expiry the card simply isn't shown in this poll —
the dashboard shouldn't wait for a slow module.

### `info()` — what the UI sees

Takes the instance fields, then (if running) asks `module.Status()`:
`Status.State == "error"` overrides `state`, `Status.Message` — the `message` field.
This way a module can "fail from within" without crashing `Start`.

### Routes

`Route(name, path)` returns the handler only if the module is `running`. Unknown module or path — 404.
Everything else is the module's business.

### Plugins

`reconcilePlugins(dir)` on every `Apply`:

1. reads `*.so` from `plugins_dir`;
2. skips already loaded ones (by **path**) — `plugin.Open` of the same file is never done twice;
3. a failed load is remembered as `""` in `map[path]name`, so we don't retry every 2 seconds;
4. disappeared files → `remove(name)`: the module stops and disappears from the list.
   **The code is not unloaded from memory** — a Go limitation; it shows in the log as `module removed`.

`loadPluginFile` (`linux && cgo` build):
`plugin.Open` → `Lookup("Module")` → accepts `func() api.Module`, `*func() api.Module`
(that's how `Lookup` returns a variable) and the `api.Module` value itself.

Build without cgo/on another OS: `pluginsSupported=false`, the core logs a warn and doesn't touch the directory.

### Host

`host{name, store, log}` implements `api.Host`: `Log()` (logger tagged with the module name),
`Setting(key)` / `SettingBool(key, def)` — read the **current** config from `Store`
(so a module always sees up-to-date settings, even if they change without a restart).

### Locks

| lock | what it protects |
|---|---|
| `Hub.applyMu` | serializes `Apply` (config watch and UI can arrive at the same time) |
| `Hub.mu` (RW) | `insts`, `files` |
| `Instance.mu` | instance state and lifecycle |
| `Store.mu` | config and fingerprint |
| `Buffer.mu` | log ring and subscribers |

Order: `applyMu → Instance.mu → Store.mu`. `Hub.mu` is taken only for short operations
and **never** held during a module call. Violating this order = deadlock
(e.g. if you start calling `Apply` from under `Instance.mu`).

---

## 7. HTTP layer (`internal/web`)

| route | method | what it does |
|---|---|---|
| `/api/status` | GET | version, uptime, listen, `runtime.MemStats`, module counter |
| `/api/modules` | GET | `[]Info` |
| `/api/modules/{name}/{op}` | POST | `enable` / `disable` / `restart` |
| `/api/widgets` | GET | cards of all running modules |
| `/api/logs?limit=N` | GET | last N entries (N ≤ ring size) |
| `/api/logs/stream` | GET | SSE: replay 100 entries + live + ping every 20 s |
| `/api/config` | GET/PUT | read/write config (PUT: `DisallowUnknownFields`, body limit 1 MiB) |
| `/api/mod/{name}/{rest...}` | any | proxy into the module |
| `/` and everything else | GET/HEAD | embedded static files (`go:embed static`), other methods — 405 |

Nuances that are easy to forget when reworking:

- `mux.Handle("/", ...)` without a method, not `GET /`: `GET /` conflicts with `/api/mod/{name}/{rest...}`
  (the latter has no method) — `ServeMux` panics at startup. The method check is moved inside the handler.
- The SSE response needs `Cache-Control: no-cache` and `X-Accel-Buffering: no`, otherwise nginx buffers the stream.
- `recoverMW` catches a panic in the handler and returns 500, the process lives on.
- Static files: `app.js`/`style.css` are cached for 300 s, HTML — `no-cache` (so a version update
  is picked up immediately).

---

## 8. Built-in modules

### system (`/proc`)

A 2 s ticker in `Start`; each sample is a synchronous read of files under a mutex.

| metric | source | how it's computed |
|---|---|---|
| CPU % | `/proc/stat`, the `cpu ` line | `(Δtotal − Δ(idle+iowait)) / Δtotal × 100`, delta from the previous sample |
| RAM / swap | `/proc/meminfo` | `MemTotal − MemAvailable`, `SwapTotal − SwapFree`, kB × 1024 |
| Disk `/` | `syscall.Statfs` | `Blocks × Bsize`, free `Bavail × Bsize` |
| Net | `/proc/net/dev` | sum of `rx` (field 0) and `tx` (field 8) over all interfaces except `lo`; rate — delta / time |
| Load | `/proc/loadavg` | the first three numbers |
| Uptime | `/proc/uptime` | the first number |
| Cores | `runtime.NumCPU()` | — |

The first sample after start has no delta → `CPU 0%`, net rate 0. That's normal, the second
sample 2 s later is already correct.

Routes: `snapshot` (the whole JSON) and `panel` (HTML table).

### systemd

`Init` immediately checks `exec.LookPath("systemctl")` — no binary, the module goes into `error` with a clear message.

- `units()` — `systemctl list-units --type=service --all --no-pager --plain --no-legend`,
  parsed by whitespace (first 4 fields + description). Cache 10 s, force-invalidated after an action.
- `allow_control` + `units` (allowlist) are read in `Init`; **an empty allowlist = nothing is allowed**.
- `unitRe` (`^[A-Za-z0-9@._:\-]+$`) — protection against garbage in argv and in HTML.
- `handleAction`: POST, checks `control → allowlist → regex → action`, then `systemctl <action> <unit>`
  with a 20 s timeout; the output is returned in JSON.
- Panel: unit table, `ok`/`crit`/`warn` badges, buttons only for allowed units,
  actions via `data-hl-action`/`data-hl-body` (inline JS in the panel is not executed).

---

## 9. Scenarios

### Dashboard

```
app.js: setInterval 2s
  → GET /api/status  +  GET /api/widgets          (in parallel)
  → hub.Infos() → per running module: module.Status()
  → hub.Widgets() → per running module: module.Widget() (3s timeout)
  → replace the whole DOM
```

If a module hangs — the card disappears for one poll, the rest live on.

### Clicking "enable" on the Modules page

```
POST /api/modules/systemd/enable
  → hub.SetEnabled → store.Update (writes config.json) → hub.Apply(cfg)
  → apply → startLocked → Init/Start
  → response {"ok":true}
app.js after 3 s does GET /api/modules and re-renders
```

There's a second path for the same changes: edit `enabled` in `config.json` by hand → watch (2 s) → `Apply`.

### Editing settings through the UI

`PUT /api/config` overwrites the config wholesale. The core does not merge: whatever was sent is what's saved
(after `Normalize`). `apply` sees a hash difference and restarts only the affected modules.

### A button in a module panel

```
<span data-hl-action="/api/mod/systemd/action" data-hl-body='{"unit":"nginx.service","action":"restart"}'>
  → app.js (delegated handler) POST
  → server.handleModule → hub.Route("systemd","action") → the module executes
  → after 600 ms the panel reloads (loadPanel)
```

### A new `.so` appears

```
put plugins/new.so
→ any config change OR enable/restart of any module → Apply
→ reconcilePlugins: file is new → plugin.Open → hub.add
→ the module is in the list, but disabled while it's not in config.modules
```

There's no auto-pickup "just because a file appeared": `reconcilePlugins` is only called from `Apply`.
Want it instantly — touch the config or press restart/enable in the UI.

---

## 10. Failures and what's visible

| what broke | behavior |
|---|---|
| module panics in `Init/Start/Widget/Status` | caught, module in `error`, process alive |
| module didn't finish in 10 s | "timed out", `error`, the module goroutine may hang forever (leak) |
| `systemctl` missing | systemd module in `error` with text, the rest alive |
| broken `config.json` on disk | error logged once, the last good config keeps working |
| broken `config.json` at startup | process doesn't come up (`log.Fatalf`) |
| plugin built with another toolchain | `plugin.Open` error in the log, module doesn't appear |
| port busy | `log.Fatalf("listen ...")`, exit 1 |
| SSE through a buffering proxy | Logs page empty until the buffer fills — fixed by `proxy_buffering off` |
| browser dropped the SSE connection | subscriber channel lives until `ctx.Done()`, entries dropped on overflow |

---

## 11. Where to add code

### New built-in module

1. `internal/modules/<name>/<name>_linux.go` + `_other.go` stub (if the code is platform-specific).
2. `func init() { api.Register(func() api.Module { return &Module{} }) }`.
3. blank import in `cmd/homelab-monitor/main.go`.
4. Add a block to `config.Default()`? **No** (default = only what must start out of the box).
   It's enough that it can be enabled in `config.modules.<name>`.

### New plugin

`examples/echo-module` as a template; separate `go.mod` with `replace` to the root; build
`CGO_ENABLED=1 go build -buildmode=plugin`. Flags — same as the core (no `-trimpath`).

### New system route

`internal/web/server.go`: handler + a line in `New()`. If it's a "page" — also a route in `app.js`
and `<a data-nav>` in `index.html`.

### New UI tab

`routes` in `app.js` + a `nav` item + a render function. Styles — on existing classes
`card`, `rows`, `row`, `badge`, `btn`, `mpanel`.

---

## 12. What's deliberately absent from the code

- authentication, CSRF, TLS — by decision: LAN-only, external access through a reverse-proxy;
- metric history and graphs — instant values only;
- writing logs to disk — stderr only (journald);
- plugin resource isolation — only timeouts and `recover`;
- multi-host/agents — one machine, one panel;
- config migrations — the schema is flat, old fields are simply ignored by modules.

All of this is needed to varying degrees (see `docs/ROADMAP.md`), but it must be added deliberately:
each item either drags in a dependency or increases the attack surface.
