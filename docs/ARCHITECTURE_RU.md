# Архитектура

[English](ARCHITECTURE.md)

Документ для случая «надо разобраться без меня». Здесь: из чего состоит код, почему именно так,
что происходит в каждом сценарии и где заканчиваются возможности текущей версии.

Версия кода на момент написания: 0.1.0. Объём: ~2400 строк Go + ~540 строк статики.

---

## 1. Общая картина

```
                        ┌──────────────────────────────────────────────┐
   браузер  ──────────► │  internal/web  (http.ServeMux, recoverMW)     │
   (index.html+app.js)  │    /api/status   /api/widgets   /api/logs/... │
                        │    /api/config   /api/mod/{name}/{path}       │
                        └───────┬──────────────┬────────────────┬──────┘
                                │              │                │
                    ┌───────────▼───┐  ┌───────▼──────┐  ┌──────▼─────────┐
                    │ internal/hub  │  │ logbuf.Buffer│  │ config.Store   │
                    │ реестр и      │  │ кольцо логов │  │ файл + копия   │
                    │ lifecycle     │  │ + SSE подпис.│  │ + watch(2s)    │
                    └───┬───────┬───┘  └──────▲───────┘  └──────┬─────────┘
                        │       │             │                 │
        ┌───────────────▼─┐   ┌─▼─────────────┴──┐   ┌──────────▼─────────┐
        │ встроенные      │   │ плагины .so      │   │ pkg/api (контракт) │
        │ modules/system  │   │ plugin.Open()    │   │ Module, Host, Logger│
        │ modules/systemd │   │ symbol "Module"  │   └────────────────────┘
        └─────────────────┘   └──────────────────┘
```

Правило зависимостей (важно, иначе код сгниёт):

```
pkg/api          → только stdlib                (импортируется всеми, сам никого)
internal/*       → stdlib + pkg/api + другие internal
modules/*        → stdlib + pkg/api  (НИКОГДА internal/*: модуль может быть .so)
cmd/*            → всё
```

Если модулю понадобился `internal/hub` — это признак, что функциональность должна переехать
в `pkg/api` (новый метод `Host`), а не в импорт.

---

## 2. Карта репозитория

| файл | строк | за что отвечает |
|---|---:|---|
| `cmd/homelab-monitor/main.go` | 84 | флаги, сборка графа объектов, `http.Server`, сигналы, graceful shutdown |
| `internal/config/config.go` | 292 | схема конфига, дефолты, клэмпы, атомарная запись, watch по mtime |
| `internal/logbuf/logbuf.go` | 122 | кольцевой буфер логов, нумерация `Seq`, подписчики SSE |
| `internal/hub/hub.go` | 537 | реестр модулей, состояния, apply, таймауты, panic-safety, host |
| `internal/hub/plugins_cgo.go` | 53 | загрузка `.so` (linux + cgo) |
| `internal/hub/plugins_other.go` | 10 | заглушка: плагины недоступны |
| `internal/web/server.go` | 218 | роутер, все HTTP-хендлеры, SSE, встроенная статика |
| `internal/web/static/index.html` | 24 | каркас страницы: хедер, nav, `#view`, подключение app.js |
| `internal/web/static/app.js` | 315 | SPA на hash-роутинге, polling, SSE, панели модулей |
| `internal/web/static/style.css` | 203 | тёмная тема, карточки, лог, бейджи |
| `internal/modules/system/system_linux.go` | 392 | метрики из `/proc` + `statfs`, виджет, панель, JSON-роут |
| `internal/modules/system/system_other.go` | 21 | заглушка для не-Linux |
| `internal/modules/systemd/systemd_linux.go` | 308 | список юнитов, allowlist, действия через `systemctl`, панель |
| `internal/modules/systemd/systemd_other.go` | 23 | заглушка для не-Linux |
| `pkg/api/api.go` | 98 | `Module`, `Host`, `Logger`, `Widget`, `Status`, `Register` |
| `examples/echo-module/main.go` | 73 | референсный плагин: виджет, панель, роут `ping` |
| `examples/echo-module/go.mod` | — | отдельный модуль, `replace` на корень |
| `Dockerfile`, `docker-compose.yml` | — | сборка в два этапа + запуск |
| `deploy/*` | — | юнит systemd, polkit-правило, docker-конфиг |
| `docs/*` | — | эта и остальные документики |

