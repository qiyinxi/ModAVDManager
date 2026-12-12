// 画面 viewer (click = tap) and the log viewer.

import { t } from './i18n.js';
import { h, icon, btn, setText, attr } from './dom.js';
import { api } from './api.js';
import { S, subscribe, instance, rootBlocked } from './store.js';
import { openDialog } from './ui.js';
import { label } from './format.js';
import * as A from './actions.js';
import { displayTap, paintFrame } from './display.js';
import { createBootScreen } from './bootview.js';
import { openComponents } from './panels.js';

const FRAME_RETRY_DELAY_MS = 6;

export function openViewer(i) {
  const inst = instance(i);
  if (!inst) return;
  const liveFrames = S.info?.live_screenshots !== false;
  const screenName = t('{name} 的当前画面', { name: label(inst) });
  const screen = liveFrames
    ? h('canvas', { class: 'vshot', role: 'img', 'aria-label': screenName })
    : h('img', { class: 'vshot', alt: screenName, draggable: 'false' });
  const unrotated = liveFrames && h('canvas');
  // not live: the card's placeholder (number tile on the dot pattern), what is going on, and 开机 when it is off
  const phMsg = h('span');
  const phLead = h('span', { class: 'vph-lead' });
  const phSub = h('p', { class: 'vph-sub' });
  // the root cannot boot: 开机 opens 组件 at the reason, as on the card
  const startBtn = btn('btn btn-tonal', [icon('power'), t('开机')], () => { if (startBtn.getAttribute('aria-disabled') !== 'true') A.start(i); else if (rootBlocked()) openComponents(); });
  const ph = h('div', { class: 'ph vph' }, h('span', { class: 'ph-tile' }, h('span', { class: 'ph-num', text: String(i) })),
    h('p', { class: 'vph-text' }, phLead, phMsg), phSub, startBtn);
  const boot = createBootScreen();
  const frame = h('div', { class: 'viewer-frame off', role: 'group', 'aria-label': t('「{name}」的画面', { name: label(inst) }) }, screen, ph, boot.el);
  const fps = h('input', { type: 'range', min: '2', max: '30', value: '15', 'aria-label': t('目标帧率') });
  const target = h('span', { text: t('目标 {fps} 帧/秒', { fps: fps.value }) });
  const keys = [['back', t('返回')], ['home', t('主页')], ['recents', t('最近任务')]].map(([k, name]) =>
    btn('btn btn-secondary btn-sm', [icon(k), name], () => { if (!frame.classList.contains('off')) A.input(i, { type: 'key', key: k }); }));
  const ctl = openDialog({
    title: t('「{name}」的画面', { name: label(inst) }), sub: t('点按画面即在模拟器上点按 · Esc 关闭'), cls: 'dlg-viewer', light: true,
    tools: h('div', { class: 'viewer-tools' },
      liveFrames && h('label', { class: 'viewer-rate' }, fps, target), h('div', { class: 'navkeys' }, keys)),
    body: h('div', { class: 'dlg-body' }, frame),
  });
  frame.setAttribute('aria-describedby', ctl.subEl.id);

  let alive = true;
  let url = null;
  let state = '';
  // due: when the current live poll was meant to start. Pacing from it rather than from when the
  // frame finished keeps the target rate even when the OS rounds each timer up to its tick.
  let timer, pending, frameID = '', fail = 0, due = 0;
  // fresh: the last slot drew a new frame, so its next 204 may be retried once. A still screen then
  // polls once per frame. Starts false: the first poll asks with no frame ID and always gets one.
  let fresh = false;
  // s: live | wait | off | boot | error
  const setState = (s, text = '', sub = '') => {
    const blocked = s === 'off' && rootBlocked();
    if (state === s + text + sub + blocked) return;
    state = s + text + sub + blocked;
    const live = s === 'live';
    frame.classList.toggle('off', !live);
    ph.hidden = live || s === 'boot';
    boot.el.hidden = s !== 'boot';
    frame.classList.toggle('booting', s === 'boot');
    screen.hidden = !live;
    for (const b of keys) attr(b, 'aria-disabled', !live || null);
    phLead.replaceChildren(s === 'wait' || s === 'boot' ? h('span', { class: 'spin' }) : s === 'error' ? icon('alert') : '');
    setText(phMsg, text);
    setText(phSub, blocked ? t('这个目录现在还不能开机，先在顶栏「组件」里处理') : sub);
    phSub.hidden = !phSub.textContent;
    startBtn.hidden = s !== 'off' || text !== OFF;
    attr(startBtn, 'aria-disabled', blocked || null);
  };
  const OFF = t('实例没有开机');
  setState('wait', t('正在取画面…'));

  const schedule = (ms, retry = false) => {
    clearTimeout(timer);
    if (alive && !pending && document.visibilityState === 'visible') timer = setTimeout(() => poll(retry), ms);
  };
  async function poll(scheduledRetry) {
    if (!alive || document.visibilityState !== 'visible') return;
    const t0 = performance.now();
    // If the timer fired after the next frame was due, use it as the regular poll.
    const retry = scheduledRetry && t0 < due;
    if (retry && fps.value !== '30') {
      schedule(due - t0);
      return;
    }
    const cur = instance(i);
    if (!cur) { setState('off', t('这台实例已经不在了')); return; }
    if (cur.status === 'starting' || S.pending[i] === 'start') {
      frameID = '';
      due = 0;
      setState('boot', t('正在开机，开好后这里会显示画面'));
      boot.update(cur);
      schedule(500);
      return;
    }
    if (cur.status !== 'online') {
      frameID = '';
      due = 0;
      setState('off', OFF, t('开机后这里会显示实时画面'));
      schedule(500);
      return;
    }

    pending = new AbortController();
    const timeout = retry ? Math.max(0, Math.floor(due - performance.now())) : 8000;
    const signal = AbortSignal.any([pending.signal, AbortSignal.timeout(timeout)]);
    let u;
    let unchanged = false;
    try {
      const query = liveFrames ? `?format=rgba&after=${encodeURIComponent(frameID)}` : '';
      const res = await api.get(`/api/instances/${i}/screenshot${query}`, { raw: true, signal });
      unchanged = res.status === 204;
      if (!unchanged) {
        if (liveFrames) {
          const data = await res.arrayBuffer();
          signal.throwIfAborted();
          // Too late to draw: fresh stays false and the regular poll fetches this frame again.
          if (retry && performance.now() >= due) return;
          paintFrame(screen, unrotated, res.headers, data);
          // A frame from either the regular poll or the retry allows the next retry.
          fresh = true;
        } else {
          u = URL.createObjectURL(await res.blob());
          const im = new Image();
          im.src = u;
          await im.decode();
          signal.throwIfAborted();
          screen.src = u;
          if (url) URL.revokeObjectURL(url);
          url = u;
          u = null;
        }
        frameID = res.headers.get('X-Shot-Frame') || '';
      }
      signal.throwIfAborted();
      fail = 0;
      setState('live');
    } catch (e) {
      // Only regular polls report errors and back off. A failed retry leaves the current frame alone.
      // fresh is left as is: a failed regular poll clears frameID, so the next reply is a new frame,
      // and a retry only runs after fresh was used up.
      if (!retry && !pending.signal.aborted) {
        frameID = '';
        fail++;
        if (e.status === 409) setState('off', OFF, t('开机后这里会显示实时画面'));
        else if (e.name === 'TimeoutError') setState('error', t('取画面超时'), t('模拟器可能卡住了，过一会儿会再试'));
        else {
          const title = t('取不到画面');
          setState('error', title, [e.message === title ? '' : e.message, e.advice].filter(Boolean).join(' · '));
        }
      }
    } finally {
      if (u) URL.revokeObjectURL(u);
      const now = performance.now();
      let wait;
      let retryNext = false;
      if (pending.signal.aborted || fail) {
        // A cancelled poll (hidden or closed) keeps fresh; showing the window again starts a regular poll.
        due = 0;
        wait = pending.signal.aborted ? 0 : Math.min(10000, 500 * 2 ** fail) - (now - t0);
      } else if (liveFrames) {
        // A regular poll that ran past its slot starts the next one now instead of bursting to catch up.
        if (!retry) due = Math.max((due || t0) + 1000 / Number(fps.value), now);
        wait = due - now;
        if (unchanged && !retry && fresh && fps.value === '30' && wait > FRAME_RETRY_DELAY_MS) {
          retryNext = true;
          wait = FRAME_RETRY_DELAY_MS;
        }
        // Any 204, retried or not, uses up the retry until a new frame is drawn again.
        if (unchanged) fresh = false;
      } else {
        wait = (document.hasFocus() ? 500 : 2000) - (now - t0);
      }
      pending = null;
      schedule(Math.max(0, wait), retryNext);
    }
  }
  const onVisibility = () => {
    if (document.visibilityState !== 'visible') pending?.abort();
    schedule(0);
  };
  document.addEventListener('visibilitychange', onVisibility);
  fps.addEventListener('input', () => setText(target, t('目标 {fps} 帧/秒', { fps: fps.value })));
  schedule(0);

  frame.addEventListener('click', (e) => {
    if (frame.classList.contains('off')) return;
    const r = frame.getBoundingClientRect();
    // The screenshot is the running display; config may already describe the next boot.
    const width = liveFrames ? screen.width : screen.naturalWidth;
    const height = liveFrames ? screen.height : screen.naturalHeight;
    const tap = displayTap(r, width, height, e.clientX, e.clientY);
    if (!tap) return;
    const rip = h('span', { class: 'ripple' });
    rip.style.left = (e.clientX - r.left) + 'px';
    rip.style.top = (e.clientY - r.top) + 'px';
    frame.append(rip);
    setTimeout(() => rip.remove(), 600);
    A.input(i, tap);
  });
  const un = subscribe(() => {
    const cur = instance(i);
    if (!cur) return;
    setText(ctl.titleEl, t('「{name}」的画面', { name: label(cur) }));
    attr(frame, 'aria-label', t('「{name}」的画面', { name: label(cur) }));
    attr(screen, liveFrames ? 'aria-label' : 'alt', t('{name} 的当前画面', { name: label(cur) }));
  });
  ctl.onClose.push(() => {
    alive = false;
    clearTimeout(timer);
    pending?.abort();
    document.removeEventListener('visibilitychange', onVisibility);
    un();
    if (url) URL.revokeObjectURL(url);
  });
}

