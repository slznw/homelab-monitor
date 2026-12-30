# homelab-monitor

[Русский](README_RU.md)

Free, simple, lightweight monitor for homelabs. Runs on GOlang. Plugins support!

[![ci](https://github.com/slznw/homelab-monitor/actions/workflows/ci.yml/badge.svg)](https://github.com/slznw/homelab-monitor/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/slznw/homelab-monitor?include_prereleases&sort=semver)](https://github.com/slznw/homelab-monitor/releases)
[![license](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Monitoring and control for a home server: one binary, built-in web UI, modular guts.
Target system — Debian/Ubuntu server.

```
binary 7 MB (stripped) · heap 0.5–1.5 MB · RSS 8–17 MB (how it's counted) · 0 external dependencies
```

Heap is what the app actually occupies; RSS fluctuates depending on how the OS/container counts
file-backed pages of the binary. In `docker stats` the same process shows ~6 MiB.

<img width="1919" height="912" alt="image" src="https://github.com/user-attachments/assets/85ca7aea-d788-4c55-9f10-ad8a43d85a70" />


## What's already here

- **Dashboard** — CPU, RAM, swap, disk, net, load, uptime from `/proc`, refreshed every 2 s;
  the System card has CPU/RAM sparklines for 5 minutes or an hour (bare SVG, no libraries).
- **Modules** — module list, state, enable/disable/restart, module panel right inside the card.
  <img width="1919" height="912" alt="image" src="https://github.com/user-attachments/assets/1ddd7e4a-f6a3-4038-af36-f8d57fde65d1" />

- **Settings** — editing `config.json` from the UI with validation and hot-apply.
  <img width="1919" height="909" alt="image" src="https://github.com/user-attachments/assets/009824b2-e53a-4274-be14-f25213421bbc" />

- **Logs** — in-memory ring buffer + SSE stream, level filter, nothing is written to disk.
  <img width="1918" height="913" alt="image" src="https://github.com/user-attachments/assets/3076d9ab-a7cd-47cc-bd2c-18d7937cb61f" />

- **systemd** — service list, control only for explicitly allowed units.
  <img width="1919" height="912" alt="image" src="https://github.com/user-attachments/assets/f3523458-372b-4245-a32e-652e436ab36d" />

- **Storage** — RAID (mdstat), ZFS and Btrfs, read-only: status, degradation, resync.
- **Alerts** — rules on metrics and events (`modules.alerts.rules`), delivery to generic webhook / ntfy / Telegram, dedup and retries.
- **Prometheus** — `GET /metrics`: core + module metrics (`homelab_system_cpu_percent`, …), behind the same token if `-token-file` is set.

Two kinds of modules:

| kind | how to add | cost |
|---|---|---|
| built-in | package in `internal/modules/...` + blank import | 0 |
| `.so` plugin | file in `plugins_dir`, picked up on the fly | a copy of the runtime in memory |

## Quick start in Docker (test)

```bash
docker compose up --build          # http://localhost:7777
```

The image is built in two stages: `golang:1.27-bookworm` (cgo + reference plugin `echo.so`
with the same toolchain) → `debian:bookworm-slim`, non-root, config from `deploy/config.docker.json`.
Inside the container the `system` module works (`/proc` is shared), `systemd` is off — pid 1 there
is not systemd, there is nothing to control.

## Building directly

Clone and build on the target machine itself (Debian/Ubuntu), you need `golang` >= 1.22 and `build-essential`:

```bash
sudo apt install -y golang build-essential
git clone https://github.com/slznw/homelab-monitor.git
cd homelab-monitor
make build        # bin/homelab-monitor, cgo enabled: required for plugins
make plugins      # plugins/echo.so, example
```

Run:

```bash
./bin/homelab-monitor -config config.json
# http://<host>:7777
```

On first start `config.json` is created automatically, with `system` and `systemd` enabled (read-only).

## Layout

```
cmd/homelab-monitor/    main: flags, signals, http.Server
internal/config/        config.json: load, validate, atomic write, watch
internal/logbuf/        ring log + SSE subscribers
internal/hub/           module registry, lifecycle, plugins
internal/web/           HTTP API + embedded UI (go:embed)
internal/modules/       built-in modules: alerts, system, storage, systemd
pkg/api/                module contract (the only import for third-party modules)
examples/echo-module/   reference plugin, separate go.mod
docs/                   DEPLOY.md, CONFIG.md, MODULES.md
```

## API

| method | path | what it does |
|---|---|---|
| GET | `/api/status` | version, uptime, listen, heap/sys, module counter |
| GET | `/api/modules` | module list with state |
| POST | `/api/modules/{name}/enable\|disable\|restart` | module control |
| GET | `/api/widgets` | dashboard cards from running modules |
| GET | `/api/logs?limit=N` | latest log entries |
| GET | `/api/logs/stream` | SSE log stream |
| GET/PUT | `/api/config` | read/write config |
| ANY | `/api/mod/{name}/{path}` | the module's own route |
| POST | `/api/login` | exchange token for an HttpOnly cookie (when `-token-file` is set) |
| POST | `/api/logout` | clear the cookie |
| GET | `/metrics` | Prometheus format: core + module metrics |

## Security

No authentication by default — LAN-only. Don't expose it to the internet, or enable authentication
and TLS with the `-token-file`, `-tls-cert`/`-tls-key` flags, or put a reverse-proxy with TLS and basic-auth
in front. Details and systemd unit hardening — in [docs/DEPLOY.md](docs/DEPLOY.md).

## Documentation

- [docs/DEPLOY.md](docs/DEPLOY.md) — deployment on Debian/Ubuntu, unit, systemctl permissions, reverse-proxy.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — how the code works: layers, file map, data flows, locks, failures.
- [docs/API.md](docs/API.md) — all endpoints with JSON and curl examples.
- [docs/OPERATIONS.md](docs/OPERATIONS.md) — operations and runbook: symptom → cause → cure.
- [docs/CONFIG.md](docs/CONFIG.md) — all config keys and hot-reload semantics.
- [docs/MODULES.md](docs/MODULES.md) — how to write modules (skeleton is there, full guide is a TODO).
- [docs/ROADMAP.md](docs/ROADMAP.md) — what I propose to add next, with cost and risks.

## License

[MIT](LICENSE).
