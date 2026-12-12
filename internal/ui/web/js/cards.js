// Instance cards: keyed by index, built once and patched in place (an update never loses the thumbnail).
// The same elements make both views: cards in a grid, or 56px rows in one surface (.grid.is-list, CSS only).

import { t, colon, comma } from './i18n.js';
import { h, icon, btn, ibtn, keyed, setText, attr } from './dom.js';
import { S, lastJob, jobsSorted, rootBlocked, ksuOffered } from './store.js';
import { label, ownTitle, stripInst, pct, cfgText } from './format.js';
import * as A from './actions.js';
import { openMenu } from './ui.js';
import { openSettings, openDelete } from './forms.js';
import { openProxy, markOf } from './proxy.js';
import { openViewer, openLogs } from './viewer.js';
import * as panels from './panels.js';
import { openPlayStore, openGSFID } from './playstore.js';
import { openKernelSU, openKernelSUModules } from './kernelsu.js';
import { openGLES32, GLES32_NOTE } from './gles32.js';

const cards = new Map();
let grid;
let io;
let skeleton = null;
let view = 'card';
const $apk = () => document.getElementById('apkInput');
const BLOCKED = t('这个目录现在还不能开机，先在顶栏「组件」里处理');
const FIRST_START = t('首次开机会做初始化，约 1⁠–⁠2 分钟');

export function initGrid(el) {
  grid = el;
  io = new IntersectionObserver((es) => {
    for (const e of es) if (e.target.card) e.target.card.visible = e.isIntersecting;
    tick();
  }, { rootMargin: '120px' });
  setInterval(tick, 250);
  addEventListener('focus', tick);
  document.addEventListener('visibilitychange', tick);
  $apk().addEventListener('change', () => {
    const f = $apk().files[0];
    $apk().value = '';
    if (f) A.install(Number($apk().dataset.index), f);
  });
}

export const getView = () => view;

export function setView(v) {
  v = v === 'list' ? 'list' : 'card';
  if (v === view && grid.classList.contains('is-list') === (v === 'list')) return;
  view = v;
  grid.classList.toggle('is-list', v === 'list');
  if (skeleton) {
    for (const s of skeleton) s.remove();
    skeleton = null;
  }
  renderGrid();
  tick();
}

function pickApk(i) {
  $apk().dataset.index = String(i);
  $apk().click();
}


// What a card shows: the instance status refined by the job running on it.
export function viewState(inst) {
  const i = inst.index;
  const job = lastJob(i, true);
  const kind = (job && job.kind) || S.pending[i];
  let key = 'offline';
  if (kind === 'create' || kind === 'resume' || inst.status === 'creating') key = 'creating';
  else if (inst.status === 'create_failed') key = 'createfail';
  else if (kind === 'stop' || inst.busy === 'stopping') key = 'stopping';
  else if (kind === 'start' || inst.status === 'starting' || inst.busy === 'starting') key = 'starting';
  else if (inst.status === 'online') key = 'online';
  // A boot that failed stays the card's state until the next boot (or 重试初始化) starts: that is a newer job, and
  // this one stops being the last. Nothing on the card closes it.
  let failed = null;
  if (!kind) {
    const lj = lastJob(i);
    if (lj && lj.state === 'failed') failed = lj;
  }
  if (failed && key === 'offline' && failed.kind === 'start') key = 'error';
  return { key, job, kind, failed };
}

const PILL = { online: [t('运行中'), 'ok'], starting: [t('开机中'), 'warn'], stopping: [t('关机中'), 'warn'], offline: [t('已关机'), 'idle'], error: [t('开机失败'), 'err'],
  creating: [t('新建中'), 'warn'], createfail: [t('新建失败'), 'err'] };
const FAIL = { 'import-game': t('导入游戏失败'), start: t('开机失败'), stop: t('关机失败'), install: t('安装失败'), create: t('新建失败'), 'disk-compact': t('整理磁盘失败'), clone: t('复制实例失败'),
  'playstore-install': t('补全 Google Play 商店失败'), 'playstore-uninstall': t('移除 Google Play 商店失败'),
  'ksu-install': t('启用 KernelSU 失败'), 'ksu-uninstall': t('移除 KernelSU 失败'),
  'ksu-module-install': t('导入 KernelSU 模块失败'), 'ksu-module-remove': t('移除 KernelSU 模块失败'),
  'gles32-on': t('开启报告 GLES 3.2 失败'), 'gles32-off': t('关闭报告 GLES 3.2 失败') };
