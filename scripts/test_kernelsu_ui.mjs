// Run: node --experimental-vm-modules --test scripts/test_kernelsu_ui.mjs
// KernelSU (实验) in the manager's page (ModAVD/ModAVD#124): the page offers it only where the root does (GET
// /api/components kernelsu: ready, or download_available), an instance that has it keeps 移除, and the question
// before 启用 and the block under 组件 say what it risks and the way back. Runs the page's own modules, stubbing only
// their browser / HTTP neighbours (the same small DOM as test_playstore_ui.mjs).
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

const base = new URL('../internal/ui/web/js/', import.meta.url);
const noop = () => {};

class Element {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.childNodes = [];
    this.attrs = new Map();
    this.events = new Map();
    this.dataset = {};
    this.style = {};
    this.checked = false;
    this.disabled = false;
    this.hidden = false;
    this.value = '';
    this.className = '';
    this.title = '';
    this.classList = {
      toggle: (name, on) => {
        const names = new Set(this.className.split(' ').filter(Boolean));
        if (on) names.add(name); else names.delete(name);
        this.className = [...names].join(' ');
      },
      add: name => this.classList.toggle(name, true),
      remove: name => this.classList.toggle(name, false),
      contains: name => this.className.split(' ').includes(name),
    };
  }
  append(...kids) {
    for (const kid of kids.flat(Infinity)) if (kid != null && kid !== false && kid !== '') this.childNodes.push(kid);
  }
  replaceChildren(...kids) { this.childNodes = []; this.append(...kids); }
  get firstChild() { return this.childNodes[0] || null; }
  get textContent() { return this.childNodes.map(x => x instanceof Element ? x.textContent : String(x)).join(''); }
  set textContent(text) { this.childNodes = [String(text)]; }
  setAttribute(key, value) {
    this.attrs.set(key, String(value));
    if (['id', 'name', 'type', 'class'].includes(key)) this[key === 'class' ? 'className' : key] = String(value);
  }
  getAttribute(key) { return this.attrs.get(key) ?? null; }
  hasAttribute(key) { return this.attrs.has(key); }
  removeAttribute(key) { this.attrs.delete(key); }
  addEventListener(type, fn) { this.events.set(type, [...(this.events.get(type) || []), fn]); }
  dispatch(type) { return Promise.all((this.events.get(type) || []).map(fn => fn())); }
  closest() { return null; }
  focus() { this.focused = true; }
  scrollIntoView() {}
  click() { this.clicked = (this.clicked || 0) + 1; }
}
const all = root => root.childNodes.flatMap(x => x instanceof Element ? [x, ...all(x)] : []);

function h(tag, props, ...kids) {
  const el = new Element(tag);
  for (const [key, value] of Object.entries(props || {})) {
    if (key === 'checked') el.checked = !!value;
    else if (value == null || value === false) continue;
    else if (key === 'text') el.textContent = value;
    else if (key === 'value') el.value = value;
    else if (key === 'hidden') el.hidden = value;
    else if (key.startsWith('on') && typeof value === 'function') el.addEventListener(key.slice(2), value);
    else el.setAttribute(key, value === true ? '' : value);
  }
  el.append(...kids);
  return el;
}
const dom = {
  h, icon: () => h('svg'), btn: (cls, kids, fn, more) => h('button', { class: cls, onclick: fn, ...more }, kids),
  ibtn: (ic, text, fn) => h('button', { onclick: fn, 'aria-label': text }), keyed: noop, add: noop, hydrateIcons: noop,
  attr: (el, key, value) => value == null || value === false ? el.removeAttribute(key) : el.setAttribute(key, value),
  setText: (el, text) => { el.textContent = text == null ? '' : text; },
  showError: (el, e) => { el.textContent = e.message + (e.advice ? ' / ' + e.advice : ''); el.hidden = false; },
};
const dialogs = r => ({
  openDialog: o => {
    const ctl = { options: o, onClose: [], closed: false, isTop() { return !this.closed; }, close() { if (!this.closed) { this.closed = true; for (const fn of this.onClose) fn(); } } };
    r.dialogs.push(ctl);
    return ctl;
  },
  toast: t => r.toasts.push(t), toastError: e => r.errors.push(e), copyText: noop, openMenu: noop,
});
const FORMAT = ['label', 'ownTitle', 'defaultName', 'uptime', 'stripInst', 'pct', 'cfgText', 'quoted', 'dur', 'diskCompactText', 'playStoreText', 'gles32Text', 'ksuText', 'clock', 'parseTime', 'stopMethod', 'fmtBytes'];

