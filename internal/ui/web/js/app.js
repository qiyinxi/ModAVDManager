// Entry: theme, the optional mock backend (?mock=…), first load, the event stream and the top-level render.

import { t, translateStatic } from './i18n.js'; // first: it loads the locale (and installs ?mock= before that) before the others run
import { h, icon, btn, setText, attr, hydrateIcons } from './dom.js';
import { S, update, subscribe } from './store.js';
import { api, connectEvents } from './api.js';
import { initUI } from './ui.js';
import { initGrid, renderGrid, viewState, setView } from './cards.js';
import { openCreate, openSettings, openDelete, openDeleteMany } from './forms.js';
import { openProxy } from './proxy.js';
import { runCheck, openFeedback, openComponents, openActivity, renderComponentsChip, renderFeedbackChip } from './panels.js';
import { openViewer, openLogs } from './viewer.js';
import { loadUpdate, onUpdate, renderUpdateChip } from './update.js';
import { openManagerSettings } from './settings-page.js';
import { normalTheme, syncTheme } from './theme.js';
import * as A from './actions.js';

const params = new URLSearchParams(location.search);
const $ = (id) => document.getElementById(id);
const bootAt = Date.now();

const load = (k) => { try { return localStorage.getItem(k); } catch { return null; } }; // storage blocked: defaults
const save = (k, v) => { try { localStorage.setItem(k, v); } catch { /* storage blocked: not remembered */ } };

// A row of icon radios (roving tabindex, arrow keys move and pick). apply(v) returns the value it settled on.
function radioRow(el, apply) {
  const btns = [...el.children];
  const set = (v, remember) => {
    v = apply(v, remember);
    for (const b of btns) {
      b.setAttribute('aria-checked', b.dataset.v === v);
      b.tabIndex = b.dataset.v === v ? 0 : -1;
    }
  };
  for (const b of btns) b.addEventListener('click', () => set(b.dataset.v, true));
  el.addEventListener('keydown', (e) => {
    const d = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[e.key];
    if (!d) return;
    e.preventDefault();
    const next = btns[(btns.findIndex((b) => b.tabIndex === 0) + d + btns.length) % btns.length];
    set(next.dataset.v, true);
    next.focus();
  });
  return set;
}

// ---- theme: 系统 / 浅色 / 深色, saved by the back end for this Windows user (the emulators' title bars follow it from
// their next start; theme.js), copied in this browser profile to show it at once (?theme= for screenshots, not saved)
hydrateIcons(document.body);
translateStatic(document); // the locale is loaded by i18n.js before this module runs
window.modavdWindowLabels = { maximize: t('最大化'), restore: t('还原') };
let themePicked = false;
const setTheme = radioRow($('themeSeg'), (theme, remember) => {
  theme = normalTheme(theme);
  if (theme === 'system') delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
  window.modavdWindowTheme?.(theme);
  if (remember) {
    themePicked = true;
    save('modavd.theme', theme);
    api.put('/api/theme', { preference: theme }).catch(() => { /* an older back end: this profile still has it */ });
  }
  return theme;
});
const themeParam = params.get('theme');
setTheme(themeParam || load('modavd.theme'), false);
if (!themeParam) {
  syncTheme({ get: () => api.get('/api/theme'), put: (p) => api.put('/api/theme', { preference: p }), local: load('modavd.theme'),
    picked: () => themePicked })
    .then((theme) => {
      if (!theme || themePicked) return; // a pick made meanwhile wins (it is being saved)
      setTheme(theme, false);
      save('modavd.theme', theme);
    });
}

// ---- the mock backend for design work (?mock=…, never shipped: the server does not serve /dev/) is installed by i18n.js,
// before the locale is read