// 补全 / 移除 Google Play 商店: stops and boots the instance cold; the card is busy with it the whole time
const STORE_JOB = { 'playstore-install': [t('补全商店中'), t('正在补全 Google Play 商店…')], 'playstore-uninstall': [t('移除商店中'), t('正在移除 Google Play 商店…')],
  'ksu-install': [t('启用 KernelSU 中'), t('正在启用 KernelSU…')], 'ksu-uninstall': [t('移除 KernelSU 中'), t('正在移除 KernelSU…')],
  'ksu-module-install': [t('导入模块中'), t('正在导入 KernelSU 模块…')], 'ksu-module-remove': [t('移除模块中'), t('正在移除 KernelSU 模块…')],
  'gles32-on': [t('改版本中'), t('正在开启报告 GLES 3.2…')], 'gles32-off': [t('改版本中'), t('正在关闭报告 GLES 3.2…')] };

function skeletonFor(v) {
  const sk = (cls) => h('div', { class: 'sk ' + cls });
  if (v === 'list') {
    return [0, 1, 2].map(() => h('div', { class: 'card skel', 'aria-hidden': 'true' },
      sk('sk-pill'), h('div', { class: 'sk-titles' }, sk('sk-title'), sk('sk-sub')), sk('sk-cfg'), sk('sk-addr'), sk('sk-btn')));
  }
  return [0, 1, 2].map(() => h('div', { class: 'card skel', 'aria-hidden': 'true' }, h('div', { class: 'screen sk' }),
    h('div', { class: 'card-body' }, sk('sk-title'), sk('sk-sub')), h('div', { class: 'card-actions' }, sk('sk-btn'))));
}

export function renderGrid() {
  if (!S.list) {
    if (!skeleton) {
      skeleton = skeletonFor(view);
      grid.replaceChildren(...skeleton);
      grid.setAttribute('aria-busy', 'true');
    }
    return;
  }
  if (skeleton) {
    for (const s of skeleton) s.remove();
    skeleton = null;
    grid.removeAttribute('aria-busy');
  }
  keyed(grid, cards, [...S.list.instances].sort((a, b) => a.index - b.index), (x) => x.index, (x) => makeCard(x.index), updateCard);
}