// load(entry, stubs): the page module entry with every module named in stubs replaced (the others are the real ones).
async function load(entry, stubs, context = {}) {
  const ctx = vm.createContext({ requestAnimationFrame: fn => setImmediate(fn), setTimeout, clearTimeout, FormData, File, URLSearchParams, console,
    matchMedia: () => ({ matches: true }), ...context });
  const cache = new Map();
  const sources = new Map();
  async function get(name) {
    if (cache.has(name)) return cache.get(name);
    const values = stubs[name];
    const extra = name === 'cards.js' ? '\nexport { menuItems, makeCard, updateCard };' : '';
    let text = '';
    if (!values) {
      if (!sources.has(name)) sources.set(name, readFile(new URL(name, base), 'utf8'));
      text = await sources.get(name);
      if (cache.has(name)) return cache.get(name);
    }
    const mod = values
      ? new vm.SyntheticModule(Object.keys(values), function() {
        for (const [k, v] of Object.entries(values)) this.setExport(k, v);
      }, { context: ctx })
      : new vm.SourceTextModule(text + extra, { context: ctx });
    cache.set(name, mod);
    await mod.link(specifier => get(specifier.replace(/^\.\//, '')));
    return mod;
  }
  const mod = await get(entry);
  await mod.evaluate();
  const ns = name => cache.get(name)?.namespace;
  return { mod: mod.namespace, ns, S: ns('store.js')?.S };
}

// The kernelsu object of GET /api/components: the official module not published (no download), the files imported
// from the command line (ready), the official module published (download_available).
const KSU = {
  none: { install_supported: true, ready: false, download_available: false, kernel_version: '6.1.23', version: '', files: [] },
  ready: { install_supported: true, ready: true, download_available: false, kernel_version: '6.1.23', version: '3.3.1', files: [] },
  download: { install_supported: true, ready: false, download_available: true, kernel_version: '6.1.23', version: '', files: [] },
  mac: { install_supported: false, ready: false, download_available: false, kernel_version: '', version: '', files: [] },
};
const components = ksu => (ksu === undefined ? null : { root: 'X', components: [], play_store: null, kernelsu: ksu });

// ---- the instance menu (cards.js)

async function menuFor(ksu, inst = {}, context = {}) {
  const calls = [];
  const m = await load('cards.js', {
    'api.js': { api: {} },
    'dom.js': dom,
    'format.js': Object.fromEntries(FORMAT.map(k => [k, noop])),
    'ui.js': { toast: noop, toastError: noop, copyText: noop, openMenu: noop },
    'forms.js': { openSettings: noop, openDelete: noop },
    'proxy.js': { openProxy: noop, markOf: noop },
    'viewer.js': { openViewer: noop, openLogs: noop },
    'panels.js': { openActivity: noop, runCheck: noop },
    'playstore.js': { openPlayStore: noop, openGSFID: noop },
    'kernelsu.js': { openKernelSU: (i, action) => calls.push([i, action]), openKernelSUModules: i => calls.push([i, 'modules']) },
    'gles32.js': { openGLES32: noop, GLES32_NOTE: '' },
  }, context);
  m.S.list = { game_import_supported: true, instances: [] };
  m.S.components = components(ksu);
  const items = m.mod.menuItems({ i: 3, inst: { index: 3, status: 'offline', running: false, initialized: true, bridge: 'installed', ...inst } }).filter(Boolean);
  // spread: an array of this realm (the page's arrays compare unequal to ours)
  return { calls, cards: m.mod, ksu: [...items.filter(x => /KernelSU/.test(x.label || '')).map(x => x.label)] };
}

test('the card marks a configured KernelSU instance and hides the mark after removal', async () => {
  const { cards } = await menuFor(KSU.ready, {}, {
    IntersectionObserver: class { observe() {} },
    setInterval: noop,
    addEventListener: noop,
    document: { getElementById: () => new Element('input'), addEventListener: noop },
  });
  cards.initGrid(new Element('div'));
  const card = cards.makeCard(3);
  const inst = { index: 3, status: 'offline', initialized: true };
  cards.updateCard(card, { ...inst, kernelsu: true });
  const mark = all(card.el).find(el => el.className === 'kmark');
  assert.equal(mark.hidden, false);
  // a single-glyph block (see the rule in cards.js): the letter K, the name only in title and aria-label
  assert.equal(mark.textContent, 'K');
  assert.equal(mark.getAttribute('title'), '已配置 KernelSU');
  assert.equal(mark.getAttribute('aria-label'), '已配置 KernelSU');

  cards.updateCard(card, { ...inst, kernelsu_partial: true });
  assert.equal(mark.hidden, true);
  cards.updateCard(card, inst);
  assert.equal(mark.hidden, true);
});

test('without the official module or imported files, no instance menu offers KernelSU', async () => {
  for (const state of [undefined, 'none', 'mac']) {
    const { ksu } = await menuFor(state && KSU[state]);
    assert.deepEqual(ksu, [], String(state));
  }
});

test('with the files imported, or the official module downloadable, the menu offers 启用 KernelSU', async () => {
  for (const state of ['ready', 'download']) {
    const m = await menuFor(KSU[state]);
    assert.deepEqual(m.ksu, ['启用 KernelSU（实验）…'], state);
  }
});

test('an instance that has KernelSU keeps its items, 移除 above all, whatever the root offers', async () => {
  const on = await menuFor(KSU.none, { kernelsu: true });
  assert.deepEqual(on.ksu, ['导入 KernelSU 模块…', '移除 KernelSU…']);
  const partial = await menuFor(KSU.none, { kernelsu_partial: true });
  assert.deepEqual(partial.ksu, ['移除 KernelSU…']);
  const offered = await menuFor(KSU.ready, { kernelsu_partial: true });
  assert.deepEqual(offered.ksu, ['启用 KernelSU（实验）…', '移除 KernelSU…']);
});

// ---- panels.js: the KernelSU block under 组件 and the instance shortcut to it

async function componentsAt(ksu, target) {
  const r = { dialogs: [], toasts: [], errors: [] };
  const block = { el: h('section'), download: h('button'), own: h('button') };
  const m = await load('panels.js', {
    'dom.js': dom,
    'api.js': { api: { get: async () => ({}), post: async () => ({}) } },
    'ui.js': dialogs(r),
    'diagnostics.js': {
      openComponentFetch: noop, activeJob: () => null, latestJob: () => null, progressText: () => '',
      createExportPanel: () => ({ body: h('div'), dispose: noop }),
      loadDiagnostics: async () => {}, storeBox: () => ({ el: h('section') }), fillStoreBox: noop,
      ksuBox: () => block, fillKSUBox: noop,
    },
    'format.js': Object.fromEntries([...FORMAT, 'KIND', 'KIND_ICON', 'STATE', 'STATE_TONE'].map(k => [k, k.toUpperCase() === k ? {} : noop])),
    'actions.js': { openFolder: noop, cancelJob: noop },
  });
  m.S.components = components(ksu);
  m.S.check = { ready: true, components: [], items: [] };
  m.mod.openComponents(target);
  return block;
}

test('组件 shows and focuses the KernelSU block only where the root offers it', async () => {
  for (const [state, shown] of [['none', false], ['mac', false], ['ready', true], ['download', true]]) {
    const block = await componentsAt(KSU[state], 'ksu');
    assert.equal(block.el.hidden, !shown, state);
    assert.equal(!!block.download.focused, shown, state);
  }
});
// ---- the block itself (diagnostics.js)

async function ksuBlock(ksu) {
  const r = { dialogs: [], toasts: [], errors: [], posts: [] };
  const m = await load('diagnostics.js', {
    'dom.js': dom,
    'api.js': { api: { get: async () => components(ksu), post: async path => { r.posts.push(path); return { id: 'j1', kind: 'ksu-import', index: -1, state: 'running' }; } } },
    'ui.js': dialogs(r),
    'panels.js': {},
    'actions.js': { onJob: noop, notifyJob: noop, cancelJob: noop, importAdvice: e => e.advice || '' },
  });
  m.S.components = components(ksu);
  return { ...r, b: m.mod.ksuBox(), D: m.mod, S: m.S };
}

test('KernelSU component status shows the acquisition source and the LKM verification independently', async () => {
  const official = await ksuBlock({ ...KSU.ready, source: 'download', lkm_verification: 'official' });
  assert.match(official.b.state.textContent, /正式发布的校验值/);
  assert.match(official.b.state.textContent, /通过下载取得/);

  const local = await ksuBlock({ ...KSU.ready, source: 'import', lkm_verification: 'trusted' });
  assert.match(local.b.state.textContent, /仅按本地记录的校验值/);
  assert.match(local.b.state.textContent, /通过导入取得/);
  assert.doesNotMatch(local.b.state.textContent, /正式发布的校验值/);

  const legacy = await ksuBlock({ ...KSU.ready, source: '', lkm_verification: 'official' });
  assert.match(legacy.b.state.textContent, /内核模块来源未知/);
  assert.match(legacy.b.state.textContent, /正式发布的校验值/);
});

test('the block says what enabling risks and the way back, and names no module', async () => {
  const { b, D } = await ksuBlock(KSU.download);
  const text = b.el.textContent;
  assert.match(text, /游戏和应用可能检测到 root/);
  assert.match(text, /拒绝运行或处罚账号/);
  assert.match(text, /以 root 运行/);
  assert.match(text, /「移除 KernelSU…」/);
  assert.match(text, /modavd ksu <编号> uninstall/);
  assert.doesNotMatch(text, /ReZygisk|LSPosed|Zygisk|Vector/);
  assert.ok(text.includes(D.KSU_RISK));
});

test('the shutdown issue fixed in 0.44.1 (ModAVD/ModAVD#309) is no longer said', async () => {
  const { b } = await ksuBlock(KSU.download);
  const text = b.el.textContent;
  assert.doesNotMatch(text, /每次关机会多等几秒|磁盘检查|ModAVD\/ModAVD#309/);
  assert.ok(!all(b.el).some(x => x.tagName === 'A' && /issues\/309$/.test(x.getAttribute('href') || '')));
});

// ModAVD/ModAVD#381: the block is one row of 可选组件 that unfolds (the fold of fold.js); folded, only its name and its
// pill; unfolded, the missing files, what it needs, the risks, the buttons and the file list. No fold inside the fold
// (the former 详情 is this one).
test('the block is one folding row: its name and pill, everything else inside, no 详情 within', async () => {
  const files = [
    { name: 'kernelsu.ko', present: true, download_url: 'https://example/kernelsu.ko' },
    { name: 'ksud', present: false, download_url: 'https://example/ksud' },
    { name: 'KernelSU.apk', present: false },
  ];
  const { b } = await ksuBlock({ ...KSU.download, files });
  assert.equal(b.el.tagName, 'DETAILS');
  assert.match(b.el.className, /\bfold\b/);
  assert.equal(b.el.hasAttribute('open'), false, 'folded to start with');
  const sum = b.el.childNodes[0];
  assert.equal(sum, b.sum);
  assert.equal(sum.tagName, 'SUMMARY');
  assert.match(sum.className, /\bfold-head\b/);
  assert.equal(sum.textContent, 'KernelSU 组件（实验）没有');
  assert.ok(sum.childNodes.includes(b.pill), 'the pill in the row');
  // the chevron last, at the row's right end
  assert.equal(String(sum.childNodes.at(-1).tagName).toLowerCase(), 'svg');
  assert.equal(all(b.el).filter(x => x.tagName === 'DETAILS').length, 0, 'no fold inside');
  const inside = b.el.childNodes.slice(1);
  for (const part of [b.missing, b.note, b.risk, b.links, b.choose]) assert.ok(inside.some(x => x === part || all(x).includes(part)));
  // the missing ones named, the present one not
  assert.equal(b.missing.hidden, false);
  assert.match(b.missing.textContent, /ksud/);
  assert.match(b.missing.textContent, /KernelSU\.apk/);
  assert.doesNotMatch(b.missing.textContent, /kernelsu\.ko/);
  // no 可选 tag: the block is under 可选组件 already
  assert.ok(!all(b.el).some(x => x.className === 'tag'));

  const ready = await ksuBlock({ ...KSU.ready, files: files.map(f => ({ ...f, present: true })) });
  assert.equal(ready.b.missing.hidden, true);
});

test('its buttons are the store block\'s: 下载… then 使用我自己的文件…, styled and disabled the same way', async () => {
  const { b } = await ksuBlock(KSU.download);
  const kids = b.choose.childNodes;
  assert.deepEqual([kids[0], kids[1]], [b.download, b.own]);
  assert.equal(b.download.textContent, '下载…');
  assert.equal(b.own.textContent, '使用我自己的文件…');
  assert.match(b.download.className, /\bbtn-secondary\b/);
  assert.match(b.own.className, /\bbtn-ghost\b/);
  assert.equal(b.download.getAttribute('aria-disabled'), null);
  assert.equal(b.own.getAttribute('aria-disabled'), null);
  assert.equal(b.choose.hidden, false);

  const ready = await ksuBlock(KSU.ready);
  assert.equal(ready.b.choose.hidden, true, 'nothing to get once ready, like the store');
});

test('the block says the known performance issue and links it', async () => {
  const { b } = await ksuBlock(KSU.download);
  const text = b.el.textContent;
  assert.match(text, /系统调用会变慢/);
  assert.match(text, /性能会比不启用时低一些/);
  assert.match(text, /ModAVD\/ModAVD#311/);
  assert.doesNotMatch(text, /\{issue\}|%/); // no placeholder left, no figure
  const link = all(b.el).find(x => x.tagName === 'A' && x.getAttribute('href') === 'https://github.com/ModAVD/ModAVD/issues/311');
  assert.ok(link, 'a link to the issue');
  assert.equal(link.textContent, 'ModAVD/ModAVD#311');
  assert.equal(link.getAttribute('target'), '_blank');
  assert.equal(link.getAttribute('rel'), 'noopener noreferrer');
  // on its own line after the risks
  const span = all(b.el).find(x => x.childNodes.includes(link));
  const kids = [...span.childNodes];
  const iRisk = kids.findIndex(x => typeof x === 'string' && x.includes('游戏和应用可能检测到 root'));
  const i311 = kids.indexOf(link);
  assert.ok(iRisk >= 0 && i311 > iRisk, 'performance issue after the risks');
  assert.ok(kids.slice(iRisk + 1, i311).some(x => x.tagName === 'BR'), 'on its own line');
});

test('下载… can be clicked only when the official module can be downloaded', async () => {
  const off = await ksuBlock(KSU.none);
  assert.equal(off.b.download.getAttribute('aria-disabled'), 'true');
  assert.equal(off.b.download.title, '正式模块尚未发布');
  await off.b.download.dispatch('click');
  assert.deepEqual(off.posts, []);
  const on = await ksuBlock(KSU.download);
  assert.equal(on.b.download.getAttribute('aria-disabled'), null);
  await on.b.download.dispatch('click');
  assert.deepEqual(on.posts, ['/api/components/fetch-ksu']);
});

test('while components are being fetched, both buttons wait', async () => {
  const { b, D, S } = await ksuBlock(KSU.download);
  S.jobs.set('j9', { id: 'j9', kind: 'components', index: -1, state: 'running' });
  D.fillKSUBox(b);
  assert.equal(b.download.getAttribute('aria-disabled'), 'true');
  assert.equal(b.own.getAttribute('aria-disabled'), 'true');
  await b.own.dispatch('click');
  assert.equal(b.input.clicked, undefined);
});

// ---- the question before 启用 (kernelsu.js)

async function kernelsu(ksu) {
  const r = { dialogs: [], toasts: [], errors: [], targets: [], posts: [] };
  let S;
  const m = await load('kernelsu.js', {
    'dom.js': dom,
    'api.js': { api: { get: async () => ({ modules: [] }) } },
    'ui.js': dialogs(r),
    'format.js': { quoted: (inst, i) => `「实例 ${i}」` },
    'diagnostics.js': { loadDiagnostics: async () => { S.components = components(ksu); }, ksuRiskNote: () => h('div', { text: '风险说明（替身）' }) },
    'panels.js': { openComponents: target => r.targets.push(target) },
    'actions.js': { ksuInstall: (i, onErr) => r.posts.push(['install', i, onErr]), ksuUninstall: (i, purge) => r.posts.push(['uninstall', i, purge]) },
  });
  S = m.S;
  S.list = { instances: [{ index: 3, name: 'mas_3', title: 'mas_3', status: 'offline', running: false }] };
  return { ...r, open: m.mod.openKernelSU };
}

test('启用 asks with the risks and the way back; 移除 does not repeat them', async () => {
  const k = await kernelsu(KSU.ready);
  await k.open(3, 'install');
  assert.equal(k.dialogs.length, 1);
  const body = k.dialogs[0].options.body.textContent;
  assert.match(body, /风险说明（替身）/);
  assert.match(body, /实验功能/);
  assert.equal(k.dialogs[0].options.focus, '.dlg-foot .btn-ghost'); // not the issue link in the warning
  k.dialogs[0].options.onSubmit();
  assert.equal(k.posts[0][0], 'install');
  await k.open(3, 'uninstall');
  assert.doesNotMatch(k.dialogs[1].options.body.textContent, /风险说明/);
});

test('启用 without the files leads to the block, which may download them', async () => {
  const k = await kernelsu(KSU.download);
  await k.open(3, 'install');
  assert.equal(k.dialogs.length, 0);
  assert.equal(k.posts.length, 0);
  assert.deepEqual(k.targets, ['ksu']);
  assert.match(k.toasts[0].text, /下载或导入/);
});

// ---- panels.js: 组件 opened from a refused 开机 lands on the check item that did not pass (ModAVD/ModAVD#368)

test('组件 opens at the first blocking item when the root cannot boot, unfolding nothing else', async () => {
  const r = { dialogs: [], toasts: [], errors: [] };
  const keyed = (parent, map, items, key, create, fill) => {
    for (const it of items) {
      if (!map.has(key(it))) map.set(key(it), create(it));
      fill(map.get(key(it)), it);
    }
    parent.replaceChildren(...items.map(it => map.get(key(it)).el));
  };
  const m = await load('panels.js', {
    'dom.js': { ...dom, keyed },
    'api.js': { api: { get: async () => ({}), post: async () => ({}) } },
    'ui.js': dialogs(r),
    'diagnostics.js': { openComponentFetch: noop, activeJob: () => null, latestJob: () => null, progressText: () => '',
      createExportPanel: () => ({ body: h('div'), dispose: noop }), loadDiagnostics: async () => {},
      storeBox: () => ({ el: h('section') }), fillStoreBox: noop, ksuBox: () => ({ el: h('section') }), fillKSUBox: noop },
    'format.js': Object.fromEntries([...FORMAT, 'KIND', 'KIND_ICON', 'STATE', 'STATE_TONE'].map(k => [k, k.toUpperCase() === k ? {} : noop])),
    'actions.js': { openFolder: noop, cancelJob: noop },
  });
  m.S.check = { ready: false, components: [], items: [
    { id: 'gpu', title: 'GPU', ok: true, blocking: true, reason: 'ok' },
    { id: 'accel', title: 'Accel', ok: false, blocking: true, reason: 'no hypervisor', advice: 'turn it on' },
  ] };
  m.mod.openComponents();
  const body = r.dialogs[0].options.body;
  assert.equal(r.dialogs[0].options.title, '组件');
  const focused = all(body).filter(x => x.focused);
  assert.equal(focused.length, 1);
  assert.equal(focused[0].tagName, 'LI');
  assert.match(focused[0].textContent, /Accel/);
  const passed = all(body).find(x => x.tagName === 'DETAILS' && /passed/.test(x.className));
  assert.notEqual(passed.open, true, 'the passed items stay folded');

  // a target among the passed ones: their fold unfolds, and the row is focused
  m.mod.openComponents('gpu');
  assert.equal(passed.open, true);
  const gpu = all(body).filter(x => x.focused && /GPU/.test(x.textContent) && x.tagName === 'LI');
  assert.equal(gpu.length, 1);
});

test('KernelSU opened from an instance unfolds its row before focusing its button', async () => {
  const block = await componentsAt(KSU.download, 'ksu');
  assert.equal(block.el.open, true);
  assert.equal(block.download.focused, true);
});