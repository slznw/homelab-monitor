# Config

[Русский](CONFIG_RU.md)

One file, JSON. The path is set by the `-config` flag, default `config.json` next to CWD.
If the file doesn't exist, it's created with defaults.

## Schema

```json
{
  "listen": "0.0.0.0:7777",
  "plugins_dir": "plugins",
  "log_buffer": 500,
  "modules": {
    "system": { "enabled": true },
    "storage": { "enabled": true },
    "systemd": {
      "enabled": true,
      "settings": { "allow_control": "false", "units": "" }
    },
    "alerts": {
      "enabled": false,
      "settings": { "webhook_url": "", "ntfy_url": "", "telegram_token": "", "telegram_chat_id": "" },
      "rules": [
        { "metric": "system.disk_used_pct", "op": ">", "value": 90, "for": "10m" },
        { "event": "module_error", "for": "0s" }
      ]
    }
  }
}
```

| key | type | default | meaning |
|---|---|---|---|
| `listen` | string | `0.0.0.0:7777` | HTTP address. Only changes on restart |
| `plugins_dir` | string | `plugins` | `.so` directory. Only changes on restart |
| `log_buffer` | int | `500` | ring log size, clamped to 50..10000. Applied on restart |
| `modules` | object | see below | keyed by module name |

`modules.<name>.enabled` — module on/off. A missing entry = module disabled.
`modules.<name>.settings` — flat string→string map, the module defines the whole schema.
`modules.<name>.rules` — typed list of alert rules (currently only the `alerts` module reads it).
Changing `rules` restarts the module just like changing `settings` does.
For modules implementing `api.Schema` (`alerts`, `systemd`, `docker`, `smart`), `settings` values
are validated by the core on `PUT /api/config` against types and `options`; in the UI it's easier to edit them with a form
(the `settings` button in the module card), the JSON editor remains for advanced use.

## Hot-reload semantics

The file is polled every 2 seconds by mtime+size.

| change | what happens |
|---|---|
| `modules.X.enabled` | module starts/stops immediately |
| `modules.X.settings` | module restarts (stop → init → start) |
| `listen`, `plugins_dir`, `log_buffer` | applied only after a process restart |
| broken JSON | the change is rejected, error goes to the log, the previous config keeps working, no repeated spam |
| new `.so` in `plugins_dir` | picked up on the next apply (i.e. on any config change or manually via enable/restart) |
| removed `.so` | module stops and disappears from the list (the code itself is not unloaded from memory — Go can't do that) |

A write from the UI (`PUT /api/config`) does an atomic replace: temp file in the same directory + rename.
A write error — the in-memory config stays unchanged.

## Built-in module settings

### system

No settings. Reads `/proc/stat`, `/proc/meminfo`, `/proc/net/dev`, `/proc/loadavg`,
`/proc/uptime`, `statfs("/")`.

Exposes:

- `GET /api/mod/system/snapshot` — JSON with all the numbers;
- `GET /api/mod/system/history?window=5m|1h` — metric history rings (150 points, ~15 KB of memory);
- `GET /api/mod/system/panel` — HTML fragment for the module card.

### storage

No settings. Read-only: `/proc/mdstat`, `zpool list -H -o name,health,capacity`
and `zpool status -x`, `btrfs filesystem show` (CLI utilities are queried only if present in `PATH`).

- `GET /api/mod/storage/status` — JSON: `md`, `zfs`, `zfs_warn`, `btrfs`, `errors`;
- `GET /api/mod/storage/panel` — HTML fragment.

### storage

Настроек нет. Только чтение: `/proc/mdstat`, `zpool list -H -o name,health,capacity`
и `zpool status -x`, `btrfs filesystem show` (CLI-утилиты опрашиваются, только если есть в `PATH`).

- `GET /api/mod/storage/status` — JSON: `md`, `zfs`, `zfs_warn`, `btrfs`, `errors`;
- `GET /api/mod/storage/panel` — HTML-фрагмент.

### systemd

| key | default | meaning |
|---|---|---|
| `allow_control` | `false` | allow start/stop/restart |
| `units` | `""` | comma-separated allowlist: `nginx.service,ssh.service`. Empty = nothing can be controlled |

Control is allowed only if `allow_control=true` **and** the unit is in `units`.
Reading the list requires no rights.

`GET /api/mod/systemd/units` — service list, `POST /api/mod/systemd/action`
with body `{"unit":"nginx.service","action":"restart"}`.

### alerts

| key | default | meaning |
|---|---|---|
| `webhook_url` | `""` | generic webhook: POST JSON (see `docs/API.md`) |
| `ntfy_url` | `""` | ntfy topic URL, e.g. `https://ntfy.sh/homelab-alerts`; body — notification text |
| `telegram_token` | `""` | Telegram Bot API token |
| `telegram_chat_id` | `""` | recipient chat_id; required together with the token |
| `telegram_api` | `https://api.telegram.org` | base URL of the Bot API (for your own Bot API server / tests) |
| `repeat_after` | `30m` | dedup window: the same alert at most once per `repeat_after`; while the condition holds — repeated once per window |

Channels can be combined: an empty field = that channel is off. No channels at all = alerts are evaluated but nothing is sent (the panel will show `last error: no delivery channels configured`).

Rules — `modules.alerts.rules`, an array:

| field | meaning |
|---|---|
| `metric` | metric name from the core snapshot: `<module>.<key>`, e.g. `system.disk_used_pct`, `storage.md_degraded`, `systemd.units_failed` |
| `op` | `>` `>=` `<` `<=` `==` `!=` |
| `value` | threshold |
| `for` | how long the condition must hold before firing (`0s`, `1m`, `10m`); default `0s` |
| `event` | alternative to a metric: a core event. Currently `module_error` (module failed to start/crashed) |

Metrics are published by modules implementing the optional `api.Metrics`:
`system.*` (cpu_percent, mem_used_pct, disk_used_pct, load1, …), `storage.*` (md_arrays, md_degraded, zfs_pools, zfs_unhealthy, btrfs_fs),
`systemd.*` (units_total, units_active, units_failed), `echo.pings` in the example plugin.
The snapshot is collected by the core at most once per 5 s, `alerts` polls it every 5 s.

Delivery: on firing — a POST without waiting for the response (`alerts` doesn't block the poll), retries with backoff (4 attempts: 0.5s → 1s → 2s → fail), delivery errors are visible in the log and in the module panel. A condition with `for` is considered reset if the metric disappeared (module stopped) or the condition stopped holding.

Routes: `GET /api/mod/alerts/status` — rules + state (`ok | pending | firing | armed | invalid`), `POST /api/mod/alerts/test` — send a test notification to all configured channels, `GET /api/mod/alerts/panel` — HTML.

## Command-line flags

| flag | meaning |
|---|---|
| `-config <path>` | config path (default `config.json`) |
| `-listen <addr>` | override `listen` for this run, without writing to the file |
| `-plugins <dir>` | override `plugins_dir` for this run |
| `-token-file <path>` | enable auth on `/api/*`: token = one line from the file (see `docs/API.md`) |
| `-tls-cert <path>` | TLS certificate (PEM); only enabled together with `-tls-key` |
| `-tls-key <path>` | TLS key (PEM); only enabled together with `-tls-cert` |
| `-version` | print version and exit |

## Logs

Nothing is written to disk: an in-memory ring buffer (`log_buffer` entries) + duplication
to stderr, from where journald picks it up. The Logs page reads `/api/logs/stream` (SSE).
A slow subscriber doesn't slow the logger — entries for it are dropped.
