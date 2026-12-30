# HTTP API

[English](API.md)

Всё, что умеет сервер.

Базовый формат ошибок — всегда JSON:

```json
{"error": "unknown module \"foo\""}
```

Коды: `400` — плохой запрос/входные данные, `403` — запрещено настройками/CSRF,
`404` — нет модуля/роута, `405` — не тот метод, `401` — нет/неверные креды (если включён `-token-file`),
`500`/`502` — сбой внутри.

---

## Аутентификация

По умолчанию выключена (LAN-only). Включается флагом `-token-file <path>`: токен — одна строка
в файле (лучше `chmod 600`). Когда включена, все `/api/*` требуют одно из двух:

- `Authorization: Bearer <token>` — для скриптов и curl;
- cookie `hl_session` (`HttpOnly`, `SameSite=Strict`, `Secure` под TLS/`X-Forwarded-Proto: https`),
  которую выдаёт `POST /api/login` с телом `{"token":"..."}`. Значение cookie — HMAC от токена,
  сам токен в браузере не лежит.

Без кредов — `401 {"error":"unauthorized"}` + `WWW-Authenticate: Bearer`. Исключения: `/api/login`,
`/api/logout` и статика UI (`/`, `/app.js`, `/style.css`) — форма логина должна грузиться.

CSRF: при аутентификации cookie небезопасные методы (`POST`/`PUT`/`DELETE`/`PATCH`) требуют
`Origin` (или `Referer`) с тем же `Host`, иначе `403 {"error":"cross-origin request rejected"}`.
Запросы с `Authorization: Bearer` этой проверке не подвержены.

```bash
# bearer
curl -s -H 'Authorization: Bearer <token>' localhost:7777/api/status | jq

# cookie-сессия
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

`mem.heap_alloc` — то, что реально занято приложением (не RSS). `auth` — `true`, когда задан `-token-file`.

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

- `source`: `builtin` либо `plugin:<файл>`.
- `state`: `running` | `stopped` | `error`.
- `message` появляется только когда есть что сказать (ошибка, сообщение модуля).
- `has_panel`: есть ли роут `panel` (иначе кнопка «panel» в UI не рисуется).

---

## POST /api/modules/{name}/{op}

`op` = `enable` | `disable` | `restart`.

```bash
curl -sX POST localhost:7777/api/modules/systemd/enable
# {"ok":true}
```

`enable`/`disable` **пишут `config.json`** (то же, что правка файла руками).
`restart` конфиг не трогает, просто stop → start.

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

`hint` — `ok` | `warn` | `crit` | отсутствует. В UI это цвет значения.

Виджет, который не уложился в 3 секунды, в ответ не попадает (не ошибка, просто нет карточки).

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

`limit` по умолчанию 200, больше размера кольца не отдаст. `fields` появляется, если модуль
передал пары ключ-значение в логгер.

---

## GET /api/logs/stream (SSE)

```bash
curl -N localhost:7777/api/logs/stream
```

```
data: {"seq":14,"time":"...","level":"info","module":"system","message":"sampler started"}

: ping

```

- при подключении реплеится последние 100 записей;
- `: ping` каждые 20 секунд — keep-alive;
- заголовки `Cache-Control: no-cache`, `X-Accel-Buffering: no`;
- фильтрация по уровню — на клиенте (всё равно всё приходит).

---

## GET /api/config

Текущий конфиг целиком (с учётом `-listen`/`-plugins` оверрайдов этого запуска).

## PUT /api/config

```bash
curl -sX PUT localhost:7777/api/config \
  -H 'Content-Type: application/json' \
  --data @config.json
```

- тело ≤ 1 МиБ, неизвестные ключи **отклоняются** (`DisallowUnknownFields`) — опечатка в ключе
  даст 400, а не тихо проигнорируется;
- конфиг нормализуется (клэмпы) и пишется атомарно;
- ответ — сохранённый конфиг;
- применение: `listen`/`plugins_dir`/`log_buffer` требуют рестарта, остальное — сразу.

---

## /api/mod/{name}/{path}

Прозрачная передача в модуль. Доступно только пока модуль `running`.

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

Все размеры — байты, `*_rate` — байты в секунду, `load` — три значения loadavg.

```bash
curl -s localhost:7777/api/mod/system/panel    # HTML-фрагмент для UI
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