function makeCard(i) {
  const c = { i, url: null, next: 0, last: 0, fail: 0, visible: false };
  const view = () => { if (c.inst.status === 'online') openViewer(i); };
  const menu = () => openMenu(c.more, menuItems(c));
  c.img = h('img', { class: 'shot', alt: '', draggable: 'false' });
  c.phText = h('span', { class: 'ph-text' });
  c.progMsg = h('span', { class: 'prog-msg' });
  c.progFill = h('i');
  c.progBar = h('div', { class: 'bar' }, c.progFill);
  // no live region here: a boot reports every 2.5 s; the toast at the end says how it went
  // decoration only: the screen itself is the button (a nested button would open the viewer twice)
  c.peek = h('span', { class: 'peek', 'aria-hidden': 'true' }, icon('screen'));
  // 开机失败 and 新建失败: to the task in 问题反馈, landed on the way a click on the glowing 问题反馈 lands on a failure
  const showFailure = () => { if (c.failure) panels.openActivity(c.failure.job, c.failure.inst); };
  const activateScreen = () => {
    if (!c.inst) return;
    // 开机失败 and 新建失败: the screen is the way to 问题反馈 at that task (开机 and 重试初始化 are in 更多)
    if (c.failure) return showFailure();
    if (c.inst.status === 'online') return openViewer(i);
    const mode = c.primary.dataset.mode;
    if (mode === 'blocked') panels.openComponents();
    else if (mode === 'start') A.start(i);
    else if (mode === 'resume') A.resumeCreate(i);
  };
  const screenKey = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); activateScreen(); } };
  c.phNum = h('span', { class: 'ph-num', text: String(i) });
  c.phTile = h('span', { class: 'ph-tile' }, c.phNum);
  c.screen = h('div', { class: 'screen', role: 'button', onclick: activateScreen, onkeydown: screenKey },
    h('div', { class: 'ph' }, c.phTile, c.phText),
    c.img,
    h('div', { class: 'prog' }, h('div', { class: 'prog-row' }, h('span', { class: 'spin' }), c.progMsg), c.progBar),
    c.peek);
  c.title = h('h2', { class: 'card-title', id: `card-t-${i}` });
  // The marks after the instance name are single glyphs, with no box behind them. The rule (the styles are in app.css, with the same text):
  //  - A mark is an 18px cell with a 1px --line-2 frame (inset box-shadow, radius 5px) and no background colour, with exactly one capital
  //    letter (14px, weight 600, 10px cap height, 4px above and below at 1x) or one icon in it. The ink of every mark is 10px, y 4–14;
  //    the cat head is drawn at 14.5px and the monitor at 12.83px for that, the ADB tag is the letter A like G and K. Colour is
  //    --text-2 (--tf for the adb tag, which is a button too, and a proxy mark in tone-warn / tone-err; the icon only, never a background).
  //    The two buttons (cat head, A) darken the frame to --text-3 on hover. No words, no second letter; what it means goes in its title and aria-label.
  //  - Today: cat head = 按应用走代理, G = Google Play 商店, K = KernelSU,
  //    monitor with a slash = 无头 (headless).
  //  - Order: marks that are always there come first; marks that come and go with the run state come last, so one
  //    appearing never pushes the others.
  //  - In the card view the marks sit at the right end of the title line (the name takes the rest of the width), where
  //    the status label is in the list view. The list view keeps them after the name.
  //  - The card view shows no status label in any state (ModAVD/ModAVD#463): the screen already says it (the live picture,
  //    the 未开机 placeholder, the boot or shutdown progress, 开机失败 / 新建失败). The label stays in the DOM for screen
  //    readers only (.sr-only in the card view); the list view always shows it (it has a status column).
  //    诊断模式 is on the name's hover text in the card view.
  //  - The card view is the title and one config line. A new state is another single glyph or a hover text, not a
  //    word and not a line; the label showing or not never changes the card's height.
  //  - There is no box under the card: nothing is added below the config line, so no state makes a card taller than
  //    another. The reason of a failure (开机失败, 新建失败) is the screen's hover text, and clicking the screen
  //    (Enter, Space) opens 问题反馈 at that task (the list view's label does the same); software rendering and a data disk that is nearly full are lines on the name's hover
  //    text, the first start's setup (about 1–2 minutes) is a line on the screen's hover text.
  //  - The cat head (pmark) is a single glyph too: an icon-only button that opens the 按应用走代理 dialog. It is
  //    the only mark that is clickable and the only one that can carry a state colour, and only when something is wrong:
  //    it looks like the other marks while the proxy works (tone ok) or has nothing to report yet (tone info), and takes
  //    tone-warn / tone-err when the guest says part of it does not work.
  // 按应用走代理 is on: the mark opens its dialog (title and aria-label are set in updateCard)
  c.pmark = btn('pmark', icon('cat'), () => openProxy(i), { hidden: true });
  // the Google Play Store is in (InstanceInfo.play_store): a mark only; adding and removing it are in 更多操作
  const store = t('已装 Google Play 商店');
  c.smark = h('span', { class: 'smark', role: 'img', title: store, 'aria-label': store, hidden: true, text: 'G' });
  // KernelSU is configured: the letter K, the name is in the title and aria-label
  const kernelSU = t('已配置 KernelSU');
  c.kmark = h('span', { class: 'kmark', role: 'img', title: kernelSU, 'aria-label': kernelSU, hidden: true, text: 'K' });
  // running without a window (started by the CLI or AUTO-MAS): a mark after the others; it comes and goes with the
  // run state, so being last it never moves the G or KernelSU marks (ModAVD/ModAVD#377)
  const headlessTip = t('无头：命令行开的，没有窗口，可以在这里关机');
  c.hmark = h('span', { class: 'hmark', role: 'img', title: headlessTip, 'aria-label': headlessTip, hidden: true }, icon('monitorOff'));
  // the line under the name is for the list view (diagnostics mode, the boot message); the card view hides it
  c.sub = h('div', { class: 'card-sub' });
  c.lmsg = h('div', { class: 'card-sub card-lmsg' });
  c.cfg = h('span', { 'aria-hidden': 'true' });
  c.cfgFull = h('span', { class: 'sr-only' });
  c.pillText = h('span');
  // the list view's label is the same way in (the card view's is for screen readers only, with no click)
  c.pill = h('span', { class: 'pill', onclick: () => { if (getView() === 'list') showFailure(); },
    onkeydown: (e) => { if (getView() === 'list' && c.failure && (e.key === 'Enter' || e.key === ' ')) { e.preventDefault(); showFailure(); } } }, c.pillText);
  const copyAdb = () => A.copy(c.inst.adb_address);
  c.adbTag = btn('adb-tag tone-idle', 'A', copyAdb);
  c.adb = h('span', { class: 'adb-addr' });
  c.copy = ibtn('copy', t('复制 adb 地址'), copyAdb);
  c.adbList = h('div', { class: 'adb' }, c.adb, c.copy);
  c.primary = btn('btn btn-power', null, () => {
    const m = c.primary.dataset.mode;
    // the root cannot boot: 组件 at what keeps it from booting, instead of starting a job that fails
    if (m === 'blocked') panels.openComponents();
    else if (m === 'start') A.start(i);
    else if (m === 'stop') A.stop(i);
    else if (m === 'resume') A.resumeCreate(i);
  });
  c.view = btn('btn btn-ghost act-view', [icon('screen'), t('画面')], view);
  c.more = btn('icon-btn act-more', icon('more'), menu, {
    'aria-haspopup': 'menu', 'aria-expanded': 'false',
    onkeydown: (e) => { if (e.key === 'ArrowDown') { e.preventDefault(); menu(); } },
  });
  // list view only: the boot progress as a hairline along the row's bottom edge
  c.lfill = h('i');
  c.lbar = h('div', { class: 'bar card-lbar', 'aria-hidden': 'true' }, c.lfill);
  c.el = h('article', { class: 'card', 'aria-labelledby': `card-t-${i}` }, c.screen,
    h('div', { class: 'card-body' },
      h('div', { class: 'card-head' }, h('div', { class: 'card-titles' }, h('div', { class: 'card-tline' }, c.title, c.pmark, c.smark, c.kmark, c.hmark, c.adbTag), c.sub, c.lmsg), c.pill),
      h('div', { class: 'card-meta' }, h('div', { class: 'card-cfg' }, c.cfg, c.cfgFull), c.more),
      c.adbList),
    h('div', { class: 'card-actions' }, c.primary, c.view, h('span', { class: 'spacer' })),
    c.lbar);
  c.el.card = c;
  c.gone = () => { io.unobserve(c.el); dropShot(c); };
  io.observe(c.el);
  return c;
}

