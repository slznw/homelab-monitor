# Operations

[Русский](OPERATIONS_RU.md)

Runbook: what to do by hand in everyday life and what to look at when something breaks.
Installation — in `DEPLOY.md`, code structure — in `ARCHITECTURE.md`.

---

## 1. What lives where

| path | what |
|---|---|
| `/usr/local/bin/homelab-monitor` | the binary |
| `/etc/homelab-monitor/config.json` | config (also written from the UI) |
| `/opt/homelab-monitor/plugins/*.so` | plugins |
| `systemctl status homelab-monitor` | the unit |
| `journalctl -u homelab-monitor` | process logs (stderr) |

There is no on-disk state besides the config: metric history and logs live only in memory
and die with the process.

---

## 2. Daily

```bash
sudo systemctl status homelab-monitor --no-pager     # alive?
sudo systemctl restart homelab-monitor               # restart
sudo systemctl reload-or-restart homelab-monitor     # reload not supported, will restart
journalctl -u homelab-monitor -f                     # logs
journalctl -u homelab-monitor --since "1 hour ago"   # what happened
```

Version:

```bash
/usr/local/bin/homelab-monitor -version
curl -s localhost:7777/api/status | jq -r .version
```

Config written from the UI survives a restart; edits made "in the editor" are picked up within 2 seconds
without a restart (except `listen`, `plugins_dir`, `log_buffer`).

---

## 3. Symptom → cause → what to do

| symptom | cause | cure |
|---|---|---|
| service won't start, log says `listen ... address already in use` | port is busy | `ss -ltnp \| grep 7777`, change the port in the config |
| service won't start, `config: parse ...` | broken JSON **at startup** | fix the file; if there's no backup — delete it and get the default (module settings are lost) |
| after editing the config by hand, log says `config reload: parse ...` | broken JSON, but the process is alive | fix the file; the previous config keeps working in the meantime |
| in the UI the module is `error: init: systemctl not found` | no `systemctl` (container/chroot) | disable the systemd module, enable it on a normal host |
| in the UI the module is `error` with an empty `message` | the module returned an error from inside `Status()` | press **restart**; if it repeats — check the module log |
| start/stop buttons don't appear in the systemd panel | `allow_control=false` or the unit is not in `units` | config: `allow_control: "true"` and list the units; same list in the polkit rule |
| buttons are there, but response is `403` | polkit denied it | check the rule: `sudo -u homelab systemctl restart <unit>`; `systemctl restart polkit` |
| buttons are there, response is `502` | `systemctl` returned an error | look at the `output` field in the API response and in `journalctl` |
| Logs page is empty though the service is logging | SSE is buffered by a proxy | `proxy_buffering off`, `proxy_read_timeout 1h` (see DEPLOY.md) |
| the UI log shows "holes" while a module is active | the subscriber can't keep up, entries are dropped | normal; raising `log_buffer` won't help — it's about client speed |
| `plugin was built with a different version of package ...` | plugin built with another toolchain/flags | rebuild the plugin with the same Go, without `-trimpath` |
| the plugin is in the directory but the module isn't there | load error or the file is already marked as failed | log `plugin <file>: ...`; after fixing, restart the service |
| module was there, now it's gone — the `plugin` file vanished | `reconcilePlugins` removed it from the list | put the `.so` back; the code is not unloaded from memory, but the module stops being available |
| `GET /api/mod/<name>/panel` returns 404 | module disabled or it has no `panel` route | enable the module / check `Routes()` |
| dashboard has no cards | all modules disabled or their widgets didn't finish in 3 s | enable a module; check `GET /api/widgets` |
| RSS grows without stopping | a culprit module (plugin/goroutine leak) | disable modules one by one to find it; goroutines are visible in `pprof` (currently not enabled) |
| after changing `listen` nothing happened | this key is only applied on restart | restart the service |

---

## 4. Common operations

### Enable/disable a module

From the UI (Modules → enable/disable) or by hand:

