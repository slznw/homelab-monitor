'use strict';

/* homelab-monitor UI: vanilla DOM, no framework, no build step.
   Pages are hash routes; each page polls its endpoint and replaces nodes. */

const $ = (sel, root = document) => root.querySelector(sel);

function el(tag, attrs = {}, ...kids) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === null || v === undefined || v === false) continue;
    if (k === 'class') node.className = v;
    else if (k === 'html') node.innerHTML = v;
    else if (k === 'value') node.value = v;
    else if (k.startsWith('on') && typeof v === 'function') node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    node.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return node;
}

const escapeHTML = (s) => String(s).replace(/[&<>"']/g, (c) => (
  { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
));

function fmtBytes(n) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let v = Number(n) || 0;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return `${v.toFixed(i ? 1 : 0)} ${units[i]}`;
}

async function api(path, opts = {}) {
  const init = { ...opts, headers: { ...(opts.headers || {}) } };
  if (opts.body !== undefined && typeof opts.body !== 'string') {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(opts.body);
  }
  const res = await fetch(path, init);
  const type = res.headers.get('content-type') || '';
  const data = type.includes('json') ? await res.json() : await res.text();
  if (!res.ok) {
    if (res.status === 401 && path !== '/api/login') showLogin();
    const msg = data && typeof data === 'object' && data.error
      ? data.error
      : (typeof data === 'string' && data.trim() ? data : res.statusText);
    throw new Error(msg);
  }
  return data;
}

let loginShown = false;

function showLogin(msg) {
  if (loginShown) return;
  loginShown = true;
  if (state.es) { state.es.close(); state.es = null; }
  if (state.timer) { clearInterval(state.timer); state.timer = 0; }

  const input = el('input', {
    class: 'inp', type: 'password', placeholder: 'api token', autocomplete: 'current-password',
  });
  const err = el('span', { class: 'crit small' }, msg || '');
  const form = el('form', { class: 'loginbox' },
    el('h1', {}, 'homelab-monitor'),
    el('p', { class: 'muted small' }, 'auth is on — enter the token from -token-file'),
    input,
    el('div', { class: 'actions' },
      el('button', { class: 'btn', type: 'submit' }, 'login'),
      err));
  form.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    err.textContent = '';
    try {
      await api('/api/login', { method: 'POST', body: { token: input.value } });
      location.reload();
    } catch (e) {
      err.textContent = e.message;
    }
  });
  document.body.append(el('div', { class: 'loginwrap' }, form));
  input.focus();
}

function toast(msg, bad = false) {
  const t = el('div', { class: 'toast' + (bad ? ' bad' : '') }, msg);
  document.body.append(t);
  setTimeout(() => t.remove(), 2800);
}

const state = { route: '', timer: 0, es: null };
const openPanels = new Set();
const openSettings = new Set();

function row(label, value, hint) {
  return el('div', { class: 'row' },
    el('span', {}, label),
    el('b', { class: hint ? 'hint-' + hint : '' }, value));
}

function stateClass(s) {
  return s === 'running' ? 'ok' : s === 'error' ? 'crit' : 'muted';
}

function hintClass(h) {
  return h ? 'hint-' + h : '';
}

/* --- dashboard ------------------------------------------------------------ */

function renderDashboard() {
  const view = $('#view');
  const meta = el('span', { class: 'muted' }, '…');
  const host = el('div', { class: 'rows' });
  const grid = el('div', { class: 'grid' });

  view.append(
    el('div', { class: 'head' }, el('h1', {}, 'dashboard'), meta),
    el('section', { class: 'card wide' }, el('h2', {}, 'this host'), host),
    grid,
  );

  async function tick() {
    if (state.route !== 'dashboard') return;
    try {
      const [st, widgets] = await Promise.all([api('/api/status'), api('/api/widgets')]);
      meta.textContent =
        `v${st.version} · up ${st.uptime} · heap ${fmtBytes(st.mem.heap_alloc)} · ` +
        `${st.modules.running}/${st.modules.total} modules running`;
      host.replaceChildren(
        row('listen', st.listen),
        row('runtime', st.go),
        row('memory', `${fmtBytes(st.mem.heap_alloc)} heap / ${fmtBytes(st.mem.sys)} reserved`),
        row('gc cycles', String(st.mem.num_gc)),
      );
      if (widgets.length) {
        grid.replaceChildren(...widgets.map(widgetCard));
      } else {
        grid.replaceChildren(el('section', { class: 'card wide muted' },
          'no modules running — enable one on the modules page'));
      }
    } catch (e) {
      meta.textContent = 'error: ' + e.message;
    }
  }

  state.timer = setInterval(tick, 2000);
  tick();
}