// ---- wiring
// the focus ring is for the keyboard only (html.kbd): WebView2 focuses a dialog's first control on open and gives the focus
// back on close, which looked like an error frame to a mouse user. Tab, the arrows, Enter, Space and Escape turn it on, a pointer turns it off.
const NAV_KEYS = new Set(['Tab', 'ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight', 'Home', 'End', 'PageUp', 'PageDown', 'Enter', ' ', 'Escape']);
addEventListener('keydown', (e) => { if (NAV_KEYS.has(e.key)) document.documentElement.classList.add('kbd'); }, true);
addEventListener('pointerdown', () => document.documentElement.classList.remove('kbd'), true);

initUI();
initGrid($('grid'));
// ---- 卡片 / 列表 (?view= for screenshots, not remembered)
radioRow($('viewSeg'), (v, remember) => {
  v = v === 'list' ? 'list' : 'card';
  setView(v);
  if (remember) save('modavd.view', v);
  return v;
})(params.get('view') || load('modavd.view'), false);
$('compChip').onclick = () => openComponents();
$('feedbackChip').onclick = () => openFeedback();
$('updChip').onclick = () => openManagerSettings();
$('createBtn').onclick = $('emptyCreate').onclick = openCreate;
$('deleteManyBtn').onclick = () => openDeleteMany();

const failBox = $('failState');
const sigs = {};
const changed = (k, v) => (sigs[k] === v ? false : ((sigs[k] = v), true));
let opened = false;

// ---- render
function render() {
  const root = (S.info && S.info.root) || S.list;
  const list = S.list;
  if (root) {
    const ver = root.version;
    $('ver').hidden = !ver;
    setText($('ver'), ver);
    // the project page opens in the default browser; only where the backend can do that does the name become a link
    const link = $('brandLink');
    const canOpen = !!root.homepage_supported;
    if (link.disabled === canOpen) {
      link.disabled = !canOpen;
      link.title = canOpen ? t('在浏览器里打开 GitHub 页') : '';
      link.onclick = canOpen ? () => A.openHomepage() : null;
    }
  }

  // 组件: red and glowing while the root cannot boot (no banner on the main page); 问题反馈: red and glowing while a
  // failure has not been seen (no failure box under the cards). The red of the chip is the whole signal: neither has a
  // dot, and 问题反馈 has no count of the running tasks (the maintainer on 12-02: 「不要数字和红点」)
  renderComponentsChip($('compChip'));
  renderFeedbackChip($('feedbackChip'));
  renderUpdateChip($('updChip'), $('updBadge'));

  const none = !!list && !list.instances.length;
  const failed = !list && S.loadError;
  if (list) {
    setText($('instCount'), t('{n} 台', { n: list.instances.length }));
    const c = { online: 0, starting: 0, stopping: 0, offline: 0, creating: 0, createfail: 0 };
    for (const inst of list.instances) c[viewState(inst).key.replace('error', 'offline')]++;
    const parts = [['ok', c.online, t('运行中')], ['warn', c.starting, t('开机中')], ['warn', c.creating, t('新建中')], ['warn', c.stopping, t('关机中')], ['err', c.createfail, t('新建失败')], ['idle', c.offline, t('已关机')]].filter((p) => p[1]);
    if (changed('sum', parts.join('|'))) $('summary').replaceChildren(...parts.map(([tone, k, label]) => h('span', { class: 'sum-item tone-' + tone, text: `${k} ${label}` })));
    const full = list.instances.length >= 9;
    attr($('createBtn'), 'aria-disabled', full || null);
    $('createBtn').title = full ? t('最多 9 台实例（编号 0–9，5 除外）') : '';
  }
  $('createBtn').hidden = none || !!failed;
  $('deleteManyBtn').hidden = none || !!failed || !list || list.instances.length < 2;
  $('viewSeg').hidden = none || !!failed;
  $('summary').hidden = none;
  $('grid').hidden = !!failed || none;
  renderGrid();
  if (failed && failBox.err !== S.loadError) {
    failBox.err = S.loadError;
    failBox.replaceChildren(h('span', { class: 'banner-ic' }, icon('alert')), h('h2', { text: S.loadError.message }),
      S.loadError.advice && h('p', { text: S.loadError.advice }), btn('btn btn-secondary', [icon('refresh'), t('重试')], A.loadInstances));
  }
  $('emptyState').hidden = !none;
  failBox.hidden = !failed;
  $('emptyBox').hidden = !none && !failed;

  // the stream is down: a quiet bar first; after 10 s say that what is shown may be old, dim it, offer a retry
  const lost = S.conn === 'lost' || S.conn === 'auth' || (S.conn === 'connecting' && Date.now() - bootAt > 4000);
  const since = S.lostAt || bootAt;
  const stale = lost && S.conn !== 'auth' && Date.now() - since > 10000;
  $('reconnect').hidden = !lost;
  $('reconnect').classList.toggle('auth', S.conn === 'auth');
  $('reconnect').classList.toggle('stale', stale);
  setText($('reconnectText'), S.conn === 'auth' ? t('和后台的连接已失效，请关掉窗口后重新打开 ModAVD')
    : stale ? t('后台没有回应，显示的可能不是最新状态') : t('正在重新连接…'));
  $('reconnectBtn').hidden = !stale;
  $('grid').classList.toggle('stale', stale && !!list);

  // ?open=create | components | check (the old name of components) | feedback | activity | update | settings:<i> | delete:<i> | proxy:<i> |
  // viewer:<i> | logs:<i>  (deep links, screenshots)
  if (!opened && list) {
    opened = true;
    const [k, a] = (params.get('open') || '').split(':');
    const i = Number(a);
    const fn = { create: openCreate, components: () => openComponents(), check: () => openComponents(), activity: () => openActivity(), update: () => openManagerSettings('update'), feedback: () => openFeedback(), settings: () => openSettings(i), delete: () => openDelete(i),
      proxy: () => openProxy(i), viewer: () => openViewer(i), logs: () => openLogs(i, params.get('kind')) }[k];
    if (fn) setTimeout(fn, 30);
  }
}

