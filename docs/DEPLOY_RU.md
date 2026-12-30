# Развёртывание (Debian / Ubuntu server)

[English](DEPLOY.md)

Проверялось на Debian 12 / Ubuntu 22.04+. Всё, что ниже — от чистого сервера до рабочего юнита.

## 1. Зависимости сборки

```bash
sudo apt update
sudo apt install -y golang build-essential git
go version    # нужен >= 1.22
```

`build-essential` нужен только для cgo: без него соберётся бинарник без поддержки `.so`-плагинов.
Если плагины не нужны — хватит одного `golang`.

## 2. Сборка

```bash
git clone <repo> ~/homelab-monitor-src && cd ~/homelab-monitor-src
make build        # CGO_ENABLED=1
make plugins      # опционально: reference-плагин
```

Если собираешь не на целевой машине, а на другой Linux-машине с теми же
версиями Go — плагины всё равно потребуют совпадения toolchain'а, поэтому
проще собирать на таргете.

## 3. Пользователь и каталоги

```bash
sudo useradd --system --home /opt/homelab-monitor --shell /usr/sbin/nologin homelab
sudo install -d -o homelab -g homelab -m 0755 /opt/homelab-monitor /opt/homelab-monitor/plugins
sudo install -d -o homelab -g homelab -m 0750 /etc/homelab-monitor
sudo install -m 0755 bin/homelab-monitor /usr/local/bin/homelab-monitor
```

Конфиг создастся сам при первом старте, но можно положить заранее:

```bash
sudo install -o homelab -g homelab -m 0640 config.example.json /etc/homelab-monitor/config.json
```

Плагины (если есть):

```bash
sudo install -o homelab -g homelab -m 0755 plugins/*.so /opt/homelab-monitor/plugins/
```

## 4. systemd-юнит

`/etc/systemd/system/homelab-monitor.service`:

```ini
[Unit]
Description=homelab-monitor
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=homelab
Group=homelab
ExecStart=/usr/local/bin/homelab-monitor -config /etc/homelab-monitor/config.json
Restart=on-failure
RestartSec=3
MemoryMax=64M

# конфиг правится из UI, поэтому /etc/homelab-monitor должен быть writable
ReadWritePaths=/etc/homelab-monitor

NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
ProtectClock=true
ProtectHostname=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictNamespaces=true
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now homelab-monitor
systemctl status homelab-monitor --no-pager
journalctl -u homelab-monitor -f
```

`MemoryMax=64M` с запасом: фактический RSS ~8 МБ, но Go-runtime любит держать резерв.
Если лимит слишком жёсткий — процесс получит SIGKILL от OOM, подними до 128M.

## 5. Права на systemctl (только если нужен control)

По умолчанию `modules.systemd.settings.allow_control=false`, модуль только читает список
сервисов. Чтение работает без прав. Для start/stop/restart нужен polkit-rule.

`/etc/polkit-1/rules.d/50-homelab-monitor.rules`:

```js
// только эти юниты и только эти глаголы
const units = ["nginx.service", "docker.service", "minecraft.service"];
polkit.addRule(function (action, subject) {
  if (subject.user !== "homelab") return;
  if (action.id !== "org.freedesktop.systemd1.manage-units") return;
  if (units.indexOf(action.lookup("unit")) < 0) return;
  const verb = action.lookup("verb");
  if (["start", "stop", "restart", "try-restart"].indexOf(verb) < 0) return;
  return polkit.Result.YES;
});
```

Затем в конфиге:

```json
"systemd": {
  "enabled": true,
  "settings": {
    "allow_control": "true",
    "units": "nginx.service,docker.service,minecraft.service"
  }
}
```

Список в `units` обязан совпадать с polkit-правилом: модуль проверяет allowlist сам,
polkit — второй барьер. Проверить, что права реально выданы:

```bash
sudo -u homelab systemctl restart nginx.service && echo ok
```

Если команда просит пароль/авторизацию — polkit-правило не подхватилось
(`systemctl restart polkit`) или subject не совпал.

Альтернатива, если polkit не хочется: запускать сервис от root, оставив остальной
харденинг. Меньше слоёв, больше прав у процесса — решай сам.

## 6. Сеть и доступ

Слушает `0.0.0.0:7777` по умолчанию. Варианты:

- LAN-only, порт наружу не пробрасывать: `ufw allow from 192.168.0.0/16 to any port 7777 proto tcp`;
- только localhost + reverse-proxy с TLS: в конфиге `"listen": "127.0.0.1:7777"`;
- напрямую по HTTPS: `-tls-cert cert.pem -tls-key key.pem` (оба флага обязательны вместе);
- аутентификация в приложении: `-token-file /etc/homelab-monitor/token` + `chmod 600` на файл.

Как всё вместе выглядит в юните:

```ini
ExecStart=/usr/local/bin/homelab-monitor \
  -config /etc/homelab-monitor/config.json \
  -token-file /etc/homelab-monitor/token \
  -tls-cert /etc/homelab-monitor/tls/cert.pem \
  -tls-key /etc/homelab-monitor/tls/key.pem
```

```bash
head -c 32 /dev/urandom | base64 > /etc/homelab-monitor/token   # ~44 символа, одна строка
chmod 600 /etc/homelab-monitor/token && chown homelab:homelab /etc/homelab-monitor/token
```

С включённым `-token-file` UI при первом заходе спрашивает токен (страница логина), дальше
держит HttpOnly cookie; в футере появляется `logout`. API-клиенты шлют `Authorization: Bearer <token>`.
Без TLS токен идёт по сети открытым текстом — либо `-tls-cert/-tls-key`, либо localhost+reverse-proxy.
Подробности по эндпоинту логина и CSRF — в [API.md](API_RU.md).

Caddy (проще всего, TLS сам):

```
home.lan {
  reverse_proxy 127.0.0.1:7777
}
```

nginx (важно: SSE не буферизовать):

```nginx
location / {
    proxy_pass http://127.0.0.1:7777;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_buffering off;
    proxy_read_timeout 1h;
}
```

Аутентификация в самом приложении — опциональная (`-token-file`, см. выше), по умолчанию выключена.
Если выставляешь наружу без неё — только через reverse-proxy с TLS и basic-auth/oauth2-proxy.
Замечание: за reverse-proxy передавай `X-Forwarded-Proto: https`, тогда cookie получит `Secure`.

## 7. Обновление

```bash
cd ~/homelab-monitor-src && git pull
make build
sudo install -m 0755 bin/homelab-monitor /usr/local/bin/homelab-monitor
sudo systemctl restart homelab-monitor
```

Плагины после обновления ядра нужно пересобрать тем же toolchain'ом и с теми же флагами
(без `-trimpath`), иначе `plugin.Open` вернёт `plugin was built with a different version
of package ...`. Старые `.so` при этом просто не загрузятся, остальное продолжит работать.

## 8. Проверка после установки

```bash
curl -s localhost:7777/api/status | head -c 300
curl -s localhost:7777/api/modules
curl -s localhost:7777/api/widgets
```
