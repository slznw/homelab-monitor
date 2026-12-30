# Deployment (Debian / Ubuntu server)

[Русский](DEPLOY_RU.md)

Tested on Debian 12 / Ubuntu 22.04+. Everything below goes from a clean server to a working unit.

## 1. Build dependencies

```bash
sudo apt update
sudo apt install -y golang build-essential git
go version    # need >= 1.22
```

`build-essential` is only needed for cgo: without it you get a binary without `.so` plugin support.
If you don't need plugins — `golang` alone is enough.

## 2. Build

```bash
git clone <repo> ~/homelab-monitor-src && cd ~/homelab-monitor-src
make build        # CGO_ENABLED=1
make plugins      # optional: reference plugin
```

If you build not on the target machine but on another Linux machine with the same
Go versions — plugins still require a matching toolchain, so
it's easier to build on the target.

## 3. User and directories

```bash
sudo useradd --system --home /opt/homelab-monitor --shell /usr/sbin/nologin homelab
sudo install -d -o homelab -g homelab -m 0755 /opt/homelab-monitor /opt/homelab-monitor/plugins
sudo install -d -o homelab -g homelab -m 0750 /etc/homelab-monitor
sudo install -m 0755 bin/homelab-monitor /usr/local/bin/homelab-monitor
```

The config will be created automatically on first start, but you can put it in place beforehand:

```bash
sudo install -o homelab -g homelab -m 0640 config.example.json /etc/homelab-monitor/config.json
```

Plugins (if any):

```bash
sudo install -o homelab -g homelab -m 0755 plugins/*.so /opt/homelab-monitor/plugins/
```

## 4. systemd unit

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

# config is edited from the UI, so /etc/homelab-monitor must be writable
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

`MemoryMax=64M` has headroom: actual RSS is ~8 MB, but the Go runtime likes to keep a reserve.
If the limit is too tight — the process gets SIGKILL from the OOM killer, bump it to 128M.

## 5. systemctl permissions (only if you need control)

By default `modules.systemd.settings.allow_control=false`, the module only reads the list
of services. Reading works without any rights. For start/stop/restart you need a polkit rule.

`/etc/polkit-1/rules.d/50-homelab-monitor.rules`:

```js
// only these units and only these verbs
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

Then in the config:

```json
"systemd": {
  "enabled": true,
  "settings": {
    "allow_control": "true",
    "units": "nginx.service,docker.service,minecraft.service"
  }
}
```

The list in `units` must match the polkit rule: the module checks the allowlist itself,
polkit is the second barrier. To verify the rights are actually granted:

```bash
sudo -u homelab systemctl restart nginx.service && echo ok
```

If the command asks for a password/authorization — the polkit rule wasn't picked up
(`systemctl restart polkit`) or the subject didn't match.

Alternative if you don't want polkit: run the service as root, keeping the rest
of the hardening. Fewer layers, more privilege for the process — your call.

## 6. Network and access

Listens on `0.0.0.0:7777` by default. Options:

- LAN-only, don't forward the port outside: `ufw allow from 192.168.0.0/16 to any port 7777 proto tcp`;
- localhost only + reverse-proxy with TLS: `"listen": "127.0.0.1:7777"` in the config;
- directly over HTTPS: `-tls-cert cert.pem -tls-key key.pem` (both flags required together);
- app-level authentication: `-token-file /etc/homelab-monitor/token` + `chmod 600` on the file.

What it all looks like together in the unit:

```ini
ExecStart=/usr/local/bin/homelab-monitor \
  -config /etc/homelab-monitor/config.json \
  -token-file /etc/homelab-monitor/token \
  -tls-cert /etc/homelab-monitor/tls/cert.pem \
  -tls-key /etc/homelab-monitor/tls/key.pem
```

```bash
head -c 32 /dev/urandom | base64 > /etc/homelab-monitor/token   # ~44 chars, one line
chmod 600 /etc/homelab-monitor/token && chown homelab:homelab /etc/homelab-monitor/token
```

With `-token-file` enabled, the UI asks for the token on first visit (login page), then
keeps an HttpOnly cookie; a `logout` link appears in the footer. API clients send `Authorization: Bearer <token>`.
Without TLS the token travels over the network in plain text — either `-tls-cert/-tls-key` or localhost+reverse-proxy.
Details on the login endpoint and CSRF — in [API.md](API.md).

Caddy (simplest, TLS handled for you):

```
home.lan {
  reverse_proxy 127.0.0.1:7777
}
```

nginx (important: don't buffer SSE):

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

Authentication in the app itself — optional (`-token-file`, see above), off by default.
If you expose it to the internet without it — only through a reverse-proxy with TLS and basic-auth/oauth2-proxy.
Note: behind a reverse-proxy pass `X-Forwarded-Proto: https`, then the cookie gets `Secure`.

## 7. Upgrading

```bash
cd ~/homelab-monitor-src && git pull
make build
sudo install -m 0755 bin/homelab-monitor /usr/local/bin/homelab-monitor
sudo systemctl restart homelab-monitor
```

After upgrading the core, plugins must be rebuilt with the same toolchain and the same flags
(no `-trimpath`), otherwise `plugin.Open` returns `plugin was built with a different version
of package ...`. Old `.so` files simply won't load, the rest keeps working.

## 8. Post-install check

```bash
curl -s localhost:7777/api/status | head -c 300
curl -s localhost:7777/api/modules
curl -s localhost:7777/api/widgets
```
