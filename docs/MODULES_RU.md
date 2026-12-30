# Модули

[English](MODULES.md)

TODO: полный гайд по написанию модулей — позже. Ниже каркас: что уже зафиксировано
в коде и что ещё надо описать.

## Контракт (уже работает)

Пакет `pkg/api` — единственное, что импортирует модуль.

```go
type Module interface {
    Name() string
    Description() string
    Init(Host) error
    Start(ctx context.Context) error
    Stop(ctx context.Context) error
    Status() Status
    Routes() map[string]http.HandlerFunc
    Widget() (Widget, bool)
}
```

Жизненный цикл:

```
Init (один раз) → Start → Stop → Start → Stop ...
                    ↑                 │
                    └── settings changed / restart ──┘
```

- `Init` вызывается один раз за жизнь процесса, до первого `Start`.
- `Start` получает `context.Context`: всё, что модуль запускает в фоне, должно умирать по `ctx.Done()`.
- `Stop` обязан уложиться в 10 секунд, иначе ядро перестаёт ждать и считает модуль остановленным.
- `Widget` вызывается по таймеру (2 с), таймаут 3 секунды: медленный виджет просто выпадает из дашборда.
- `Routes` читается один раз после `Init`; возвращённая map должна быть неизменяемой.

Ошибки:

- `Init`/`Start` вернули ошибку → модуль в состоянии `error`, сообщение видно в UI.
- паника внутри модуля ловится ядром (`safe*`), процесс не падает.

`Host` даёт модулю логгер (пишет в кольцевой буфер), чтение своих настроек и
доступ к ядру без чужих потрохов:

- `h.Setting("key")`, `h.SettingBool("key", def)` — значения из `modules.<name>.settings`;
- `h.Rules() []api.Rule` — правила из `modules.<name>.rules`;
- `h.Metrics() map[string]float64` — общий снимок метрик: все запущенные модули, реализующие
  опциональный `api.Metrics`, с ключами `<module>.<key>` (обновляется ядром не чаще раза в 5 с);
- `h.Events(after uint64) []api.Event` — события ядра с `Seq > after`: сейчас `module_error`
  (модуль не смог `Init`/`Start`), `Module` + `Text` внутри.

### Метрики для алертов (`api.Metrics`)

Опциональный интерфейс, ядро проверяет его через type assertion:

```go
type Metrics interface {
    Metrics() map[string]float64
}
```

Ключи локальные (`"disk_used_pct"`), ядро само добавляет префикс модуля (`"system.disk_used_pct"`).
NaN/Inf отбрасываются, вызов защищён таймаутом 3 с и recover, как `Widget`.
Реализован у `system`, `storage`, `systemd` и у плагина-примера `echo` (`echo.pings`).

## Схема настроек (`api.Schema`)

Опциональный интерфейс: модуль описывает свои settings, ядро отдаёт описание UI-форме
и валидирует по нему `PUT /api/config`.

```go
type Field struct {
    Key, Label, Help string
    Type             string   // string | bool | int | duration | list | secret
    Default          string
    Options          []string // фиксированный выбор вместо свободного ввода
}
type Schema interface {
    Settings() []Field
}
```

- `GET /api/modules/{name}/schema` → JSON-массив `Field` (404, если модуля нет или он не реализует `Schema`);
  в `GET /api/modules` у таких модулей `has_schema: true`, в карточке появляется кнопка **settings**.
- UI рисует форму (bool → select default/true/false, Options → select, secret → password),
  сохраняет через `PUT /api/config` (читает текущий конфиг, меняет только `settings` выбранного модуля, кладёт обратно — чужие ключи и `rules` не теряются).
- Валидация в ядре: для известных полей проверяются тип (`bool`, `int`, `duration`) и `Options`;
  пустое значение = «не задано» (модуль берёт свой default). Неизвестные ключи и неизвестные типы не блокируют сохранение.
  Ошибка → `400 {"error":"modules.alerts.settings.repeat_after: must be a duration like 30m or 10s"}`.
