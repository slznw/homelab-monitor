# Конфиг

[English](CONFIG.md)

Один файл, JSON. Путь задаётся флагом `-config`, по умолчанию `config.json` рядом с CWD.
Если файла нет — создаётся с дефолтами.

## Схема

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

| ключ | тип | дефолт | смысл |
|---|---|---|---|
| `listen` | string | `0.0.0.0:7777` | адрес HTTP. Меняется только рестартом |
| `plugins_dir` | string | `plugins` | каталог `.so`. Меняется только рестартом |
| `log_buffer` | int | `500` | размер кольцевого лога, клампится в 50..10000. Применяется рестартом |
| `modules` | object | см. ниже | по ключу = имя модуля |

`modules.<name>.enabled` — вкл/выкл модуля. Отсутствие записи = модуль выключен.
`modules.<name>.settings` — плоский map string→string, схему целиком определяет модуль.
`modules.<name>.rules` — типизированный список правил алертов (пока читает только модуль `alerts`).
Изменение `rules` перезапускает модуль так же, как изменение `settings`.
Для модулей, реализующих `api.Schema` (`alerts`, `systemd`, `docker`, `smart`), значения `settings`
валидируются ядром на `PUT /api/config` по типам и `options`; в UI их удобнее править формой
(кнопка `settings` в карточке модуля), JSON-редактор остаётся для advanced.

## Семантика hot-reload

Файл опрашивается каждые 2 секунды по mtime+size.

| изменение | что происходит |
|---|---|
| `modules.X.enabled` | модуль запускается/останавливается сразу |
| `modules.X.settings` | модуль перезапускается (stop → init → start) |
| `listen`, `plugins_dir`, `log_buffer` | применяются только после рестарта процесса |
| битый JSON | изменение отклоняется, ошибка уходит в лог, работает прошлый конфиг, повторно об ошибке не спамит |
| новый `.so` в `plugins_dir` | подхватывается при следующем apply (то есть при любом изменении конфига или вручную через enable/restart) |
| удалённый `.so` | модуль останавливается и исчезает из списка (сам код из памяти не выгружается — Go так не умеет) |

Запись из UI (`PUT /api/config`) делает атомарную замену: temp-файл в том же каталоге + rename.
Ошибка записи — конфиг в памяти не меняется.

## Настройки встроенных модулей

### system

Настроек нет. Читает `/proc/stat`, `/proc/meminfo`, `/proc/net/dev`, `/proc/loadavg`,
`/proc/uptime`, `statfs("/")`.

Отдаёт:

- `GET /api/mod/system/snapshot` — JSON со всеми цифрами;
- `GET /api/mod/system/history?window=5m|1h` — кольца истории метрик (150 точек, ~15 КБ памяти);
- `GET /api/mod/system/panel` — HTML-фрагмент для карточки модуля.

### storage

Настроек нет. Только чтение: `/proc/mdstat`, `zpool list -H -o name,health,capacity`
и `zpool status -x`, `btrfs filesystem show` (CLI-утилиты опрашиваются, только если есть в `PATH`).

- `GET /api/mod/storage/status` — JSON: `md`, `zfs`, `zfs_warn`, `btrfs`, `errors`;
- `GET /api/mod/storage/panel` — HTML-фрагмент.

### systemd

| ключ | дефолт | смысл |
|---|---|---|
| `allow_control` | `false` | разрешить start/stop/restart |
| `units` | `""` | allowlist через запятую: `nginx.service,ssh.service`. Пусто = управлять нельзя ничем |

Управление разрешено только если `allow_control=true` **и** юнит есть в `units`.
Чтение списка прав не требует.

`GET /api/mod/systemd/units` — список сервисов, `POST /api/mod/systemd/action`
с телом `{"unit":"nginx.service","action":"restart"}`.

### alerts

| ключ | дефолт | смысл |
|---|---|---|
| `webhook_url` | `""` | generic webhook: POST JSON (см. `docs/API.md`) |
| `ntfy_url` | `""` | URL топика ntfy, например `https://ntfy.sh/homelab-alerts`; тело — текст уведомления |
| `telegram_token` | `""` | токен бота Telegram Bot API |
| `telegram_chat_id` | `""` | chat_id получателя; нужен вместе с токеном |
| `telegram_api` | `https://api.telegram.org` | базовый URL Bot API (для своего Bot API server / тестов) |
| `repeat_after` | `30m` | окно дедупликации: одно и то же не чаще раза в `repeat_after`; пока условие держится — повтор раз в окно |

Каналы можно комбинировать: пустое поле = канал выключен. Ни одного канала = алерты считаются, но ничего не отправляют (в панели будет `last error: no delivery channels configured`).

Правила — `modules.alerts.rules`, массив:

| поле | смысл |
|---|---|
| `metric` | имя метрики из снимка ядра: `<module>.<key>`, например `system.disk_used_pct`, `storage.md_degraded`, `systemd.units_failed` |
| `op` | `>` `>=` `<` `<=` `==` `!=` |
| `value` | порог |
| `for` | сколько условие должно держаться до срабатывания (`0s`, `1m`, `10m`); по умолчанию `0s` |
| `event` | альтернатива метрике: событие ядра. Сейчас есть `module_error` (модуль не смог стартовать/упал) |

Метрики публикуют модули, реализующие опциональный `api.Metrics`:
`system.*` (cpu_percent, mem_used_pct, disk_used_pct, load1, …), `storage.*` (md_arrays, md_degraded, zfs_pools, zfs_unhealthy, btrfs_fs),
`systemd.*` (units_total, units_active, units_failed), `echo.pings` у плагина-примера.
Снимок собирается ядром не чаще раза в 5 с, `alerts` опрашивает его каждые 5 с.

Доставка: при срабатывании — POST без ожидания ответа (`alerts` не блокирует опрос), ретраи с backoff (4 попытки: 0.5s → 1s → 2s → fail), ошибки доставки видны в логе и в панели модуля. Условие с `for` считается сброшенным, если метрика пропала (модуль остановлен) или условие перестало держаться.

Роуты: `GET /api/mod/alerts/status` — правила + состояние (`ok | pending | firing | armed | invalid`), `POST /api/mod/alerts/test` — отправить тестовое уведомление во все настроенные каналы, `GET /api/mod/alerts/panel` — HTML.

## Флаги командной строки

| флаг | смысл |
|---|---|
| `-config <path>` | путь к конфигу (по умолчанию `config.json`) |
| `-listen <addr>` | переопределить `listen` на этот запуск, без записи в файл |
| `-plugins <dir>` | переопределить `plugins_dir` на этот запуск |
| `-token-file <path>` | включить auth на `/api/*`: токен = одна строка из файла (см. `docs/API.md`) |
| `-tls-cert <path>` | TLS-сертификат (PEM); включается только вместе с `-tls-key` |
| `-tls-key <path>` | TLS-ключ (PEM); включается только вместе с `-tls-cert` |
| `-version` | напечатать версию и выйти |

## Логи

Ничего не пишется на диск: кольцевой буфер в памяти (`log_buffer` записей) + дублирование
в stderr, откуда его забирает journald. Страница Logs читает `/api/logs/stream` (SSE).
Медленный подписчик не тормозит логгер — записи для него дропаются.
