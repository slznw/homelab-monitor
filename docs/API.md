# HTTP API

[Русский](API_RU.md)

Everything the server can do.

The base error format is always JSON:

```json
{"error": "unknown module \"foo\""}
```

Codes: `400` — bad request/input, `403` — forbidden by settings/CSRF,
`404` — no such module/route, `405` — wrong method, `401` — missing/invalid credentials (if `-token-file` is set),
`500`/`502` — internal failure.

---

## Authentication

Disabled by default (LAN-only). Enabled with the `-token-file <path>` flag: the token is one line
in the file (better `chmod 600`). When enabled, all `/api/*` require one of two:

- `Authorization: Bearer <token>` — for scripts and curl;
- cookie `hl_session` (`HttpOnly`, `SameSite=Strict`, `Secure` under TLS/`X-Forwarded-Proto: https`),
  issued by `POST /api/login` with body `{"token":"..."}`. The cookie value is an HMAC of the token,
  the token itself never sits in the browser.

Without credentials — `401 {"error":"unauthorized"}` + `WWW-Authenticate: Bearer`. Exceptions: `/api/login`,
`/api/logout` and UI static files (`/`, `/app.js`, `/style.css`) — the login form has to load.

CSRF: with cookie auth, unsafe methods (`POST`/`PUT`/`DELETE`/`PATCH`) require
`Origin` (or `Referer`) with the same `Host`, otherwise `403 {"error":"cross-origin request rejected"}`.
Requests with `Authorization: Bearer` are not subject to this check.

```bash
# bearer
curl -s -H 'Authorization: Bearer <token>' localhost:7777/api/status | jq

# cookie session
curl -s -c jar -X POST localhost:7777/api/login -H 'Content-Type: application/json' -d '{"token":"<token>"}'
curl -s -b jar localhost:7777/api/status | jq
curl -s -b jar -X POST -H 'Origin: http://localhost:7777' localhost:7777/api/modules/system/restart
curl -s -b jar -X POST localhost:7777/api/logout
```

---

## GET /api/status

```bash
curl -s localhost:7777/api/status | jq
```

```json
{
  "version": "0.1.0",
  "go": "go1.27.4",
  "started": "2026-11-15T09:50:46Z",
  "uptime": "8m3s",
  "listen": "0.0.0.0:7777",
  "auth": false,
  "mem": { "heap_alloc": 1677721, "sys": 15099494, "num_gc": 4 },
  "modules": { "total": 3, "running": 2 }
}
```

`mem.heap_alloc` — what the app actually occupies (not RSS). `auth` — `true` when `-token-file` is set.

---

## GET /api/modules

```bash
curl -s localhost:7777/api/modules | jq
```

```json
[
  {
    "name": "echo",
    "description": "Reference plugin: widget, panel and a JSON route",
    "source": "plugin:echo.so",
    "enabled": true,
    "state": "running",
    "since": "2026-11-15T09:50:46Z",
    "has_panel": true
  },
  {
    "name": "systemd",
    "description": "systemd services: list state, optional start/stop/restart for allowlisted units",
    "source": "builtin",
    "enabled": false,
    "state": "stopped",
    "since": "0001-01-01T00:00:00Z",
    "has_panel": false
  }
]
```

- `source`: `builtin` or `plugin:<file>`.
- `state`: `running` | `stopped` | `error`.
- `message` appears only when there is something to say (an error, a module message).
- `has_panel`: whether a `panel` route exists (otherwise the "panel" button is not drawn in the UI).

---

## POST /api/modules/{name}/{op}

`op` = `enable` | `disable` | `restart`.

```bash
curl -sX POST localhost:7777/api/modules/systemd/enable
# {"ok":true}
```

`enable`/`disable` **write `config.json`** (same as editing the file by hand).
`restart` doesn't touch the config, just stop → start.

---

## GET /api/widgets

```bash
curl -s localhost:7777/api/widgets | jq
```

```json
[
  {
    "module": "system",
    "title": "System",
    "rows": [
      { "label": "CPU",    "value": "0.0%",                "hint": "ok" },
      { "label": "RAM",    "value": "831.7 MiB / 7.7 GiB", "hint": "ok" },
      { "label": "Disk /", "value": "59.0 GiB / 1006.9 GiB","hint": "ok" },
      { "label": "Net",    "value": "rx 0 B/s  tx 0 B/s" },
      { "label": "Uptime", "value": "0h 13m" }
    ]
  }
]
```

`hint` — `ok` | `warn` | `crit` | absent. In the UI this is the value color.

A widget that didn't finish within 3 seconds doesn't make it into the response (not an error, just no card).

---

## GET /api/logs?limit=N

```bash
curl -s 'localhost:7777/api/logs?limit=3' | jq
```

```json
[
  { "seq": 12, "time": "2026-11-15T09:50:46Z", "level": "info",
    "module": "core", "message": "listening on http://0.0.0.0:7777" },
  { "seq": 13, "time": "2026-11-15T09:50:49Z", "level": "info",
    "module": "echo", "message": "started", "fields": { "greeting": "hello" } }
]
```