- Модуль по-прежнему читает значения через `Host.Setting` / `Host.SettingBool`.
- Пока `Schema` реализуют `alerts`, `systemd`, `docker`, `smart`. JSON-редактор на странице Settings остаётся как advanced.

## Версия контракта

`api.ContractVersion` сейчас `3` (в 2 добавлены `Host.Metrics`, `Host.Rules`, `Host.Events`, типы `api.Rule`,
`api.Event` и опциональный интерфейс `api.Metrics`; в 3 — `api.Schema` и `api.Field`). Плагин `.so`,
собранный против старой версии, надо пересобрать — это правило было и до 2, но после обновления контракта обязательно.

## Роуты

Ключ в `Routes()` — путь относительно `/api/mod/<name>/`.

| ключ | что ожидается |
|---|---|
| `panel` | HTML-фрагмент, вставляется в карточку модуля на странице Modules |
| остальное | что угодно, отдаётся как есть (обычно JSON) |

Вёрстка панели: используй классы `kv`/`kvr`, `badge ok|warn|crit|muted`, `btn mini`,
`muted`, `crit`. Кнопки действий — без inline-JS, через атрибуты:

```html
<button class="btn mini"
        data-hl-action="/api/mod/<name>/action"
        data-hl-method="POST"
        data-hl-body='{"unit":"nginx.service"}'>restart</button>
```

`app.js` ловит такие кнопки, шлёт запрос и перезагружает панель. Инлайновые `<script>`
в панели не выполняются (innerHTML).

## Встроенный модуль

1. `internal/modules/<name>/<name>_linux.go` (+ `_other.go` со stub'ом, если код платформенный).
2. `func init() { api.Register(func() api.Module { return &Module{} }) }`.
3. Имя модуля уникально: дубль игнорируется с ошибкой в логе.
4. `_ "github.com/slznw/homelab-monitor/internal/modules/<name>"` в `cmd/homelab-monitor/main.go`.

## Плагин `.so`

Отдельный модуль Go (свой `go.mod`), `package main`, экспортированный символ:

```go
var Module = func() api.Module { return &myModule{} }
```

Сборка:

```bash
CGO_ENABLED=1 go build -buildmode=plugin -o plugins/my.so .
```

Ограничения Go-плагинов, которые надо помнить:

- только linux (+ cgo) — на других ОС загрузка отключена, ядро пишет warn;
- toolchain и версии всех общих пакетов должны совпадать с ядром;
- **флаги сборки тоже должны совпадать**: `-trimpath` с одной стороны ломает загрузку
  (`plugin was built with a different version of package ...`), потому что меняет
  хеш пакетов. Поэтому `Makefile` и `Dockerfile` собирают ядро и плагины одинаково,
  без `-trimpath`;
- `plugin.Lookup("Module")` на переменной возвращает указатель, поэтому загрузчик
  принимает `func() api.Module`, `*func() api.Module` и само значение `api.Module`;
- выгрузить плагин нельзя: после удаления `.so` модуль пропадает из списка, но код остаётся в памяти;
- один и тот же путь загружается один раз (повторный `plugin.Open` не делается);
- паника в плагине ловится там же, где у встроенных модулей;
- каждый загруженный плагин приносит свою копию общих пакетов: ~0.5–1 МБ RSS на плагин.

Референс: `examples/echo-module/` — виджет, панель, JSON-роут, чтение настройки.

## TODO (написать позже)

- [ ] раздел «первый модуль за 10 минут» с полным листингом
- [ ] как отдавать метрики истории (сейчас только мгновенные значения)
- [ ] конвенции именования настроек и их дефолтов
- [ ] как тестировать модуль без запуска ядра
- [ ] версионирование контракта (`api.ContractVersion`) и что делать при ломающем изменении
- [ ] правила ревью: что модулю можно (сеть, файлы, subprocess) и что нет
- [ ] ограничение ресурсов модуля (сейчас таймауты, но не память)