function updateCard(c, inst) {
  c.inst = inst;
  const v = viewState(inst);
  const live = inst.status === 'online';
  const name = label(inst);
  c.el.dataset.status = v.key;
  setText(c.title, name);
  // diagnostics mode: the list view writes it under the name; the card view has no such line and, while running, no
  // status label either, so it is a line on the name's hover text (and in the status name screen readers read)
  const diag = inst.diagnostics ? t('诊断模式') : '';
  // Two warnings are lines on the name's hover text, one line each, like 诊断模式: software rendering, and a data
  // disk that is nearly full or a host volume that is low (InstanceInfo.data_space, with its advice). The card has no
  // box for them; 实例设置 shows the renderer, 电脑检查 the graphics card and the disk.
  const ds = inst.data_space;
  const warnings = [inst.software_renderer && t('软件渲染：显卡驱动不可用，游戏会卡'),
    ds && ds.message && (ds.advice ? ds.message + comma() + ds.advice : ds.message)];
  c.title.title = [ownTitle(inst) && name, diag, ...warnings].filter(Boolean).join('\n');
  const headless = inst.running && inst.window === false && v.key !== 'creating';
  c.hmark.hidden = !headless;
  c.sub.hidden = !diag;
  setText(c.sub, diag);
  setText(c.cfg, cfgText(inst.config, inst.data_space));
  const cfgFull = cfgText(inst.config, inst.data_space, true);
  attr(c.cfg, 'title', cfgFull);
  setText(c.cfgFull, cfgFull);

  let [pt, tone] = PILL[v.key];
  // create's setup: our own job's progress, else what the process doing it (CLI, AUTO-MAS) left in the instance
  const cp = v.key === 'creating' ? (pct(v.job && v.job.progress) ?? (inst.status === 'creating' ? inst.creation_progress : null)) : null;
  if (cp != null) pt = t('新建中 {pct}%', { pct: Math.floor(cp) });
  if (v.key === 'error') pt = FAIL[v.failed.kind];
  setText(c.pillText, pt);
  // The card view shows no label (it is sr-only there, with its text for screen readers); the failure's reason is the
  // screen's hover text and the screen opens 问题反馈 at the task. The list view's label keeps both.
  const failure = failureOf(inst, v);
  c.failure = failure;
  const listed = getView() === 'list';
  const failTip = failure && (failure.advice ? failure.text + '\n' + failure.advice : failure.text);
  const linked = !!failure && listed;
  attr(c.pill, 'class', 'pill tone-' + tone + (linked ? ' pill-link' : ''));
  attr(c.pill, 'title', listed ? [failTip, diag].filter(Boolean).join('\n') || null : null);
  attr(c.pill, 'role', linked ? 'button' : diag ? 'img' : null);
  attr(c.pill, 'tabindex', linked ? '0' : null);
  attr(c.pill, 'aria-label', diag || linked ? [pt, diag, linked && t('查看详情')].filter(Boolean).join(' · ') : null);

  const address = inst.adb_address || null;
  c.adbTag.hidden = c.adbList.hidden = !address;
  setText(c.adb, address);
  attr(c.adbTag, 'title', address);
  const copyLabel = address && t('复制 ADB 地址 {adb_address}', { adb_address: address });
  attr(c.adbTag, 'aria-label', copyLabel);
  attr(c.copy, 'aria-label', copyLabel);
  attr(c.more, 'aria-label', t('更多操作：{name}', { name }));
  attr(c.view, 'aria-label', t('打开「{name}」的画面', { name }));
  const pm = markOf(inst);
  c.pmark.hidden = !pm;
  if (pm) {
    // only a problem takes a state colour; ok and info look like the other marks
    attr(c.pmark, 'class', 'pmark' + (pm.tone === 'warn' || pm.tone === 'err' ? ' tone-' + pm.tone : ''));
    c.pmark.title = t('按应用走代理：{text}', { text: pm.text });
    attr(c.pmark, 'aria-label', c.pmark.title);
  }
  c.smark.hidden = !inst.play_store;
  c.kmark.hidden = !inst.kernelsu;

  c.phTile.replaceChildren((v.key === 'offline' || v.key === 'error') ? icon('power') : c.phNum);

  // Android may leave the last frame visible for a while after the shutdown request. Once the card is in 关机中,
  // show the stable power placeholder instead of presenting that frame as current.
  if (!live || v.key === 'stopping') {
    dropShot(c);
    c.fail = 0;
    c.next = 0;
    c.hold = null;
  }
  const store = STORE_JOB[v.kind];
  const busy = v.key === 'starting' || v.key === 'stopping' || v.key === 'creating' || v.kind === 'import-game' || v.kind === 'install' || v.kind === 'disk-compact' || v.kind === 'clone' || !!store;
  c.el.classList.toggle('is-busy', busy);
  c.screen.classList.toggle('has-shot', live && v.key !== 'stopping' && !!c.url);
  c.screen.classList.toggle('busy', busy);
  setText(c.phText, v.key === 'error' ? t('开机失败') : v.key === 'createfail' ? t('新建失败') : live ? t('正在取画面…') : t('未开机'));
  if (busy) {
    const p = v.job && v.job.progress;
    const msg = (p && stripInst(p.message)) || (store ? store[1] : v.key === 'stopping' ? t('正在关机…') : v.key === 'creating' ? t('正在新建：后台开机做初始化…') : v.kind === 'import-game' ? t('正在导入游戏…') : v.kind === 'install' ? t('正在安装 APK…')
      : v.kind === 'disk-compact' ? t('正在整理磁盘…') : v.kind === 'clone' ? t('正在复制实例…') : t('正在开机…'));
    setText(c.progMsg, msg);
    setText(c.lmsg, msg);
    // the store's jobs report no percentage while they run (done 0 of 1000): an indeterminate bar, not a stuck 0%.
    // A start this page did not run (the CLI, AUTO-MAS): the bar that start published (boot_progress), as the boot screen shows it.
    const own = store ? null : cp ?? pct(p);
    const n = own ?? (v.key === 'starting' && inst.boot_progress > 0 ? Math.min(inst.boot_progress, 999) / 10 : null);
    for (const [bar, fill] of [[c.progBar, c.progFill], [c.lbar, c.lfill]]) {
      bar.classList.toggle('indet', n == null);
      fill.style.width = n == null ? '' : n.toFixed(1) + '%';
    }
  }
  attr(c.view, 'aria-disabled', !live);
  c.view.title = live ? t('实时画面，可以点按') : t('开机后才能看画面');

  const blocked = rootBlocked();
  const mode = store ? ['busy', store[0]] : v.key === 'starting' || v.key === 'creating' ? ['busy', pt] : v.key === 'createfail' ? ['resume', t('重试初始化')]
    : v.key === 'stopping' ? ['busy', t('关机中')] : inst.running ? ['stop', t('关机')]
    : blocked ? ['blocked', t('开机')] : ['start', t('开机')];
  // an instance that has never booted: the first start runs the initial setup (a line on the button's hover text)
  const first = (mode[0] === 'start' || mode[0] === 'blocked') && !inst.initialized && !inst.creation;
  const sig = mode.join() + (first ? '!' : '');
  if (sig !== c.psig) {
    c.psig = sig;
    const b = c.primary;
    b.replaceChildren(mode[0] === 'busy' ? h('span', { class: 'spin' }) : icon(mode[0] === 'resume' ? 'refresh' : 'power'), h('span', { text: mode[1] }));
    b.className = 'btn btn-power act-power ' + (mode[0] === 'start' ? 'btn-tonal' : 'btn-secondary');
    b.dataset.mode = mode[0];
    b.title = [mode[0] === 'blocked' && BLOCKED, first && FIRST_START].filter(Boolean).join('\n');
    attr(b, 'aria-busy', mode[0] === 'busy');
    attr(b, 'aria-disabled', mode[0] === 'busy' || mode[0] === 'blocked');
  }
  const screenInteractive = live || !!failure || mode[0] === 'start' || mode[0] === 'blocked' || mode[0] === 'resume';
  attr(c.screen, 'tabindex', screenInteractive ? '0' : null);
  attr(c.screen, 'aria-disabled', screenInteractive ? null : 'true');
  // a failed boot or create: the screen opens 问题反馈 at the task (the status for screen readers goes with it)
  attr(c.screen, 'aria-label', failure ? [pt, t('查看详情')].join(' · ') : live ? t('打开「{name}」的画面', { name }) : mode[0] === 'blocked' ? t('打开组件') : mode[0] === 'start' ? t('开机') : mode[0] === 'resume' ? t('重试初始化') : null);
  // the card view hides the power button: what its hover text says (why a start is not possible, the first start's setup) is the screen's
  c.screen.title = failure ? failTip : mode[0] === 'start' || mode[0] === 'blocked' ? [mode[0] === 'blocked' && BLOCKED, first && FIRST_START].filter(Boolean).join('\n') || null : null;
  if (live && v.key !== 'stopping' && !c.url) tick();
}