`limit` defaults to 200, never returns more than the ring size. `fields` appears if the module
passed key-value pairs to the logger.

---

## GET /api/logs/stream (SSE)

```bash
curl -N localhost:7777/api/logs/stream
```

```
data: {"seq":14,"time":"...","level":"info","module":"system","message":"sampler started"}

: ping

```

- on connect, the last 100 entries are replayed;
- `: ping` every 20 seconds — keep-alive;
- headers `Cache-Control: no-cache`, `X-Accel-Buffering: no`;
- level filtering is on the client (everything arrives anyway).

---

## GET /api/config

The current config in full (including `-listen`/`-plugins` overrides for this run).

## PUT /api/config

```bash
curl -sX PUT localhost:7777/api/config \
  -H 'Content-Type: application/json' \
  --data @config.json
```

- body ≤ 1 MiB, unknown keys are **rejected** (`DisallowUnknownFields`) — a typo in a key
  gives 400 instead of being silently ignored;
- the config is normalized (clamps) and written atomically;
- the response is the saved config;
- application: `listen`/`plugins_dir`/`log_buffer` require a restart, everything else takes effect immediately.

---

## /api/mod/{name}/{path}

Transparent pass-through to the module. Available only while the module is `running`.

### system

```bash
curl -s localhost:7777/api/mod/system/snapshot | jq
```

```json
{
  "at": "2026-11-15T10:03:41Z",
  "hostname": "srv01", "kernel": "6.18.0-1-amd64",
  "uptime_sec": 780.4, "load": [0.06, 0.23, 0.30], "cpu_cores": 12,
  "cpu_percent": 0.04,
  "mem_total": 8286650368, "mem_used": 872005632,
  "swap_total": 2147483648, "swap_used": 0,
  "disk_path": "/", "disk_total": 1081101176832, "disk_used": 63350767616,
  "net_rx_total": 195078, "net_tx_total": 188863,
  "net_rx_rate": 12.4, "net_tx_rate": 3.1
}
```

All sizes are bytes, `*_rate` is bytes per second, `load` is the three loadavg values.

```bash
curl -s localhost:7777/api/mod/system/panel    # HTML fragment for the UI
```

### systemd

```bash
curl -s localhost:7777/api/mod/systemd/units | jq '.[0:3]'
```

```json
[
  { "name": "nginx.service", "load": "loaded", "active": "active", "sub": "running",
    "description": "A high performance web server" }
]
```

The list is cached for 10 seconds.

Action:

```bash
curl -sX POST localhost:7777/api/mod/systemd/action \
  -H 'Content-Type: application/json' \
  -d '{"unit":"nginx.service","action":"restart"}'
# {"ok":true,"output":""}
```

Checks in order: `allow_control` (403) → unit in allowlist (403) → name matches regex (400) →
`action` ∈ {start,stop,restart} (400). `systemctl` failure → 502 with an `output` field.

### system — metric history

```bash
curl -s 'localhost:7777/api/mod/system/history?window=5m' | jq '.step_sec, (.points | length)'
# 2 150
```

```json
{
  "window": "5m",
  "step_sec": 2,
  "points": [
    { "at": "2026-11-15T10:03:41Z", "cpu_percent": 0.04, "mem_used_pct": 10.5,
      "swap_used_pct": 0, "disk_used_pct": 5.9, "load1": 0.06,
      "net_rx_rate": 12.4, "net_tx_rate": 3.1 }
  ]
}
```

| window | points | step |
|---|---|---|
| `5m` (default) | up to 150 raw samples | 2 s |
| `1h` | up to 150 averaged buckets of 12 samples | 24 s |

Any other `window` value → 400. The rings live in the module's memory (~15 KB), nothing is written to disk.

### storage (RAID / ZFS / Btrfs, read-only)

```bash
curl -s localhost:7777/api/mod/storage/status | jq
```

```json
{
  "at": "2026-11-15T10:03:41Z",
  "md": [
    { "name": "md0", "level": "raid1", "state": "active", "status": "ok", "active": 2, "total": 2 }
  ],
  "zfs": [
    { "name": "rpool", "health": "ONLINE", "capacity": "42%" }
  ],
  "zfs_warn": "",
  "btrfs": [
    { "label": "data", "uuid": "1234-5678", "devices": 2 }
  ]
}
```

`status` for MD: `ok | degraded | resyncing | inactive`. `zfs_warn` is the output of `zpool status -x`
when a pool is unhealthy. `zpool`/`btrfs` are queried only if the binary is in `PATH`;
`/proc/mdstat` is always read. Cache — 10 s.

### alerts

```bash
curl -s localhost:7777/api/mod/alerts/status | jq
```