function widgetCard(w) {
  const card = el('section', { class: 'card' },
    el('h2', {}, w.title || w.module),
    el('div', { class: 'rows' },
      ...(w.rows || []).map((r) => row(r.label, r.value, r.hint))));
  if (w.module === 'system') {
    const box = el('div', { class: 'sparkbox', 'data-spark': 'system' });
    card.append(box);
    drawSpark(box);
    refreshSpark(false);
  }
  return card;
}

/* --- sparkline for the system card (no chart lib, just an svg polyline) --- */

const spark = { win: '5m', data: null, at: 0, busy: false };

const pct = (v) => Math.max(0, Math.min(100, Number(v) || 0));

function sparkLine(points, field) {
  const n = points.length;
  if (n < 2) return '';
  return points.map((p, i) =>
    `${(i / (n - 1) * 100).toFixed(2)},${(30 - pct(p[field]) * 0.3).toFixed(2)}`).join(' ');
}

function drawSpark(box) {
  const points = (spark.data && spark.data.points) || [];
  if (!points.length) { box.replaceChildren(); return; }
  const last = points[points.length - 1];
  const tabs = ['5m', '1h'].map((w) =>
    el('button', {
      class: 'btn mini' + (spark.win === w ? '' : ' ghost'),
      'data-spark-win': w,
    }, w));
  box.replaceChildren(
    el('div', { class: 'sparkhead' },
      el('span', { class: 'muted small' }, 'cpu / ram %'),
      el('span', { class: 'spacer' }),
      ...tabs),
    el('div', {
      class: 'spark',
      html: `<svg viewBox="0 0 100 30" preserveAspectRatio="none">` +
        `<polyline class="s-cpu" points="${sparkLine(points, 'cpu_percent')}"/>` +
        `<polyline class="s-mem" points="${sparkLine(points, 'mem_used_pct')}"/>` +
        `</svg>`,
    }),
    el('div', { class: 'muted small' },
      `cpu ${last.cpu_percent.toFixed(1)}% · ram ${last.mem_used_pct.toFixed(1)}%`));
}

async function refreshSpark(force) {
  if (!force && Date.now() - spark.at < 8000) return;
  if (spark.busy) return;
  spark.busy = true;
  try {
    spark.data = await api(`/api/mod/system/history?window=${spark.win}`);
  } catch {
    spark.data = spark.win === (spark.data && spark.data.window) ? spark.data : null;
  }
  spark.at = Date.now();
  spark.busy = false;
  document.querySelectorAll('[data-spark="system"]').forEach(drawSpark);
}

document.addEventListener('click', (ev) => {
  const btn = ev.target.closest('[data-spark-win]');
  if (!btn) return;
  spark.win = btn.dataset.sparkWin;
  spark.at = 0;
  refreshSpark(true);
  document.querySelectorAll('[data-spark="system"]').forEach(drawSpark);
});

/* --- modules -------------------------------------------------------------- */