// What the 开机失败 / 新建失败 screen says and opens: the reason and the advice (its hover text), and where 问题反馈
// lands in 最近任务和消息: job, the task's row; inst, for a 新建失败 with no 新建 / 重试初始化 task of this manager
// behind it (created from the command line), the instance's own row on top of the list. Nothing else is shown on the
// card about it.
function failureOf(inst, v) {
  if (v.key === 'createfail') {
    // the newest 新建 / 重试初始化 task of this instance, failed or canceled: 问题反馈 lists the instance as that task
    const job = jobsSorted().find((j) => j.index === inst.index && (j.kind === 'create' || j.kind === 'resume'));
    return { text: t('新建失败：{reason}', { reason: inst.creation_error || t('初始化没做完') }),
      advice: inst.creation_log ? t('点「重试初始化」再做一次，或在「更多」里删除这台实例；日志 {log}', { log: inst.creation_log })
        : t('点「重试初始化」再做一次，或在「更多」里删除这台实例'),
      job: job ? job.id : null, inst: job ? null : inst.index };
  }
  if (v.key !== 'error') return null;
  const e = v.failed.error || {};
  return { text: (FAIL[v.failed.kind] || t('失败')) + colon() + (e.message || t('原因未知')), advice: e.advice || '', job: v.failed.id };
}
function menuItems(c) {
  const inst = c.inst;
  const i = c.i;
  const v = viewState(inst);
  const busy = v.key === 'starting' || v.key === 'stopping' || v.key === 'creating';
  const running = inst.running || v.key === 'starting';
  const fresh = v.key === 'creating' || v.key === 'createfail'; // create's setup is not done
  // 关机中 only because the guest stopped answering and nobody is stopping it (InstanceInfo.closing_itself): a window
  // closed, Android powered off, or an emulator that hangs and is no longer ended for it, for as long as it hangs
  // (ModAVD/ModAVD#352). 强制关机 stays open then; a stop that we, the command line or another process run keeps it
  // grey. A job of this page other than a start would only get busy back, so it keeps it grey too.
  const selfClosing = v.key === 'stopping' && inst.closing_itself === true && (!v.kind || v.kind === 'start');
  // no 带窗口开机 (开机 is with the window), no 重启 and no 显示 / 隐藏窗口: the manager never switches how an instance runs
  return [
    v.key === 'starting' && { label: t('关机'), icon: 'power', run: () => A.stop(i) },
    // the card view has no power button (the list view does): the screen starts, and shutting down is here
    view !== 'list' && v.key === 'online' && { label: t('关机'), icon: 'power', run: () => A.stop(i) },
    // the screen of a failed boot opens 问题反馈, so the retry is here
    view !== 'list' && v.key === 'error' && { label: t('开机'), icon: 'power', run: () => (rootBlocked() ? panels.openComponents() : A.start(i)) },
    view !== 'list' && v.key === 'createfail' && { label: t('重试初始化'), icon: 'refresh', run: () => A.resumeCreate(i) },
    // create's setup: our own create job is cancelled, one of another process (CLI, AUTO-MAS) is ended by a normal
    // stop with explicit cancellation; either way it shuts down normally and reads create_failed (resumable)
    v.key === 'creating' ? { label: t('取消新建'), icon: 'x', run: () => (v.job && v.job.kind === 'create' ? A.cancelJob(v.job.id) : A.cancelCreate(i)) }
      : { label: t('强制关机'), icon: 'bolt', disabled: !running || (v.key === 'stopping' && !selfClosing), run: () => A.stop(i, true),
        hint: t('除非卡死，不建议用'),
        title: t('直接结束模拟器，不等安卓关机。最后一次同步后写入的数据可能丢失，下次开机可能会额外检查磁盘。') },
    { sep: true },
    !!(S.list && S.list.game_import_supported) && { label: t('从模拟器导入游戏…'), icon: 'download', disabled: inst.status !== 'online' || !!v.kind, run: async () => (await import('./game-import.js')).openGameImport(i) },
    { label: t('安装 APK…'), icon: 'download', disabled: inst.status !== 'online' || v.kind === 'install', run: () => pickApk(i) },
    ...storeItems(inst, i, fresh || busy || !!v.kind),
    ...ksuItems(inst, i, fresh || busy || !!v.kind),
    glesItem(inst, i, fresh || busy || !!v.kind),
    // 整理 rewrites the data disk file, so the instance must be off.
    { label: t('整理磁盘'), icon: 'disk', disabled: inst.status !== 'offline' || !!v.kind, hint: inst.status !== 'offline' ? t('关机后可用') : '', run: () => A.diskCompact(i) },
    // 复制 copies the whole instance (data disk included), so it must be off too
    { label: t('复制实例'), icon: 'copy', disabled: inst.status !== 'offline' || fresh || !!v.kind, hint: inst.status !== 'offline' ? t('关机后可用') : '', run: () => A.clone(i) },
    { label: t('查看日志'), icon: 'file', run: () => openLogs(i) },
    { label: t('打开目录'), icon: 'folder', run: () => A.openFolder('instance', i) },
    { sep: true },
    { label: t('设置…'), icon: 'gear', disabled: fresh, run: () => openSettings(i) },
    S.list?.keymap_supported && { label: t('按键映射…'), icon: 'window', disabled: fresh || !!v.kind, run: async () => (await import('./keymap.js')).openKeymap(i) },
    { label: t('按应用走代理…'), icon: 'cat', disabled: fresh, run: () => openProxy(i) },
    { label: t('删除…'), icon: 'trash', danger: true, disabled: running || busy, hint: running || busy ? t('先关机') : '', run: () => openDelete(i) },
  ];
}