// ---- logs
const LOGCAT_LVL = /^\S+\s+\S+\s+\d+\s+\d+\s+([VDIWEF])\s/;

function lineClass(kind, line) {
  if (kind === 'logcat') {
    const m = LOGCAT_LVL.exec(line);
    return m ? { E: 'error', F: 'error', W: 'warn', V: 'dim', D: 'dim' }[m[1]] || '' : '';
  }
  return /^(ERROR|FATAL|PANIC)\b/.test(line) ? 'error' : /^WARNING\b/.test(line) ? 'warn' : '';
}

export function openLogs(i, kind0) {
  const inst = instance(i);
  if (!inst) return;
  let kind = kind0 === 'logcat' ? 'logcat' : 'emulator';
  let lines = 300;
  let follow = true;
  let text = null;
  let seq = 0;

  const tabs = [['emulator', t('模拟器')], ['logcat', 'logcat']].map(([k, name]) =>
    btn('tab', name, () => setKind(k), { role: 'tab', id: `lt-${k}`, 'aria-controls': 'logview' }));
  const tablist = h('div', { class: 'tabs', role: 'tablist', 'aria-label': t('日志种类') }, tabs);
  tablist.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
    e.preventDefault();
    setKind(kind === 'emulator' ? 'logcat' : 'emulator');
    tabs[kind === 'emulator' ? 0 : 1].focus();
  });
  const sel = h('select', { class: 'select', 'aria-label': t('显示的行数') }, [300, 1000, 3000].map((n) => h('option', { value: String(n), text: t('最近 {n} 行', { n }) })));
  sel.addEventListener('change', () => { lines = Number(sel.value); load(true); });
  const chk = h('input', { type: 'checkbox', checked: true });
  chk.addEventListener('change', () => { follow = chk.checked; if (follow) load(true); });
  const view = h('pre', { class: 'logview', id: 'logview', role: 'tabpanel', tabindex: '0' });
  // scrolling up to read stops 实时跟随; scrolling back to the end turns it on again
  view.addEventListener('scroll', () => {
    if (text == null) return;
    const atEnd = view.scrollHeight - view.scrollTop - view.clientHeight <= 32;
    if (atEnd !== follow) follow = chk.checked = atEnd; // the next 3 s tick reloads
  }, { passive: true });
  // a selection inside the log survives: no refresh while there is one
  const selecting = () => { const s = getSelection(); return !!s && !s.isCollapsed && view.contains(s.anchorNode); };
  const ctl = openDialog({
    title: t('「{name}」的日志', { name: label(inst) }), sub: inst.serial, cls: 'dlg-logs', light: true,
    body: h('div', { class: 'dlg-body' },
      h('div', { class: 'logs-bar' }, tablist, h('span', { class: 'spacer' }), sel,
        h('label', { class: 'checkbox' }, chk, h('span', { text: t('实时跟随') })), btn('btn btn-secondary', [icon('refresh'), t('刷新')], () => load(true))),
      view),
    foot: h('footer', { class: 'dlg-foot' }, h('span', { class: 'foot-note', text: t('最新那份日志的末尾。完整日志在日志目录里。') }),
      btn('btn btn-ghost', [icon('folder'), t('打开日志目录')], () => A.openFolder('logs'))),
  });

  function setKind(k) {
    kind = k;
    for (const tab of tabs) {
      attr(tab, 'aria-selected', tab.id === `lt-${k}`);
      tab.tabIndex = tab.id === `lt-${k}` ? 0 : -1;
    }
    attr(view, 'aria-labelledby', `lt-${k}`);
    text = null;
    load(true);
  }

  function showState(ic, msg, sub) {
    text = null;
    view.replaceChildren(h('div', { class: 'log-state' }, ic === 'spin' ? h('span', { class: 'spin' }) : icon(ic), h('div', { text: msg }), sub && h('div', { class: 'muted', text: sub })));
  }

  async function load(manual) {
    const my = ++seq;
    // Keep a selected log line intact.  The next interval (or a manual refresh after
    // the selection is cleared) will fetch the newest tail without replacing it mid-read.
    if (text != null && selecting()) return;
    if (manual && text == null) showState('spin', t('正在读取日志…'));
    try {
      const body = await api.get(`/api/instances/${i}/log?kind=${kind}&lines=${lines}`);
      if (my !== seq || body === text) return;
      const atEnd = view.scrollHeight - view.scrollTop - view.clientHeight < 32;
      if (!body.trim()) { showState('file', t('日志是空的')); return; }
      text = body;
      view.replaceChildren(...body.replace(/\n$/, '').split('\n').map((l) => h('span', { class: 'll ' + lineClass(kind, l), text: l })));
      if (follow || atEnd || manual) view.scrollTop = view.scrollHeight;
    } catch (e) {
      if (my !== seq) return;
      if (e.status === 404) showState('file', kind === 'logcat' ? t('还没有 logcat 日志') : t('还没有模拟器日志'), t('实例开过一次机才会有日志。'));
      else showState('alert', e.message, e.advice);
    }
  }

  setKind(kind);
  const timer = setInterval(() => { if (follow && document.visibilityState === 'visible' && !selecting()) load(); }, 3000);
  ctl.onClose.push(() => { clearInterval(timer); seq++; });
}
