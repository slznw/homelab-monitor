# Эксплуатация

[English](OPERATIONS.md)

Runbook: что делать руками в обычной жизни и что смотреть, когда что-то сломалось.
Установка — в `DEPLOY.md`, устройство кода — в `ARCHITECTURE.md`.

---

## 1. Что где лежит

| путь | что |
|---|---|
| `/usr/local/bin/homelab-monitor` | бинарник |
| `/etc/homelab-monitor/config.json` | конфиг (пишется и из UI) |
| `/opt/homelab-monitor/plugins/*.so` | плагины |
| `systemctl status homelab-monitor` | юнит |
| `journalctl -u homelab-monitor` | логи процесса (stderr) |

Состояния на диске, кроме конфига, нет: история метрик и логи живут только в памяти
и умирают вместе с процессом.

---

## 2. Ежедневное

```bash
sudo systemctl status homelab-monitor --no-pager     # живой?
sudo systemctl restart homelab-monitor               # рестарт
sudo systemctl reload-or-restart homelab-monitor     # reload не поддержан, будет restart
journalctl -u homelab-monitor -f                     # логи
journalctl -u homelab-monitor --since "1 hour ago"   # что было
```

Версия:

```bash
/usr/local/bin/homelab-monitor -version
curl -s localhost:7777/api/status | jq -r .version
```

Конфиг из UI переживает рестарт; правки, сделанные «в редакторе», подхватываются за 2 секунды
без рестарта (кроме `listen`, `plugins_dir`, `log_buffer`).

---

## 3. Симптом → причина → что делать

| симптом | причина | лечение |
|---|---|---|
| сервис не стартует, в логе `listen ... address already in use` | порт занят | `ss -ltnp \| grep 7777`, сменить порт в конфиге |
| сервис не стартует, `config: parse ...` | битый JSON **на старте** | починить файл; если нет бэкапа — удалить и получить дефолт (потеряются настройки модулей) |
| после правки конфига руками в логе `config reload: parse ...` | битый JSON, но процесс жив | исправить файл; пока работает прошлый конфиг |
| в UI модуль `error: init: systemctl not found` | нет `systemctl` (контейнер/chroot) | выключить модуль systemd, включить на нормальном хосте |
| в UI модуль `error`, `message` пустой | модуль вернул ошибку изнутри `Status()` | кнопка **restart**; если повторяется — смотреть лог модуля |
| кнопки start/stop в панели systemd не появляются | `allow_control=false` или юнит не в `units` | конфиг: `allow_control: "true"` и перечислить юниты; они же — в polkit-правиле |
| кнопки есть, но ответ `403` | polkit не пропустил | проверить правило: `sudo -u homelab systemctl restart <unit>`; `systemctl restart polkit` |
| кнопки есть, ответ `502` | `systemctl` вернул ошибку | смотреть поле `output` в ответе API и `journalctl` |
| страница Logs пустая, хотя сервис пишет | SSE буферизуется прокси | `proxy_buffering off`, `proxy_read_timeout 1h` (см. DEPLOY.md) |
| лог в UI показывает «дырки» при активном модуле | подписчик не успевает, записи дропаются | норма; увеличить `log_buffer` не поможет — это про скорость клиента |
| `plugin was built with a different version of package ...` | плагин собран другим toolchain/флагами | пересобрать плагин тем же Go, без `-trimpath` |
| плагин лежит в каталоге, но модуля нет | ошибка загрузки или файл уже помечен как неудачный | лог `plugin <file>: ...`; после исправления перезапустить сервис |
| модуль был, стал `plugin`-файл исчез | `reconcilePlugins` убрал его из списка | вернуть `.so`; код из памяти не выгружается, но модуль перестаёт быть доступен |
| `GET /api/mod/<name>/panel` отдаёт 404 | модуль выключен или у него нет роута `panel` | включить модуль / проверить `Routes()` |
| дашборд без карточек | все модули выключены или их виджеты не уложились в 3 с | включить модуль; проверить `GET /api/widgets` |
| RSS растёт без остановки | модуль-виновник (плагин/утечка горутин) | выключить модули по одному, найти; горутины видно в `pprof` (сейчас не включён) |
| после смены `listen` ничего не изменилось | этот ключ применяется только рестартом | рестарт сервиса |

---

## 4. Типовые операции

### Включить/выключить модуль

Из UI (Modules → enable/disable) либо руками:

```bash
sudo -u homelab jq '.modules.systemd.enabled = false' /etc/homelab-monitor/config.json > /tmp/c \
  && sudo -u homelab mv /tmp/c /etc/homelab-monitor/config.json
```

или через API:

```bash
curl -sX POST localhost:7777/api/modules/systemd/disable
```

Оба пути эквивалентны: `config.json` пишется, модуль применяется сразу.

### Добавить плагин

```bash
sudo install -m 0755 new.so /opt/homelab-monitor/plugins/
sudo systemctl restart homelab-monitor          # или тронуть конфиг / нажать restart в UI
curl -s localhost:7777/api/modules | jq '.[] | select(.source | startswith("plugin"))'
```

Модуль появится **выключенным**: включи в UI или впиши в `config.modules.<name>`.

### Сменить порт

```bash
sudo systemctl stop homelab-monitor
sudo -u homelab jq '.listen = "127.0.0.1:8080"' /etc/homelab-monitor/config.json > /tmp/c \
  && sudo -u homelab mv /tmp/c /etc/homelab-monitor/config.json
sudo systemctl start homelab-monitor
```

### Обновить бинарник

```bash
cd ~/homelab-monitor-src && git pull && make build
sudo systemctl stop homelab-monitor
sudo install -m 0755 bin/homelab-monitor /usr/local/bin/homelab-monitor
sudo systemctl start homelab-monitor
curl -s localhost:7777/api/status | jq -r .version
```

Плагины пересобрать (`make plugins`) и переустановить — иначе они не загрузятся.

### Откат

Держи старый бинарник: `sudo cp /usr/local/bin/homelab-monitor /usr/local/bin/homelab-monitor.bak`
перед обновлением. Откат — остановить, вернуть `.bak` на место, запустить.
Конфиг обратной совместимости не требует: неизвестные ключи модули просто игнорируют,
но `DisallowUnknownFields` в `PUT /api/config` о них сообщит.

### Бэкап и восстановление

Бэкапить надо ровно два предмета:

```bash
sudo tar czf homelab-monitor-$(date +%F).tar.gz \
  /etc/homelab-monitor /opt/homelab-monitor/plugins
```

Восстановление: распаковать на место, `chown -R homelab:homelab`, рестарт.
Метрики и логи не бэкапятся — их не существует на диске.

---

## 5. Мониторинг самого монитора

Пока нет `/healthz`, минимальный вариант — cron/systemd-timer с curl:

```bash
# /etc/cron.d/homelab-monitor-health
*/5 * * * * root curl -fsS --max-time 3 http://127.0.0.1:7777/api/status >/dev/null || systemctl restart homelab-monitor
```

Осторожно с этим: если сервис лежит по причине занятого порта, рестарт ничего не даст,
зато каждые 5 минут будет писать в лог. Надёжнее — `Restart=on-failure` в юните и внешний
ping (например, с другой машины), чтобы не было петли «сам себя рестартит».

Лимит памяти в юните — `MemoryMax=64M`: при утечке systemd прибьёт процесс и поднимет заново.

---

## 6. Безопасность: чек-лист

- [ ] порт слушает LAN, не интернет (`ss -ltnp`, `ufw status`);
- [ ] если наружу — только через reverse-proxy с TLS **и** basic-auth/oauth2-proxy;
- [ ] `allow_control=false`, пока реально не нужно управление сервисами;
- [ ] в `units` только те юниты, которые не жалко остановить;
- [ ] polkit-правило перечисляет те же юниты, что `units` в конфиге;
- [ ] `/etc/homelab-monitor` — `0750`, файл `0640`, владелец `homelab`;
- [ ] плагины ставятся только из исходников, которые ты прочитал (`.so` — это код с полными правами процесса);
- [ ] `journalctl` не хранит секретов: модули не должны логировать токены.

Помни: у API нет авторизации, поэтому любой, кто дотянулся до порта, может выключить модули,
переписать конфиг и (при включённом control) дёргать разрешённые юниты systemd.

---

## 7. Ограничения текущей версии

| чего нет | следствие |
|---|---|
| истории метрик | нет графиков, только «сейчас» |
| алертов | о проблеме узнаёшь, когда откроешь дашборд |
| auth/TLS | только доверенная сеть |
| многохостовости | одна панель = одна машина |
| схемы настроек модулей | настройки правятся JSON-ом руками |
| `/metrics` для Prometheus | внешний мониторинг только через `/api/status` |

Что из этого в приоритете — в `ROADMAP.md`.