// The Google Play Store's items (InstanceInfo.play_store, play_store_partial). 补全 and 移除 boot the instance cold once
// (playstore.js asks first); the store lives in the execution bridge's writable system overlay, so an instance without
// the bridge cannot get it. With the store: 移除 and 复制 GSF ID (the running guest's, to register it); after an
// install that failed half way (partial): 补全 to finish it and 移除 to take it out. held: setup not done, a boot or
// stop, or a job on the instance.
function storeItems(inst, i, held) {
  const add = { label: t('补全 Google Play 商店…'), icon: 'plus', disabled: held || inst.bridge === 'off',
    hint: inst.bridge === 'off' ? t('要执行桥') : '', run: () => openPlayStore(i, 'install') };
  const remove = { label: t('移除 Google Play 商店…'), icon: 'x', disabled: held, run: () => openPlayStore(i, 'uninstall') };
  if (inst.play_store) {
    const online = inst.status === 'online';
    return [remove, { label: t('复制 GSF ID'), icon: 'copy', disabled: held || !online, hint: online ? '' : t('开机后可用'), run: () => openGSFID(i) }];
  }
  return inst.play_store_partial ? [add, remove] : [add];
}

// KernelSU (实验): 启用 only where the root offers it (ksuOffered: its files are there, or the official module can be
// downloaded). An instance that has KernelSU, even partly, keeps 移除 (the way back to the stock boot) whatever the root.
function ksuItems(inst, i, held) {
  const remove = { label: t('移除 KernelSU…'), icon: 'x', disabled: held, run: () => openKernelSU(i, 'uninstall') };
  if (inst.kernelsu) {
    return [{ label: t('导入 KernelSU 模块…'), icon: 'download', disabled: held, run: () => openKernelSUModules(i) }, remove];
  }
  const enable = ksuOffered() ? [{ label: t('启用 KernelSU（实验）…'), icon: 'plus', disabled: held, run: () => openKernelSU(i, 'install') }] : [];
  return inst.kernelsu_partial ? [...enable, remove] : enable;
}

