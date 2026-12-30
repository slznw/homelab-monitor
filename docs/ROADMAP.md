# Roadmap proposals

[Русский](ROADMAP_RU.md)

A list of things worth adding, ordered by usefulness for a home server. Nothing here is implemented —
this is a plan, not a promise. For each item: why, how, and what it will cost.

## Rules I propose not to break

1. **The core stays small.** Everything domain-specific is a module. If a feature can live in a module,
   it lives in a module, even if that's a bit more code.
2. **A new dependency only when there's no way around it.** Right now there are zero, and that's the main reason
   the binary is 7 MB and starts in 5 ms. `net/http` can do unix sockets, `os/exec` can do everything
   else.
3. **Memory is a budget.** 1 MB heap is normal, 10 MB is a reason to explain why.
4. **The UI doesn't grow a framework.** Currently it's 315 lines of vanilla JS — loads instantly and doesn't rot.
5. **Dangerous actions go through an allowlist and are off by default.** As done with systemd.

---

## Priority 1 — what noticeably improves daily use

### 1.1 Metric history and graphs

**Why:** right now you only see "now". The question "when did it spike like that" is unanswered.
This is the first thing that's missing on a real machine.

**How:** in the `system` module keep a ring of samples (2 s × 5 minutes = 150 points × 8 floats =
~5 KB). A new route `GET /api/mod/system/history?window=5m` returns the array. In the card —
a sparkline in bare SVG (30 lines of JS, no libraries). Optionally `5m/1h` windows with downsampling.

**Cost:** +5–10 KB of memory, 0 dependencies. **Risk:** if done "pretty" — it drags in a chart library
and 200 KB of JS; don't.

**Status:** done in the `dev` branch — 5m (150×2s) and 1h (150 buckets of 24s) rings in `system`,
`/api/mod/system/history?window=5m|1h`, SVG sparklines for CPU/RAM in the System card.

### 1.2 Docker / Podman module

**Why:** half the services on a home server are containers. List, status, restart,
recent logs — that's what people open the panel for.

**How:** HTTP over a unix socket (`http.Client{Transport: &http.Transport{DialContext: ...}}`),
endpoints `/containers/json`, `/containers/{id}/restart`, `/containers/{id}/logs`.
Its own container allowlist for actions, listing is read-only. The socket via the `docker_host`
setting (default `/var/run/docker.sock`).

**Cost:** module ~250 lines, 0 dependencies. **Risk:** socket access = effectively root
on the host; if the service isn't in the `docker` group, the permissions need thought (rootless podman is simpler).

### 1.3 Alerts and notifications

**Why:** "disk 96%", "service down", "container restarted for the third time" — you should learn about it
without opening a browser.

**How:** a separate `alerts` module with no access to anyone else's internals: extend `pkg/api`
with an optional `Metrics() map[string]float64` interface (modules publish numbers themselves),
the core gathers them into a shared snapshot once every 5 s. Rules in the config:

```json
"rules": [
  {"metric": "system.disk_used_pct", "op": ">", "value": 90, "for": "10m"},
  {"event": "module_error", "for": "0s"}
]
```

Delivery — webhook POST with JSON (ntfy, Telegram Bot API, Matrix, your own relay). Retries with backoff,
dedup "the same alert at most once per 30 minutes".