subscribe(render);
update();
setTimeout(update, 4100);

// ---- data
const loadJobs = () => api.get('/api/jobs').then((r) => { for (const j of r.jobs || []) A.onJob(j); }).catch(() => {});
api.get('/api/info').then((info) => { S.info = info; update(); }).catch(() => {});
A.loadInstances();
loadJobs();
loadUpdate();
runCheck(false);
A.reloadComponents();

const probe = () => api.get('/api/info').then((info) => { S.info = info; }).catch((e) => { if (e.status === 401) { S.conn = 'auth'; update(); } });
let staleTimer = 0;
const events = connectEvents({
  open() {
    if (S.conn === 'lost' || S.conn === 'auth') { loadJobs(); loadUpdate(); } // changes while the stream was down
    S.conn = 'open';
    S.lostAt = 0;
    clearTimeout(staleTimer);
    update();
  },
  lost(closed) {
    if (S.conn === 'auth') return;
    S.conn = 'lost';
    if (!S.lostAt) {
      S.lostAt = Date.now();
      clearTimeout(staleTimer);
      staleTimer = setTimeout(update, 10100);
    }
    update();
    if (closed) probe();
  },
  instances(d) {
    S.list = d;
    S.loadError = null;
    update();
  },
  job: A.onJob,
  update: onUpdate,
  proxy(d) {
    S.proxyMarks = Object.fromEntries((d.marks || []).map((m) => [m.index, m]));
    update();
  },
  log(l) {
    S.logs.push(l);
    if (S.logs.length > 600) S.logs.splice(0, 100);
    update();
  },
});

// 重新连接: ask the server once and open a new stream right away; the 10 s grace starts over
$('reconnectBtn').onclick = () => {
  if (S.conn === 'auth') return;
  S.lostAt = Date.now();
  clearTimeout(staleTimer);
  staleTimer = setTimeout(update, 10100);
  update();
  probe();
  events.reconnect();
};