// 报告 GLES 3.2（实验）: InstanceInfo.gles32. Boots the instance cold once (gles32.js asks first); the line lives in the
// execution bridge's writable system overlay, so without the bridge it cannot be turned on. Turning it off stays
// possible whatever the bridge says. held: as for the store's items.
function glesItem(inst, i, held) {
  const on = !!inst.gles32;
  const noBridge = !on && inst.bridge === 'off';
  return { label: on ? t('关闭报告 GLES 3.2（实验）…') : t('开启报告 GLES 3.2（实验）…'), icon: on ? 'x' : 'plus', disabled: held || noBridge,
    hint: noBridge ? t('要执行桥') : t('只改报的版本，渲染仍是 3.1'), title: GLES32_NOTE, run: () => openGLES32(i, on ? 'off' : 'on') };
}

// ---- thumbnails: only while the card view is on screen, the card is in view and no dialog covers the grid (the first
// frame too). Visible cards refresh about every second with focus and every 2.5 s without it.
// Each interval counts from when the last frame arrived. A
// failing card backs off up to 30 s and a 409 (not booted after all) waits for the next instances event.
const SHOT_EVERY = 1000;
const SHOT_EVERY_UNFOCUSED = 2500;
// A shutting-down card is still 'online' but shows no frame: the backend keeps answering until the guest is gone.
const shotAllowed = (c) => !!c.inst && c.inst.status === 'online' && viewState(c.inst).key !== 'stopping';