function renderModules() {
  const view = $('#view');
  const meta = el('span', { class: 'muted' });
  const list = el('div', { class: 'stack' });
  view.append(el('div', { class: 'head' }, el('h1', {}, 'modules'), meta), list);

  async function tick() {
    if (state.route !== 'modules') return;
    try {
      const mods = await api('/api/modules');
      meta.textContent = `${mods.filter((m) => m.state === 'running').length} running of ${mods.length}`;
      if (openSettings.size) return; // do not wipe a form the user is editing
      list.replaceChildren(...mods.map(moduleCard));
      for (const card of list.children) {
        const name = card.dataset.module;
        if (openPanels.has(name)) attachPanel(card, name);
      }
    } catch (e) {
      meta.textContent = 'error: ' + e.message;
    }
  }

  state.timer = setInterval(tick, 3000);
  tick();
}

function moduleCard(m) {
  return el('section', { class: 'card module', 'data-module': m.name },
    el('div', { class: 'cardhead' },
      el('h2', {}, m.name),
      el('span', { class: 'badge ' + stateClass(m.state) }, m.state),
      el('span', { class: 'badge muted' }, m.source),
      el('span', { class: 'spacer' }),
      el('button', { class: 'btn', onclick: () => flip(m) }, m.enabled ? 'disable' : 'enable'),
      el('button', { class: 'btn ghost', onclick: () => restart(m) }, 'restart'),
      m.has_schema
        ? el('button', { class: 'btn ghost', onclick: () => toggleSettings(m.name) }, 'settings')
        : null,
      m.has_panel
        ? el('button', { class: 'btn ghost', onclick: () => togglePanel(m.name) }, 'panel')
        : null),
    el('p', { class: 'muted small' }, m.description || ''),
    m.message ? el('p', { class: 'crit small' }, m.message) : null);
}

async function flip(m) {
  try {
    await api(`/api/modules/${encodeURIComponent(m.name)}/${m.enabled ? 'disable' : 'enable'}`, { method: 'POST' });
    toast(`${m.name} ${m.enabled ? 'disabled' : 'enabled'}`);
  } catch (e) {
    toast(e.message, true);
  }
}

async function restart(m) {
  try {
    await api(`/api/modules/${encodeURIComponent(m.name)}/restart`, { method: 'POST' });
    toast(`${m.name} restarted`);
  } catch (e) {
    toast(e.message, true);
  }
}

function togglePanel(name) {
  if (openPanels.has(name)) openPanels.delete(name);
  else openPanels.add(name);

  const card = document.querySelector(`[data-module="${CSS.escape(name)}"]`);
  if (!card) return;
  const old = card.querySelector('[data-panel]');
  if (old) old.remove();
  if (openPanels.has(name)) attachPanel(card, name);
}

function attachPanel(card, name) {
  if (card.querySelector('[data-panel]')) return;
  const box = el('div', { class: 'mpanel', 'data-panel': name });
  card.append(box);
  loadPanel(box, name);
}

async function loadPanel(box, name) {
  try {
    box.innerHTML = await api(`/api/mod/${encodeURIComponent(name)}/panel`);
  } catch (e) {
    box.innerHTML = `<p class="crit">${escapeHTML(e.message)}</p>`;
  }
}

/* --- per-module settings form (from api.Schema) --------------------------- */

function toggleSettings(name) {
  if (openSettings.has(name)) openSettings.delete(name);
  else openSettings.add(name);

  const card = document.querySelector(`[data-module="${CSS.escape(name)}"]`);
  if (!card) return;
  const old = card.querySelector('[data-settings]');
  if (old) old.remove();
  if (openSettings.has(name)) attachSettings(card, name);
}

function closeSettings(name) {
  openSettings.delete(name);
  const card = document.querySelector(`[data-module="${CSS.escape(name)}"]`);
  if (!card) return;
  const box = card.querySelector('[data-settings]');
  if (box) box.remove();
}

async function attachSettings(card, name) {
  const box = el('div', { class: 'mpanel msettings', 'data-settings': name },
    el('p', { class: 'muted small' }, 'loading settings…'));
  card.append(box);
  try {
    const [fields, cfg] = await Promise.all([
      api(`/api/modules/${encodeURIComponent(name)}/schema`),
      api('/api/config'),
    ]);
    const mc = (cfg.modules && cfg.modules[name]) || {};
    box.replaceChildren(settingsForm(name, fields, { ...(mc.settings || {}) }));
  } catch (e) {
    box.replaceChildren(el('p', { class: 'crit small' }, e.message));
  }
}