Список кэшируется на 10 секунд.

Действие:

```bash
curl -sX POST localhost:7777/api/mod/systemd/action \
  -H 'Content-Type: application/json' \
  -d '{"unit":"nginx.service","action":"restart"}'
# {"ok":true,"output":""}
```

Проверки по порядку: `allow_control` (403) → юнит в allowlist (403) → имя по regex (400) →
`action` ∈ {start,stop,restart} (400). Ошибка `systemctl` → 502 с полем `output`.

### system — история метрик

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

| окно | точки | шаг |
|---|---|---|
| `5m` (по умолчанию) | до 150 сырых сэмплов | 2 с |
| `1h` | до 150 усреднённых бакетов по 12 сэмплов | 24 с |

Другое значение `window` → 400. Кольца живут в памяти модуля (~15 КБ), на диск ничего не пишется.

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

`status` у MD: `ok | degraded | resyncing | inactive`. `zfs_warn` — вывод `zpool status -x`,
когда пул не здоров. `zpool`/`btrfs` опрашиваются только если бинарник есть в `PATH`;
`/proc/mdstat` читается всегда. Кэш — 10 с.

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

`firing` — условие сработало (после удержания `for`), `pending_since` — когда условие начало держаться.
Для `event`-правил `firing` всегда `false`, в панели состояние `armed`.

Тест доставки:

```bash
curl -sX POST localhost:7777/api/mod/alerts/test | jq
# {"channels":["webhook"],"ok":true}
# 400, если ни один канал не настроен
```

Payload generic webhook (POST, `Content-Type: application/json`):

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

`kind`: `metric | event | test`. Для `event` — `subject` = имя модуля, `detail` = текст ошибки, `rule.event` = `module_error`.
ntfy получает POST на `ntfy_url` с телом `message` (`text/plain`, заголовок `Title: homelab-monitor`).
Telegram — POST `<telegram_api>/bot<token>/sendMessage` с `{chat_id, text, disable_web_page_preview}`.

Ретраи: 4 попытки на канал (0.5s, 1s, 2s паузы), ошибка после последней пишется в лог (`delivery failed`) и в `last_error`.

### echo (референсный плагин)

```bash
curl -s localhost:7777/api/mod/echo/ping
# {"pong":true,"hits":3}
```

---

## GET /api/modules/{name}/schema

Описание настроек модуля для UI-формы (модуль реализует опциональный `api.Schema`):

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

`type`: `string | bool | int | duration | list | secret`; `options` (если задан) — фиксированный выбор.
404 — модуля нет или он не реализует `Schema`. В `GET /api/modules` признак — `has_schema: true`.

`PUT /api/config` валидирует `modules.<name>.settings` по этой схеме до сохранения: типы и `options` известных
полей обязательны, пустое значение = «не задано», неизвестные ключи сохраняются как есть.
Ошибка → `400 {"error":"modules.systemd.settings.allow_control: must be true or false"}`.

---

## GET /metrics (Prometheus)

Текстовый формат Prometheus 0.0.4, `Content-Type: text/plain; version=0.0.4`.
Если включён `-token-file`, `/metrics` закрыт так же, как `/api/*` (`Authorization: Bearer <token>`
или cookie; Prometheus умеет `bearer_token_file`). Без `-token-file` — открыт.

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

Метрики модулей — тот же снимок, что у `alerts` (`api.Metrics`), ключ `<module>.<key>`
превращается в `homelab_<module>_<key>` (всё, что не `[a-zA-Z0-9_]`, — в `_`).
Метрики собираются не чаще раза в 5 секунд (общий кэш снимка).

Пример scrape-конфига Prometheus:

```yaml
scrape_configs:
  - job_name: homelab-monitor
    static_configs:
      - targets: ["srv01.lan:7777"]
    authorization:
      credentials_file: /etc/prometheus/homelab.token
```

---

## Проверка «живой ли сервис»

```bash
curl -fsS localhost:7777/api/status >/dev/null && echo up
```

Отдельного `/healthz` нет. Для systemd-юнита достаточно `Restart=on-failure` — процесс падает
только при занятом порте или битом конфиге на старте.