function tick() {
  if (view !== 'card') return;
  if (document.visibilityState !== 'visible' || document.querySelector('dialog[open]')) return;
  const focused = document.hasFocus();
  const live = S.info?.live_screenshots !== false;
  if (!live && !focused) return;
  const now = Date.now();
  for (const c of cards.values()) {
    if (!shotAllowed(c) || c.inflight || !c.visible) continue;
    if (c.hold && c.hold === S.list) continue;
    let due = c.next;
    if (!focused && !c.fail) due = Math.max(c.next, c.last + SHOT_EVERY_UNFOCUSED);
    if (now >= due) shoot(c);
  }
}

async function shoot(c) {
  c.inflight = true;
  c.hold = null;
  let url = null;
  let ok = false;
  try {
    const res = await fetch(`/api/instances/${c.i}/screenshot`, { credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(8000) });
    if (res.status === 409) {
      c.hold = S.list;
      dropShot(c);
      ok = true;
      return;
    }
    if (!res.ok) return;
    url = URL.createObjectURL(await res.blob());
    // decode off screen first: the swap never shows a blank frame, and a broken image counts as a failure
    const im = new Image();
    im.src = url;
    await im.decode();
    ok = true;
    if (!shotAllowed(c) || !c.el.isConnected) return;
    const old = c.url;
    c.img.classList.toggle('portrait', im.naturalHeight > im.naturalWidth);
    c.img.src = c.url = url;
    url = null;
    if (old) URL.revokeObjectURL(old);
    c.screen.classList.add('has-shot');
  } catch {
    // timeout, network or decode error: back off below
  } finally {
    if (url) URL.revokeObjectURL(url);
    c.inflight = false;
    if (ok) {
      c.fail = 0;
      c.last = Date.now();
      c.next = c.last + (S.info?.live_screenshots === false ? 5000 : SHOT_EVERY);
    } else {
      dropShot(c);
      c.fail++;
      c.next = Date.now() + Math.min(30000, 2000 * 2 ** c.fail);
    }
  }
}

function dropShot(c) {
  if (!c.url) return;
  URL.revokeObjectURL(c.url);
  c.url = null;
  c.img.removeAttribute('src');
  c.img.classList.remove('portrait');
  c.screen.classList.remove('has-shot');
}