---

## 3. Старт процесса

`main()` по шагам:

1. **флаги** — `-config`, `-listen`, `-plugins`, `-version`.
2. **`config.Open(path)`** — читает файл; если его нет, пишет дефолт (`config.Default()`).
   Битый JSON на старте — фатальная ошибка (`log.Fatalf`), потому что работать без конфига не с чем.
3. **`-listen` / `-plugins`** — `store.Override()`: меняют конфиг **только в памяти**, в файл не пишут
   (чтобы тестовый запуск не портил боевой конфиг).
4. **`logbuf.New(cfg.LogBuffer)`** — кольцо логов.
5. **`hub.New(store, buf)`** — регистрирует встроенные модули из `api.All()`
   (они попали туда через `init()` в своих пакетах, подключённых blank-импортами в `main.go`).
6. **`hub.Boot(cfg)`** — warn про плагины, если сборка без cgo; `reconcilePlugins` + `Apply(cfg)`.
7. **`http.Server`** — `ReadHeaderTimeout: 5s`, `IdleTimeout: 120s`,
   **`WriteTimeout` не выставлен намеренно**: SSE-поток живёт минутами и WriteTimeout его бы рвал.
8. **`signal.NotifyContext(SIGINT, SIGTERM)`**, горутина `store.Watch(2s, ...)`.
9. `ListenAndServe` в отдельной горутине; в главной — `select` на сигнал или ошибку листенера.
10. **shutdown**: `srv.Shutdown(5s)` → `hub.Shutdown()` (стоп всех модулей параллельно).
    Плагины не выгружаются — процесс всё равно завершается.

---

## 4. Конфиг (`internal/config`)

### Модель

```go
type Module struct {
    Enabled  bool
    Settings map[string]string   // плоский: схему знает только модуль
}
type Config struct {
    Listen     string
    PluginsDir string
    LogBuffer  int
    Modules    map[string]Module   // по ключу = имя модуля
}
```

Почему `Settings` — плоский `string→string`: ядро не должно знать про поля чужих модулей.
Цена: UI редактирует JSON руками, без форм (см. ROADMAP).

### Инварианты

- `Normalize()` вызывается **после любого** чтения/записи: `listen` непустой, `plugins_dir`
  непустой, `log_buffer` в 50..10000, `Modules` и `Settings` не nil.
- Наружу конфиг отдаётся **копией** (`clone()`): вызывающий не может случайно поменять живое
  состояние в обход `Store`.
- Запись **атомарная**: temp-файл в том же каталоге → `chmod 0644` → `rename`.
  На Windows `rename` поверх существующего файла падает, поэтому есть fallback `remove + rename`.
  Это тот же код, что работает на сервере, поэтому fallback не удаляем.

### Watch

Горутина, шаг 2 секунды, сравнивает `mtime + size` файла с запомненным отпечатком.

- Отпечаток изменился и файл **парсится** → `reload()` → `onChange(cfg)` (в main это `hub.Apply`).
- Отпечаток изменился и файл **битый** → `markBad()` запоминает отпечаток, `onErr(err)` в лог.
  Повторно о том же битом файле не сообщаем — иначе лог превращается в спам каждые 2 секунды.
- Файл вернулся к предыдущему (уже применённому) состоянию → сравнение с `bad*` не совпадёт,
  сработает обычная ветка; если совпадает с уже загруженным — ничего не делает.

Внимание: `Save()`/`Update()` пишут файл **и** обновляют отпечаток, поэтому собственная запись
не приводит к «внешнему изменению». Гонки между UI-записью и ручной правкой в редакторе
физически возможны — выигрывает тот, кто записал последним; данные не теряются, потому что
обе записи атомарные.

---

## 5. Логи (`internal/logbuf`)

`Entry{Seq, Time, Level, Module, Message, Fields}`. Кольцо фиксированного размера
(`log_buffer`, минимум 16 записей). Память: `cap × sizeof(Entry)`, т.е. при 500 записях — десятки КБ.

- `Add()` под `mu`: выдаёт `Seq`, кладёт в `ring[head]`, копирует список подписчиков,
  отпускает лок, печатает в stderr (для journald), рассылает подписчикам.
- **Медленный подписчик не тормозит логгер**: канал буфера 128, при переполнении запись дропается
  (`select` с `default`). Потеря логов у конкретного браузера — ок; зависание ядра — нет.