function settingsForm(name, fields, current) {
  const inputs = new Map();
  const rows = fields.map((f) => {
    const val = current[f.key] !== undefined ? String(current[f.key]) : '';
    let input;
    if (f.type === 'bool' && !(f.options && f.options.length)) {
      input = el('select', { class: 'sel' },
        el('option', { value: '' }, '(default' + (f.default ? ': ' + f.default : '') + ')'),
        el('option', { value: 'true' }, 'true'),
        el('option', { value: 'false' }, 'false'));
      input.value = val;
    } else if (f.options && f.options.length) {
      input = el('select', { class: 'sel' },
        el('option', { value: '' }, '(default' + (f.default ? ': ' + f.default : '') + ')'),
        ...f.options.map((o) => el('option', { value: o }, o)));
      input.value = val;
    } else {
      input = el('input', {
        class: 'inp',
        type: f.type === 'secret' ? 'password' : 'text',
        placeholder: f.default ? 'default: ' + f.default : '',
        value: val,
        spellcheck: 'false',
        autocomplete: f.type === 'secret' ? 'new-password' : 'off',
      });
    }
    inputs.set(f.key, input);
    return el('label', { class: 'field' },
      el('span', { class: 'flabel' },
        f.label || f.key,
        f.label && f.label !== f.key ? el('code', {}, f.key) : null),
      input,
      f.help ? el('span', { class: 'muted small' }, f.help) : null);
  });

  const msg = el('span', { class: 'muted small' });
  const save = el('button', {
    class: 'btn',
    onclick: async () => {
      msg.textContent = 'saving…';
      try {
        const cfg = await api('/api/config');
        if (!cfg.modules) cfg.modules = {};
        const mc = cfg.modules[name] || { enabled: false };
        const settings = { ...(mc.settings || {}) };
        for (const [k, input] of inputs) settings[k] = input.value;
        cfg.modules[name] = { ...mc, settings };
        await api('/api/config', { method: 'PUT', body: cfg });
        toast(`${name} settings saved`);
        closeSettings(name);
      } catch (e) {
        msg.textContent = e.message;
        toast(e.message, true);
      }
    },
  }, 'save');

  return el('div', { class: 'settingsgrid' },
    ...rows,
    el('div', { class: 'actions' },
      save,
      el('button', { class: 'btn ghost', onclick: () => closeSettings(name) }, 'close'),
      msg));
}

/* module panels can ask for an action with data-hl-action + data-hl-body */
document.addEventListener('click', async (ev) => {
  const btn = ev.target.closest('[data-hl-action]');
  if (!btn) return;
  ev.preventDefault();
  const label = btn.textContent;
  btn.disabled = true;
  btn.textContent = '…';
  try {
    const body = btn.dataset.hlBody ? JSON.parse(btn.dataset.hlBody) : undefined;
    await api(btn.dataset.hlAction, { method: btn.dataset.hlMethod || 'POST', body });
    btn.textContent = 'ok';
    const box = btn.closest('[data-panel]');
    if (box) setTimeout(() => loadPanel(box, box.dataset.panel), 600);
  } catch (e) {
    btn.textContent = 'fail';
    toast(e.message, true);
  }
  setTimeout(() => { btn.textContent = label; btn.disabled = false; }, 1200);
});

/* --- settings ------------------------------------------------------------- */