```bash
sudo -u homelab jq '.modules.systemd.enabled = false' /etc/homelab-monitor/config.json > /tmp/c \
  && sudo -u homelab mv /tmp/c /etc/homelab-monitor/config.json
```

or via the API:

```bash
curl -sX POST localhost:7777/api/modules/systemd/disable
```

Both paths are equivalent: `config.json` is written, the module is applied immediately.

### Add a plugin

```bash
sudo install -m 0755 new.so /opt/homelab-monitor/plugins/
sudo systemctl restart homelab-monitor          # or touch the config / press restart in the UI
curl -s localhost:7777/api/modules | jq '.[] | select(.source | startswith("plugin"))'
```

The module appears **disabled**: enable it in the UI or add it to `config.modules.<name>`.

### Change the port

```bash
sudo systemctl stop homelab-monitor
sudo -u homelab jq '.listen = "127.0.0.1:8080"' /etc/homelab-monitor/config.json > /tmp/c \
  && sudo -u homelab mv /tmp/c /etc/homelab-monitor/config.json
sudo systemctl start homelab-monitor
```

### Update the binary

```bash
cd ~/homelab-monitor-src && git pull && make build
sudo systemctl stop homelab-monitor
sudo install -m 0755 bin/homelab-monitor /usr/local/bin/homelab-monitor
sudo systemctl start homelab-monitor
curl -s localhost:7777/api/status | jq -r .version
```

Rebuild plugins (`make plugins`) and reinstall them — otherwise they won't load.

### Rollback

Keep the old binary: `sudo cp /usr/local/bin/homelab-monitor /usr/local/bin/homelab-monitor.bak`
before updating. To roll back — stop, put `.bak` back in place, start.
The config requires no backward compatibility: modules simply ignore unknown keys,
but `DisallowUnknownFields` in `PUT /api/config` will report them.

### Backup and restore

Exactly two things need backing up:

```bash
sudo tar czf homelab-monitor-$(date +%F).tar.gz \
  /etc/homelab-monitor /opt/homelab-monitor/plugins
```

Restore: unpack in place, `chown -R homelab:homelab`, restart.
Metrics and logs aren't backed up — they don't exist on disk.

---

## 5. Monitoring the monitor itself

There's no `/healthz` yet, the minimal option is a cron/systemd-timer with curl:

```bash
# /etc/cron.d/homelab-monitor-health
*/5 * * * * root curl -fsS --max-time 3 http://127.0.0.1:7777/api/status >/dev/null || systemctl restart homelab-monitor
```

Be careful with this: if the service is down because of a busy port, restarting won't help,
but it will write to the log every 5 minutes. More reliable — `Restart=on-failure` in the unit and an external
ping (e.g. from another machine), so there's no "restarts itself in a loop".

The memory limit in the unit — `MemoryMax=64M`: on a leak systemd will kill the process and bring it back.

---

## 6. Security: checklist

- [ ] the port listens on LAN, not the internet (`ss -ltnp`, `ufw status`);
- [ ] if exposed to the internet — only through a reverse-proxy with TLS **and** basic-auth/oauth2-proxy;
- [ ] `allow_control=false` until service control is really needed;
- [ ] in `units` only those units you don't mind stopping;
- [ ] the polkit rule lists the same units as `units` in the config;
- [ ] `/etc/homelab-monitor` — `0750`, file `0640`, owner `homelab`;
- [ ] plugins are installed only from sources you've read (`.so` is code with the process's full rights);
- [ ] `journalctl` holds no secrets: modules must not log tokens.

Remember: the API has no authorization, so anyone who reaches the port can disable modules,
rewrite the config and (with control enabled) poke the allowed systemd units.

---

## 7. Current version limitations

| what's missing | consequence |
|---|---|
| metric history | no graphs, only "now" |
| alerts | you learn about a problem when you open the dashboard |
| auth/TLS | trusted network only |
| multi-host | one panel = one machine |
| module settings schema | settings are edited as raw JSON by hand |
| `/metrics` for Prometheus | external monitoring only via `/api/status` |

What's prioritized from this list — in `ROADMAP.md`.
