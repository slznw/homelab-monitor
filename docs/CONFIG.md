# Конфиг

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
    "systemd": {
      "enabled": true,
      "settings": { "allow_control": "false", "units": "" }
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

## Флаги командной строки

| флаг | смысл |
|---|---|
| `-config <path>` | путь к конфигу (по умолчанию `config.json`) |
| `-listen <addr>` | переопределить `listen` на этот запуск, без записи в файл |
| `-plugins <dir>` | переопределить `plugins_dir` на этот запуск |
| `-version` | напечатать версию и выйти |

## Логи

Ничего не пишется на диск: кольцевой буфер в памяти (`log_buffer` записей) + дублирование
в stderr, откуда его забирает journald. Страница Logs читает `/api/logs/stream` (SSE).
Медленный подписчик не тормозит логгер — записи для него дропаются.