function renderSettings() {
  const view = $('#view');
  const ta = el('textarea', { class: 'json', spellcheck: 'false' });
  const msg = el('span', { class: 'muted small' });

  async function load() {
    try {
      ta.value = JSON.stringify(await api('/api/config'), null, 2);
      msg.textContent = 'loaded from disk';
    } catch (e) {
      msg.textContent = 'error: ' + e.message;
    }
  }

  view.append(
    el('div', { class: 'head' }, el('h1', {}, 'settings'), msg),
    el('div', { class: 'actions' },
      el('button', {
        class: 'btn',
        onclick: async () => {
          try {
            const cfg = JSON.parse(ta.value);
            const saved = await api('/api/config', { method: 'PUT', body: cfg });
            ta.value = JSON.stringify(saved, null, 2);
            msg.textContent = 'saved and applied';
            toast('config saved');
          } catch (e) {
            msg.textContent = 'error: ' + e.message;
            toast(e.message, true);
          }
        },
      }, 'save & apply'),
      el('button', { class: 'btn ghost', onclick: load }, 'reload'),
      el('span', { class: 'muted small' },
        'listen and plugins_dir changes need a restart; modules apply immediately')),
    ta,
  );

  load();
}

/* --- logs ----------------------------------------------------------------- */

const levels = { debug: 0, info: 1, warn: 2, error: 3 };

function renderLogs() {
  const view = $('#view');
  const box = el('div', { class: 'logbox' });
  const filter = el('select', { class: 'sel' });
  for (const l of Object.keys(levels)) filter.append(el('option', { value: l }, l));
  filter.value = 'debug';

  view.append(
    el('div', { class: 'head' },
      el('h1', {}, 'logs'),
      filter,
      el('button', { class: 'btn ghost', onclick: () => box.replaceChildren() }, 'clear')),
    box,
  );

  const es = new EventSource('/api/logs/stream');
  state.es = es;

  es.onmessage = (ev) => {
    let e;
    try { e = JSON.parse(ev.data); } catch { return; }
    if ((levels[e.level] ?? 1) < levels[filter.value]) return;

    const stick = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
    box.append(el('div', { class: 'logline ' + e.level },
      el('span', { class: 'lt' }, new Date(e.time).toLocaleTimeString()),
      el('span', { class: 'lm' }, e.module || 'core'),
      el('span', { class: 'lx' }, e.message)));
    while (box.childElementCount > 500) box.firstElementChild.remove();
    if (stick) box.scrollTop = box.scrollHeight;
  };
  /* EventSource reconnects by itself; onerror needs no handler */
}

/* --- router --------------------------------------------------------------- */

const routes = {
  dashboard: renderDashboard,
  modules: renderModules,
  settings: renderSettings,
  logs: renderLogs,
};

function routeName() {
  const raw = location.hash.replace(/^#\/?/, '');
  return routes[raw] ? raw : 'dashboard';
}

function nav() {
  if (state.es) { state.es.close(); state.es = null; }
  if (state.timer) { clearInterval(state.timer); state.timer = 0; }
  openSettings.clear();

  const name = routeName();
  state.route = name;
  document.querySelectorAll('[data-nav]').forEach((a) => {
    a.classList.toggle('on', a.dataset.nav === name);
  });
  const view = $('#view');
  view.replaceChildren();
  routes[name]();
}

async function refreshHeader() {
  try {
    const st = await api('/api/status');
    $('#host').textContent = st.listen;
    $('#foot').textContent =
      `v${st.version} · ${st.go} · heap ${fmtBytes(st.mem.heap_alloc)} · ` +
      (st.auth ? 'auth on' : 'no auth, LAN only');
    if (st.auth && !$('#logout')) {
      const b = el('button', {
        class: 'btn mini ghost', id: 'logout',
        onclick: async () => {
          try { await api('/api/logout', { method: 'POST' }); } catch { /* cookie is gone anyway */ }
          location.reload();
        },
      }, 'logout');
      $('#foot').parentElement.append(b);
    }
  } catch (e) {
    if (e.message !== 'unauthorized') $('#host').textContent = 'offline';
  }
}

function boot() {
  if (!location.hash) history.replaceState(null, '', '#/dashboard');
  window.addEventListener('hashchange', nav);
  nav();
  refreshHeader();
  setInterval(refreshHeader, 15000);
}

if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot);
else boot();