```json
{
  "at": "2026-11-15T10:03:41Z",
  "channels": ["webhook", "ntfy"],
  "repeat_after": "30m0s",
  "rules": [
    {
      "index": 0,
      "metric": "system.disk_used_pct", "op": ">", "value": 90, "for": "10m",
      "valid": true, "firing": false, "has_value": true, "last_value": 5.9
    },
    {
      "index": 1,
      "event": "module_error", "for": "0s",
      "valid": true, "firing": false
    }
  ],
  "last_sent": "2026-11-15T09:58:02Z",
  "queued": 0
}
```

`firing` — the condition triggered (after holding for `for`), `pending_since` — when the condition started holding.
For `event` rules `firing` is always `false`, in the panel the state is `armed`.

Delivery test:

```bash
curl -sX POST localhost:7777/api/mod/alerts/test | jq
# {"channels":["webhook"],"ok":true}
# 400 if no channel is configured
```

Generic webhook payload (POST, `Content-Type: application/json`):

```json
{
  "time": "2026-11-15T10:03:41Z",
  "host": "srv01",
  "kind": "metric",
  "rule": { "metric": "system.disk_used_pct", "op": ">", "value": 90, "for": "10m" },
  "subject": "system.disk_used_pct",
  "value": 91.7,
  "has_value": true,
  "message": "homelab-monitor: system.disk_used_pct = 91.70 (> 90 for 10m)"
}
```

`kind`: `metric | event | test`. For `event` — `subject` = module name, `detail` = error text, `rule.event` = `module_error`.
ntfy receives a POST to `ntfy_url` with the `message` as body (`text/plain`, header `Title: homelab-monitor`).
Telegram — POST `<telegram_api>/bot<token>/sendMessage` with `{chat_id, text, disable_web_page_preview}`.

Retries: 4 attempts per channel (0.5s, 1s, 2s pauses), an error after the last one is written to the log (`delivery failed`) and to `last_error`.

### echo (reference plugin)

```bash
curl -s localhost:7777/api/mod/echo/ping
# {"pong":true,"hits":3}
```

---

## GET /api/modules/{name}/schema

Description of a module's settings for the UI form (the module implements the optional `api.Schema`):

```bash
curl -s localhost:7777/api/modules/alerts/schema | jq
```

```json
[
  { "key": "webhook_url", "label": "Webhook URL", "help": "generic webhook: JSON payload POSTed on every alert", "type": "string" },
  { "key": "telegram_token", "label": "Telegram bot token", "help": "Token from @BotFather", "type": "secret" },
  { "key": "repeat_after", "label": "Repeat after", "help": "dedup window: the same alert is sent at most once per window",
    "type": "duration", "default": "30m" }
]
```

`type`: `string | bool | int | duration | list | secret`; `options` (if present) — a fixed choice.
404 — no such module or it doesn't implement `Schema`. In `GET /api/modules` the marker is `has_schema: true`.

`PUT /api/config` validates `modules.<name>.settings` against this schema before saving: types and `options`
of known fields are enforced, an empty value means "not set", unknown keys are stored as-is.
Error → `400 {"error":"modules.systemd.settings.allow_control: must be true or false"}`.

---

## GET /metrics (Prometheus)

Prometheus 0.0.4 text format, `Content-Type: text/plain; version=0.0.4`.
If `-token-file` is set, `/metrics` is closed the same way as `/api/*` (`Authorization: Bearer <token>`
or cookie; Prometheus knows `bearer_token_file`). Without `-token-file` — open.

```bash
curl -s -H 'Authorization: Bearer <token>' localhost:7777/metrics
```

```
# HELP homelab_up Whether the homelab-monitor process is up.
# TYPE homelab_up gauge
homelab_up 1
# HELP homelab_build_info Build information.
# TYPE homelab_build_info gauge
homelab_build_info{version="0.2.0",go="go1.27.4"} 1
# HELP homelab_uptime_seconds Process uptime in seconds.
# TYPE homelab_uptime_seconds gauge
homelab_uptime_seconds 312.5
# HELP homelab_module_up Whether a module is running (1) or not (0).
# TYPE homelab_module_up gauge
homelab_module_up{module="alerts"} 1
homelab_module_up{module="system"} 1
homelab_system_cpu_percent 1.25
homelab_system_disk_used_pct 83.5
homelab_systemd_units_failed 0
```

Module metrics are the same snapshot as `alerts` sees (`api.Metrics`), the key `<module>.<key>`
becomes `homelab_<module>_<key>` (everything not matching `[a-zA-Z0-9_]` becomes `_`).
Metrics are collected at most once per 5 seconds (shared snapshot cache).

Example Prometheus scrape config:

```yaml
scrape_configs:
  - job_name: homelab-monitor
    static_configs:
      - targets: ["srv01.lan:7777"]
    authorization:
      credentials_file: /etc/prometheus/homelab.token
```

---

## "Is the service alive" check

```bash
curl -fsS localhost:7777/api/status >/dev/null && echo up
```

There is no separate `/healthz`. For the systemd unit `Restart=on-failure` is enough — the process only dies
on a busy port or a broken config at startup.
