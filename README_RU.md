# homelab-monitor

[English](README.md)

Free, simple, lightweight monitor for homelabs. Runs on GOlang. Plugins support!

[![ci](https://github.com/slznw/homelab-monitor/actions/workflows/ci.yml/badge.svg)](https://github.com/slznw/homelab-monitor/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/slznw/homelab-monitor?include_prereleases&sort=semver)](https://github.com/slznw/homelab-monitor/releases)
[![license](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Мониторинг и управление домашним сервером: один бинарник, встроенный веб-интерфейс, модульная начинка.
Целевая система — Debian/Ubuntu server.

```
бинарник 7 МБ (stripped) · heap 0.5–1.5 МБ · RSS 8–17 МБ (как считать) · 0 внешних зависимостей
```

Heap — это то, что реально занимает приложение; RSS плавает от того, как ОС/контейнер считает
file-backed страницы бинарника. В `docker stats` тот же процесс — ~6 MiB.

<img width="1919" height="912" alt="image" src="https://github.com/user-attachments/assets/6de386fb-77ec-46a1-89b5-6e8caed107a0" />

## Что уже есть

- **Dashboard** — CPU, RAM, swap, диск, сеть, load, uptime с `/proc`, обновление каждые 2 с;
  в карточке System — sparkline CPU/RAM за 5 минут или час (голый SVG, без библиотек).
- **Modules** — список модулей, состояние, enable/disable/restart, панель модуля прямо в карточке.
  <img width="1919" height="912" alt="image" src="https://github.com/user-attachments/assets/1ddd7e4a-f6a3-4038-af36-f8d57fde65d1" />
  
- **Settings** — правка `config.json` из UI с валидацией и hot-apply.
  <img width="1919" height="909" alt="image" src="https://github.com/user-attachments/assets/009824b2-e53a-4274-be14-f25213421bbc" />
  
- **Logs** — кольцевой буфер в памяти + SSE-стрим, фильтр по уровню, ничего не пишется на диск.
  <img width="1918" height="913" alt="image" src="https://github.com/user-attachments/assets/3076d9ab-a7cd-47cc-bd2c-18d7937cb61f" />
  
- **systemd** — список сервисов, управление только для явно разрешённых юнитов.
  <img width="1919" height="912" alt="image" src="https://github.com/user-attachments/assets/f3523458-372b-4245-a32e-652e436ab36d" />
  
- **Storage** — RAID (mdstat), ZFS и Btrfs, только чтение: статус, деградация, resync.
- **Alerts** — правила на метрики и события (`modules.alerts.rules`), доставка в generic webhook / ntfy / Telegram, дедупликация и ретраи.
- **Prometheus** — `GET /metrics`: ядро + метрики модулей (`homelab_system_cpu_percent`, …), под тем же токеном, если включён `-token-file`.

Модули двух видов:

| вид | как добавить | цена |
|---|---|---|
| встроенный | пакет в `internal/modules/...` + blank import | 0 |
| плагин `.so` | файл в `plugins_dir`, подхват на лету | копия runtime в памяти |

## Быстрый старт в Docker (тест)

```bash
docker compose up --build          # http://localhost:7777
```

Образ собирается в два этапа: `golang:1.27-bookworm` (cgo + reference-плагин `echo.so`
тем же toolchain'ом) → `debian:bookworm-slim`, non-root, конфиг из `deploy/config.docker.json`.
Внутри контейнера модуль `system` работает (`/proc` общий), `systemd` выключен — pid 1 там
не systemd, управлять нечем.

## Сборка напрямую

Клонируем и собираем на самой машине (Debian/Ubuntu), нужен `golang` >= 1.22 и `build-essential`:

```bash
sudo apt install -y golang build-essential
git clone https://github.com/slznw/homelab-monitor.git
cd homelab-monitor
make build        # bin/homelab-monitor, cgo включён: нужен для плагинов
make plugins      # plugins/echo.so, пример
```

Запуск:

```bash
./bin/homelab-monitor -config config.json
# http://<host>:7777
```

При первом старте `config.json` создаётся сам, с включёнными `system` и `systemd` (только чтение).

## Структура

```
cmd/homelab-monitor/    main: флаги, сигналы, http.Server
internal/config/        config.json: загрузка, валидация, атомарная запись, watch
internal/logbuf/        кольцевой лог + подписчики SSE
internal/hub/           реестр модулей, lifecycle, плагины
internal/web/           HTTP API + встроенный UI (go:embed)
internal/modules/       встроенные модули: alerts, system, storage, systemd
pkg/api/                контракт модуля (единственный импорт для сторонних модулей)
examples/echo-module/   референсный плагин, отдельный go.mod
docs/                   DEPLOY.md, CONFIG.md, MODULES.md
```

## API

| метод | путь | что делает |
|---|---|---|
| GET | `/api/status` | версия, uptime, listen, heap/sys, счётчик модулей |
| GET | `/api/modules` | список модулей с состоянием |
| POST | `/api/modules/{name}/enable\|disable\|restart` | управление модулем |
| GET | `/api/widgets` | карточки dashboard от запущенных модулей |
| GET | `/api/logs?limit=N` | последние записи лога |
| GET | `/api/logs/stream` | SSE-поток лога |
| GET/PUT | `/api/config` | чтение/запись конфига |
| ANY | `/api/mod/{name}/{path}` | роут самого модуля |
| POST | `/api/login` | обмен токена на HttpOnly cookie (когда включён `-token-file`) |
| POST | `/api/logout` | сброс cookie |
| GET | `/metrics` | Prometheus-формат: ядро + метрики модулей |

## Безопасность

По умолчанию аутентификации нет — LAN-only. Наружу не выставлять, либо включить аутентификацию
и TLS флагами `-token-file`, `-tls-cert`/`-tls-key`, либо ставить reverse-proxy с TLS и basic-auth
перед ним. Подробности и харденинг systemd-юнита — в [docs/DEPLOY.md](docs/DEPLOY_RU.md).

## Документация

- [docs/DEPLOY.md](docs/DEPLOY_RU.md) — развёртывание на Debian/Ubuntu, юнит, права на systemctl, reverse-proxy.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE_RU.md) — как устроен код: слои, карта файлов, потоки данных, локи, отказы.
- [docs/API.md](docs/API_RU.md) — все эндпоинты с примерами JSON и curl.
- [docs/OPERATIONS.md](docs/OPERATIONS_RU.md) — эксплуатация и runbook: симптом → причина → лечение.
- [docs/CONFIG.md](docs/CONFIG_RU.md) — все ключи конфига и семантика hot-reload.
- [docs/MODULES.md](docs/MODULES_RU.md) — как писать модули (каркас есть, полный гайд — TODO).
- [docs/ROADMAP.md](docs/ROADMAP_RU.md) — что предлагаю добавить дальше, с ценой и рисками.

## Лицензия

[MIT](LICENSE).