**Cost:** module + ~40 lines in the core (`Metrics` in the contract), ~1 MB. **Risk:** the `api` contract
changes — that's `ContractVersion++`, old plugins won't load after the update without a rebuild
(and that's already the rule anyway).

**Status:** done in the `dev` branch — `api.Metrics` (ContractVersion 2), metric snapshot in the core (TTL 5s),
core events (`module_error`, `Host.Events`), `alerts` module: webhook JSON / ntfy / Telegram,
`for`, `repeat_after` dedup, 4 attempts with backoff, test from the panel.

### 1.4 SMART and disk temperatures

**Why:** for a home NAS/server — the most important predictor of death. Find out about a failing
disk a week early instead of after.

**How:** `smartctl -A -j /dev/sdX` or `-j` with `smartctl --scan-open`. Needs root/`CAP_SYS_RAWIO`:
either a root unit or a polkit/sudo rule for specific devices. Show: temperature,
`Reallocated_Sector_Ct`, `Pending_Sector`, `Power_On_Hours`, PASS/FAIL verdict.

**Cost:** module ~200 lines, 0 dependencies (we parse smartctl JSON). **Risk:** requires privileges —
either a root service or a separate helper; decide deliberately.

### 1.5 RAID / ZFS / Btrfs

**Why:** array degradation is an event you'd rather learn about right away.

**How:** read-only files and output parsing: `/proc/mdstat`, `zpool status -x`,
`zpool list -H -o name,health,capacity`, `btrfs filesystem show`. Route + card with the status.

**Cost:** module ~150 lines. **Risk:** almost none, all read-only.

**Status:** done in the `dev` branch — `storage` module: `/proc/mdstat`, `zpool list -H` + `zpool status -x`,
`btrfs filesystem show`; `/api/mod/storage/status`, widget and panel; metrics `md_degraded`, `zfs_unhealthy`.

**Статус:** сделано в ветке `dev` — модуль `storage`: `/proc/mdstat`, `zpool list -H` + `zpool status -x`,
`btrfs filesystem show`; `/api/mod/storage/status`, виджет и панель; метрики `md_degraded`, `zfs_unhealthy`.

---

## Priority 2 — architectural steps

### 2.1 Multi-host (hub + agents)

**Why:** "homelab management" in the singular is one machine. In reality there are 2–5.

**How:** the same binary in `-agent` mode: listens on a port, serves `/api/status`, `/api/widgets`,
`/api/logs` over a bearer token, no UI. The hub polls agents every 2 s, merges cards
with a host prefix, stores statuses. Agents listed in the config.

**Cost:** the largest of all: tokens, TLS, timeouts, partial failures (agent down —
card grey, not everything falling apart). Plus the UI is redone as "host rows × cards".
**Risk:** by scope this is a different product; do it after 2.2 and 2.3.

### 2.2 Authentication and TLS

**Why:** a prerequisite for agents and for any exposure beyond the LAN.

**How:** the minimal version — a static bearer token from a file (`-token-file`), checking
`Authorization` for `/api/*`, a cookie for the UI (the login form takes the token, then an HttpOnly cookie).
TLS — either `-tls-cert/-tls-key` (self-signed on LAN), or leave it to a reverse-proxy.
CSRF: for cookie mode — SameSite=Strict + `Origin` check.

**Cost:** ~150 lines of core, 0 dependencies (`crypto/tls` is already in stdlib). **Risk:** badly done
auth is worse than none — tests are mandatory. And without TLS the token is visible on the network.

**Status:** done in the `dev` branch — `-token-file` (bearer or HttpOnly cookie via `/api/login`),
`-tls-cert`/`-tls-key`, SameSite=Strict + Origin/Referer check for cookie requests,
401 on all `/api/*` except login/logout, tests in `internal/web/auth_test.go`.

### 2.3 Module settings schema (forms instead of JSON)

**Why:** right now "configuring" = editing JSON by hand. This is the main barrier both for you
and for third-party modules.

**How:** add to `pkg/api`:

```go
type Field struct {
    Key, Label, Help string
    Type string        // string | bool | int | duration | list | secret
    Default string
    Options []string
}
type Schema interface{ Settings() []Field }
```

The core serves `GET /api/modules/{name}/schema`; the UI draws the form and assembles `settings` back.
Validation — by type, before saving the config. The module keeps reading `Settings map[string]string`.

**Cost:** ~200 lines of UI + 60 lines of core, the contract changes (again `ContractVersion++`).
**Risk:** low, reversible: the JSON editor remains as "advanced".

### 2.4 Module isolation instead of Go plugins

**Why:** Go plugins are the most fragile node: toolchain, flags, package versions, the inability
to unload. Every Go update is a mini-game of "rebuild everything".

**How:** two options:
- **subprocess + JSON-RPC over stdio:** a module is a separate binary, speaking JSON lines.
  A module crash doesn't touch the core, Go versions are independent, you can write it in anything.
  Cost: ~2–5 MB RSS per process.
- **WASM (wazero):** isolation and embeddability, but needs a dependency and the host API has to be
  passed through by hand; performance is lower.

**My pick:** subprocess for "heavy" external modules (docker, smart, alerts), Go plugins
stay for small stuff. **Risk:** two ways to write modules — need to document when to use which.

### 2.5 `/metrics` for Prometheus

**Why:** if Prometheus/Grafana is already sitting next to it — no need for a second graphing system.

**How:** `GET /metrics` in text format, core metrics (`homelab_up`, `homelab_module_up`)
plus `Metrics()` from modules (the same interface as for alerts). 60 lines, 0 dependencies.

**Cost:** next to nothing. **Risk:** none.

---

## Priority 3 — nice little things

| idea | why | cost |
|---|---|---|
| **SSE for the dashboard** instead of 2 s polling | fewer requests, instant updates | ~80 lines UI, the core already speaks SSE |
| **Config export/import** with a button | backup without ssh | ~40 lines |
| **apt update check** (`apt list --upgradable`) | "14 updates available, 2 security" | module ~80 lines |
| **systemd timer list** next to services | see what will run and when | ~40 lines in the existing module |
| **SSH sessions** (`who`, `ss -tnp`) | who's on the machine right now | module ~60 lines, needs root |
| **Light theme / density** | a matter of taste, but the dark one is unreadable in sunlight | CSS variables, ~30 lines JS |
| **Mobile layout check** | open it from a phone in bed | test + CSS fixes |
| **Action audit** (who pressed restart) | only makes sense after auth | ~60 lines |
| **Log persistence** to JSONL with rotation | if journald isn't enough | ~120 lines, +disk |
| **Metric history on disk** (JSONL 24h) | graphs for a day, no DB | ~150 lines, +a few MB of disk |

---

## The order of work I'd propose

1. **Metric history + sparkline** (1.1) — one session, immediately noticeable.
2. **Docker module** (1.2) — the most common daily operation.
3. **SMART + RAID/ZFS** (1.4, 1.5) — cheap, saves data.
4. **Alerts** (1.3) — requires a contract extension, do it together with `/metrics` (2.5).
5. **Settings schema** (2.3) — removes the barrier for new modules.
6. **Auth + TLS** (2.2) — before any exposure beyond the LAN.
7. **Agents/multi-host** (2.1) — a separate large version.
8. **Module isolation** (2.4) — when there are more than two plugins.

Items 1–3 don't touch the core at all: pure modules. 4, 5, 6 — one small
contract change each. 7 — a new product version, better to go there with auth and
the settings schema already in place.