- `Subscribe()` не закрывает канал при отписке: между копированием списка и отправкой лок отпущен,
  `close` дал бы панику «send on closed channel». Поэтому подписчик просто перестаёт получать,
  а канал уходит в GC.
- `Recent(n)` / `Since(seq, limit)` возвращают копии в хронологическом порядке.

---

## 6. Hub (`internal/hub`) — самое важное

### Instance

Один модуль в рантайме. Ключевые поля: `module` (реализация), `host` (доступ к ядру),
`enabled` (из конфига), `state` (`stopped`/`running`/`error`), `msg`, `since`,
`hash` (отпечаток настроек), `cancel` (контекст жизни), `routes` (кэш `Routes()`).

### Таблица переходов `apply(mc)`

| enabled | state | хеш настроек | действие |
|---|---|---|---|
| false | любой | любой | `stopLocked()` если running → `stopped`, `msg=""` |
| true | running | совпал | ничего |
| true | running | другой | stop → start |
| true | stopped/error | любой | start |

`apply` вызывается из `Apply(cfg)` для всех модулей; отсутствие модуля в конфиге = `enabled:false`.

### startLocked

1. Если ещё не инициализирован: `Init(host)` (таймаут 10 с, паника ловится).
   Успех → `inited=true`, `routes = Routes()` (кэшируются навсегда: модуль не может менять роуты
   на ходу, это упрощает маршрутизацию).
2. Создаётся `context.WithCancel` и передаётся в `Start(ctx)` (таймаут 10 с).
   Фоновые горутины модуля должны умирать по `ctx.Done()`.
3. Успех: `state=running`, `hash=hash(settings)`.

### stopLocked

`cancel()` → `Stop(ctx)` с таймаутом 10 с (ошибка — в лог, но состояние всё равно `stopped`:
не даём модулю блокировать выключение).

### settingsHash

`sha256(json(settings))`, первые 8 байт в hex. Сравнение хешей — единственный способ понять,
что настройки изменились, не зная их схемы.

### Таймауты и паника

Любой вызов модуля идёт через `guardedCall(d, fn)`: горутина + `select` на таймер + `recover`.
Паника внутри модуля = ошибка вызова, ядро живёт. Это не паранойя: `.so` пишет кто угодно.

`widget()` отдельно: таймаут 3 с, при просрочке карточка просто не показывается в этом опросе —
дашборд не должен ждать медленный модуль.

### `info()` — что видит UI

Берёт поля инстанса, затем (если running) спрашивает `module.Status()`:
`Status.State == "error"` перекрывает `state`, `Status.Message` — поле `message`.
Так модуль может «упасть изнутри», не роняя `Start`.

### Роуты

`Route(name, path)` отдаёт хендлер только если модуль `running`. Неизвестный модуль или путь — 404.
Всё остальное — забота модуля.

### Плагины

`reconcilePlugins(dir)` при каждом `Apply`:

1. читает `*.so` из `plugins_dir`;
2. уже загруженные (по **пути**) пропускает — `plugin.Open` одного файла второй раз не делается;
3. неудачную загрузку запоминает как `""` в `map[path]name`, чтобы не пытаться каждые 2 секунды;
4. исчезнувшие файлы → `remove(name)`: модуль останавливается и пропадает из списка.
   **Код из памяти не выгружается** — это ограничение Go; в лог это видно как `module removed`.

`loadPluginFile` (сборка `linux && cgo`):
`plugin.Open` → `Lookup("Module")` → принимает `func() api.Module`, `*func() api.Module`
(так `Lookup` возвращает переменную) и само значение `api.Module`.

Сборка без cgo/на другой ОС: `pluginsSupported=false`, ядро пишет warn и не трогает каталог.

### Host

`host{name, store, log}` реализует `api.Host`: `Log()` (логгер с тегом модуля),
`Setting(key)` / `SettingBool(key, def)` — читают **текущий** конфиг из `Store`
(так модуль всегда видит актуальные настройки, даже если они поменяются без рестарта).

### Локи

| лок | что защищает |
|---|---|
| `Hub.applyMu` | сериализует `Apply` (конфиг-watch и UI могут прийти одновременно) |
| `Hub.mu` (RW) | `insts`, `files` |
| `Instance.mu` | состояние инстанса и lifecycle |
| `Store.mu` | конфиг и отпечаток |
| `Buffer.mu` | кольцо логов и подписчики |

Порядок: `applyMu → Instance.mu → Store.mu`. `Hub.mu` берётся только на короткие операции
и **никогда** не удерживается во время вызова модуля. Нарушение этого порядка = дедлок
(например, если начать звать `Apply` из-под `Instance.mu`).

---

## 7. HTTP-слой (`internal/web`)

| маршрут | метод | что делает |
|---|---|---|
| `/api/status` | GET | версия, uptime, listen, `runtime.MemStats`, счётчик модулей |
| `/api/modules` | GET | `[]Info` |
| `/api/modules/{name}/{op}` | POST | `enable` / `disable` / `restart` |
| `/api/widgets` | GET | карточки всех running-модулей |
| `/api/logs?limit=N` | GET | последние N записей (N ≤ размер кольца) |
| `/api/logs/stream` | GET | SSE: реплей 100 записей + live + ping каждые 20 с |
| `/api/config` | GET/PUT | чтение/запись конфига (PUT: `DisallowUnknownFields`, лимит тела 1 МиБ) |
| `/api/mod/{name}/{rest...}` | любой | проксирование в модуль |
| `/` и всё остальное | GET/HEAD | встроенная статика (`go:embed static`), остальные методы — 405 |

Нюансы, которые легко забыть при доработке:

- `mux.Handle("/", ...)` без метода, а не `GET /`: `GET /` конфликтует с `/api/mod/{name}/{rest...}`
  (у второго метода нет) — паника при старте `ServeMux`. Проверка метода перенесена внутрь хендлера.
- SSE-ответу нужны `Cache-Control: no-cache` и `X-Accel-Buffering: no`, иначе nginx буферизует поток.
- `recoverMW` ловит панику в хендлере и отдаёт 500, процесс живёт.
- Статика: `app.js`/`style.css` кэшируются на 300 с, HTML — `no-cache` (чтобы обновление версии
  подхватывалось сразу).

---

## 8. Встроенные модули

### system (`/proc`)

Тикер 2 с в `Start`; каждый сэмпл — синхронное чтение файлов под мьютексом.

| метрика | источник | как считается |
|---|---|---|
| CPU % | `/proc/stat`, строка `cpu ` | `(Δtotal − Δ(idle+iowait)) / Δtotal × 100`, дельта с прошлым сэмплом |
| RAM / swap | `/proc/meminfo` | `MemTotal − MemAvailable`, `SwapTotal − SwapFree`, kB × 1024 |
| Диск `/` | `syscall.Statfs` | `Blocks × Bsize`, свободно `Bavail × Bsize` |
| Сеть | `/proc/net/dev` | сумма `rx` (поле 0) и `tx` (поле 8) по всем интерфейсам кроме `lo`; скорость — дельта / время |
| Load | `/proc/loadavg` | первые три числа |
| Uptime | `/proc/uptime` | первое число |
| Ядра | `runtime.NumCPU()` | — |

Первый сэмпл после старта не имеет дельты → `CPU 0%`, скорость сети 0. Это нормально, второй
сэмпл через 2 с уже правильный.

Роуты: `snapshot` (весь JSON) и `panel` (HTML-таблица).

### systemd

`Init` сразу проверяет `exec.LookPath("systemctl")` — нет бинаря, модуль в `error` с внятным текстом.

- `units()` — `systemctl list-units --type=service --all --no-pager --plain --no-legend`,
  парсинг по пробелам (первые 4 поля + описание). Кэш 10 с, форс-инвалид после действия.
- `allow_control` + `units` (allowlist) читаются в `Init`; **пустой allowlist = нельзя ничего**.
- `unitRe` (`^[A-Za-z0-9@._:\-]+$`) — защита от мусора в argv и в HTML.
- `handleAction`: POST, проверки `control → allowlist → regex → action`, затем `systemctl <action> <unit>`
  с таймаутом 20 с; вывод возвращается в JSON.
- Панель: таблица юнитов, бейджи `ok`/`crit`/`warn`, кнопки только для разрешённых единиц,
  действия — через `data-hl-action`/`data-hl-body` (inline JS в панели не выполняется).

---

## 9. Сценарии

### Дашборд

```
app.js: setInterval 2s
  → GET /api/status  +  GET /api/widgets          (параллельно)
  → hub.Infos() → по каждому running: module.Status()
  → hub.Widgets() → по каждому running: module.Widget() (таймаут 3s)
  → замена DOM целиком
```

Если модуль завис — карточка исчезает на один опрос, остальные живут.

### Клик «enable» на странице Modules

```
POST /api/modules/systemd/enable
  → hub.SetEnabled → store.Update (пишет config.json) → hub.Apply(cfg)
  → apply → startLocked → Init/Start
  → ответ {"ok":true}
app.js через 3 с делает GET /api/modules и перерисовывает
```

Есть второй путь тех же изменений: поменять `enabled` в `config.json` руками → watch (2 с) → `Apply`.

### Правка настроек через UI

`PUT /api/config` целиком перезаписывает конфиг. Ядро не мержит: что прислали, то и сохранили
(после `Normalize`). `apply` увидит разницу хешей и перезапустит только затронутые модули.

### Кнопка в панели модуля

```
<span data-hl-action="/api/mod/systemd/action" data-hl-body='{"unit":"nginx.service","action":"restart"}'>
  → app.js (делегированный обработчик) POST
  → server.handleModule → hub.Route("systemd","action") → модуль исполняет
  → через 600 мс панель перезагружается (loadPanel)
```

### Появление нового `.so`

```
положил plugins/new.so
→ любое изменение конфига ИЛИ enable/restart любого модуля → Apply
→ reconcilePlugins: файл новый → plugin.Open → hub.add
→ модуль в списке, но выключен, пока его нет в config.modules
```

Автоподхвата «просто по факту появления файла» нет: `reconcilePlugins` вызывается только из `Apply`.
Хочешь мгновенно — тронь конфиг или нажми restart/enable в UI.

---

## 10. Отказы и что видно

| что сломалось | поведение |
|---|---|
| модуль паникует в `Init/Start/Widget/Status` | ловится, модуль в `error`, процесс жив |
| модуль не уложился в 10 с | «timed out», `error`, горутина-модуль может остаться висеть (утечка) |
| `systemctl` отсутствует | модуль systemd в `error` с текстом, остальные живы |
| битый `config.json` на диске | ошибка в лог один раз, работает последний хороший конфиг |
| битый `config.json` на старте | процесс не поднимается (`log.Fatalf`) |
| плагин собран другим toolchain | `plugin.Open` ошибка в лог, модуль не появляется |
| порт занят | `log.Fatalf("listen ...")`, exit 1 |
| SSE через прокси с буферизацией | страница Logs пустая до накопления буфера — лечится `proxy_buffering off` |
| браузер отвалился от SSE | канал подписчика живёт до `ctx.Done()`, запись дропается по переполнению |

---

## 11. Куда добавлять код

### Новый встроенный модуль

1. `internal/modules/<name>/<name>_linux.go` + `_other.go` заглушка (если код платформенный).
2. `func init() { api.Register(func() api.Module { return &Module{} }) }`.
3. blank-импорт в `cmd/homelab-monitor/main.go`.
4. Добавить блок в `config.Default()`? **Нет** (дефолт — только то, что должно стартовать из коробки).
   Достаточно, чтобы его можно было включить в `config.modules.<name>`.

### Новый плагин

`examples/echo-module` как шаблон; отдельный `go.mod` с `replace` на корень; сборка
`CGO_ENABLED=1 go build -buildmode=plugin`. Флаги — как у ядра (без `-trimpath`).

### Новый системный роут

`internal/web/server.go`: хендлер + строка в `New()`. Если это «страница» — ещё роут в `app.js`
и `<a data-nav>` в `index.html`.

### Новая вкладка UI

`routes` в `app.js` + пункт `nav` + рендер-функция. Стили — на существующих классах
`card`, `rows`, `row`, `badge`, `btn`, `mpanel`.

---

## 12. Чего в коде нет (сознательно)

- аутентификации, CSRF, TLS — по решению: LAN-only, наружу через reverse-proxy;
- истории метрик и графиков — только мгновенные значения;
- записи логов на диск — только stderr (journald);
- изоляции плагинов по ресурсам — только таймауты и `recover`;
- многохостовости/агентов — одна машина, одна панель;
- миграций конфига — схема плоская, старые поля просто игнорируются модулями.

Всё это в разной степени нужно (см. `docs/ROADMAP.md`), но добавлять надо осознанно:
каждый пункт либо тянет зависимость, либо увеличивает поверхность атаки.
