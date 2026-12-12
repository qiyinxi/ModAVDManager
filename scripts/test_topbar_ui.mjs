// Run: node --experimental-vm-modules --test scripts/test_topbar_ui.mjs
// The top bar's three entries (ModAVD/ModAVD#381, changed by the maintainer on 12-02): 组件 (电脑检查 and the required
// components above, the optional ones below), 问题反馈 (导出日志, 最近任务和消息) and 设置 (更新, 通用). No banner on
// the main page while the root cannot boot: the 组件 chip turns red and glows instead, and a refused 开机 opens 组件.
// Runs the page's own modules, stubbing only their browser / HTTP neighbours (the small DOM of test_kernelsu_ui.mjs).
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

const web = new URL('../internal/ui/web/', import.meta.url);
const base = new URL('js/', web);
const noop = () => {};
const turns = async (n = 6) => { for (let k = 0; k < n; k++) await new Promise(resolve => setImmediate(resolve)); };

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
  get firstElementChild() { return this.childNodes.find(x => x instanceof Element) || null; }
  get childElementCount() { return this.childNodes.filter(x => x instanceof Element).length; }
  get textContent() { return this.childNodes.map(x => x instanceof Element ? x.textContent : String(x)).join(''); }
  set textContent(text) { this.childNodes = [String(text)]; }
  setAttribute(key, value) {
    this.attrs.set(key, String(value));
    if (['id', 'name', 'type', 'class', 'title'].includes(key)) this[key === 'class' ? 'className' : key] = String(value);
  }
  getAttribute(key) { return this.attrs.get(key) ?? null; }
  hasAttribute(key) { return this.attrs.has(key); }
  removeAttribute(key) { this.attrs.delete(key); }
  addEventListener(type, fn) { this.events.set(type, [...(this.events.get(type) || []), fn]); }
  dispatch(type) { return Promise.all((this.events.get(type) || []).map(fn => fn())); }
  closest() { return null; }
  focus() { this.focused = true; }
  scrollIntoView() {}
}
const all = root => root.childNodes.flatMap(x => x instanceof Element ? [x, ...all(x)] : []);

function h(tag, props, ...kids) {
  const el = new Element(tag);
  for (const [key, value] of Object.entries(props || {})) {
    if (key === 'checked') el.checked = !!value;
    else if (value == null || value === false) continue;
    else if (key === 'text') el.textContent = value;
    else if (key === 'hidden') el.hidden = value;
    else if (key.startsWith('on') && typeof value === 'function') el.addEventListener(key.slice(2), value);
    else el.setAttribute(key, value === true ? '' : value);
  }
  el.append(...kids);
  return el;
}
const keyed = (parent, map, items, key, create, fill) => {
  for (const it of items) {
    if (!map.has(key(it))) map.set(key(it), create(it));
    fill(map.get(key(it)), it);
  }
  parent.replaceChildren(...items.map(it => map.get(key(it)).el));
};
const dom = {
  h, keyed, icon: name => h('svg', { 'data-name': name }), btn: (cls, kids, fn, more) => h('button', { class: cls, onclick: fn, ...more }, kids),
  ibtn: (ic, text, fn) => h('button', { onclick: fn, 'aria-label': text }), add: noop, hydrateIcons: noop,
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

test('game import reflects parent selection in loaded and newly opened resource folders', async () => {
  const r = { dialogs: [], toasts: [], errors: [] };
  const imports = [];
  const resources = new Map([
    ['', [{ name: 'files', directory: true }, { name: 'files-extra', directory: true }]],
    ['files', [{ name: 'Unity', directory: true }, { name: 'save.dat', directory: false }]],
    ['files/Unity', [{ name: 'assets.bin', directory: false }]],
  ]);
  const { mod } = await load('game-import.js', {
    'dom.js': dom,
    'ui.js': dialogs(r),
    'i18n.js': { t: text => text },
    'store.js': { instance: i => ({ index: i }) },
    'format.js': { quoted: (_inst, i) => String(i) },
    'actions.js': { importGames: (...args) => imports.push(JSON.parse(JSON.stringify(args))) },
    'api.js': {
      api: { get: async () => [{ kind: 'mumu', index: 2, installation: 'fixture', name: 'Source' }] },
      request: async (_method, _url, body) => body.path == null ? ['example.game'] : resources.get(body.path),
    },
  }, { AbortController });
  await mod.openGameImport(3);
  const { body, onSubmit } = r.dialogs[0].options;
  const source = all(body).find(el => el.tagName === 'SELECT');
  source.value = '0';
  await source.onchange();
  const [, game] = all(body).filter(el => el.tagName === 'INPUT');
  const check = path => all(body).find(el => el.getAttribute('aria-label') === path);
  const detail = name => all(body).find(el => el.tagName === 'DETAILS' && el.firstChild.textContent === name);
  const select = (input, checked) => { input.checked = checked; input.onchange(); };
  const expand = async tree => { tree.open = true; await tree.ontoggle(); };
  select(game, true);
  await expand(all(body).find(el => el.tagName === 'DETAILS'));
  const parent = check('files');
  const other = check('files-extra');
  select(parent, true);
  await expand(detail('files'));
  await expand(detail('Unity'));
  const unity = check('files/Unity');
  const save = check('files/save.dat');
  const asset = check('files/Unity/assets.bin');
  assert.deepEqual([unity, save, asset].map(el => [el.checked, el.disabled]), [[true, true], [true, true], [true, true]]);
  assert.deepEqual([other.checked, other.disabled], [false, false]);
  select(parent, false);
  assert.deepEqual([unity, save, asset].map(el => [el.checked, el.disabled]), [[false, false], [false, false], [false, false]]);
  select(unity, true);
  select(parent, true);
  assert.equal(detail('files').open, true);
  select(parent, false);
  assert.deepEqual([unity.checked, unity.disabled], [true, false]);
  assert.deepEqual([asset.checked, asset.disabled], [true, true]);
  select(parent, true);
  onSubmit();
  assert.deepEqual(imports, [[3, { player: 'mumu', source: 2, installation: 'fixture' },
    [{ package: 'example.game', overwrite: false, data: ['files'] }]]]);
  assert.deepEqual(r.errors, []);
});

async function load(entry, stubs, context = {}) {
  const ctx = vm.createContext({ requestAnimationFrame: fn => setImmediate(fn), setTimeout, clearTimeout, setInterval: noop, URLSearchParams, console,
    matchMedia: () => ({ matches: true }), ...context });
  const cache = new Map();
  const sources = new Map();
  async function get(name) {
    if (cache.has(name)) return cache.get(name);
    const values = stubs[name];
    const extra = name === 'cards.js' ? '\nexport { makeCard, updateCard, menuItems };' : '';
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

// ---- panels.js: the two dialogs and the chip

// a browser profile's localStorage (shared by the loads that pass the same one: a reload of the page)
const storage = () => {
  const items = new Map();
  return { items, getItem: k => (items.has(k) ? items.get(k) : null), setItem: (k, v) => { items.set(k, String(v)); } };
};

async function panels({ running = null, localStorage } = {}) {
  const r = { dialogs: [], toasts: [], errors: [], fetches: 0, settings: [] };
  const m = await load('panels.js', {
    'forms.js': { openSettings: (...a) => r.settings.push(a) },
    'dom.js': dom,
    'api.js': { api: { get: async () => ({}), post: async () => ({}) } },
    'ui.js': dialogs(r),
    'diagnostics.js': {
      openComponentFetch: () => r.fetches++, activeJob: kind => (running && running.kind === kind ? running : null), latestJob: () => null, progressText: () => '42%',
      createExportPanel: () => ({ body: h('div', { class: 'export-stub', text: 'EXPORT' }), dispose: noop }),
      loadDiagnostics: async () => {},
      storeBox: () => ({ el: h('section', { class: 'store-box', text: 'Google Play 商店服务' }) }), fillStoreBox: noop,
      ksuBox: () => ({ el: h('section', { class: 'store-box', text: 'KernelSU' }), download: h('button'), own: h('button') }), fillKSUBox: noop,
    },
    'actions.js': { openFolder: noop, cancelJob: noop },
  }, localStorage ? { localStorage } : {});
  return Object.assign(r, { P: m.mod, S: m.S });
}

const READY = {
  ready: true,
  items: [{ id: 'accel', title: '硬件加速', ok: true, blocking: true, reason: 'ok' }, { id: 'components', title: '组件', ok: true, blocking: true, reason: 'ok' }],
  components: [{ id: 'adb', name: '平台工具（adb）', installed: true }, { id: 'image', name: '系统镜像', installed: true }],
};
const MISSING = {
  ready: false,
  items: [{ id: 'accel', title: '硬件加速', ok: true, blocking: true, reason: 'ok' },
    { id: 'components', title: '组件', ok: false, blocking: true, reason: '这个目录里缺少：平台工具（adb）、系统镜像', advice: '补全' },
    { id: 'gpu', title: '显卡', ok: false, blocking: true, reason: 'no gpu' }],
  components: [{ id: 'adb', name: '平台工具（adb）', installed: false }, { id: 'image', name: '系统镜像', installed: false },
    { id: 'emu', name: '模拟器', installed: true }],
};
const OPTIONAL = { components: [], play_store: { ready: false }, kernelsu: { install_supported: true, ready: false, download_available: true } };

const titles = dlg => all(dlg.options.body).filter(x => x.tagName === 'H3').map(x => x.textContent);

test('组件 has 电脑检查 above (the items, the required components, 补全组件) and 可选组件 below (the store, KernelSU)', async () => {
  const p = await panels();
  p.S.check = MISSING;
  p.S.components = OPTIONAL;
  p.P.openComponents();
  const d = p.dialogs[0];
  assert.equal(d.options.title, '组件');
  assert.deepEqual(titles(d), ['电脑检查', '可选组件']);
  const [check, optional] = all(d.options.body).filter(x => x.tagName === 'SECTION' && x.className === 'manager-section');
  assert.match(check.textContent, /暂时不能开机/);
  assert.match(check.textContent, /必需组件/);
  assert.match(check.textContent, /补全组件/);
  assert.match(check.textContent, /平台工具（adb）/);
  assert.doesNotMatch(check.textContent, /Google Play|KernelSU/);
  assert.match(optional.textContent, /Google Play 商店服务/);
  assert.match(optional.textContent, /KernelSU/);
  // 补全组件 in the 组件 row opens the license dialog
  await all(check).find(x => x.tagName === 'BUTTON' && x.textContent === '补全组件').dispatch('click');
  assert.equal(p.fetches, 1);
});

test('组件 opened while the root can boot lands on the top, with no item focused', async () => {
  const p = await panels();
  p.S.check = READY;
  p.S.components = OPTIONAL;
  p.P.openComponents();
  const focused = all(p.dialogs[0].options.body).filter(x => x.focused);
  assert.deepEqual(focused.map(x => x.textContent), ['电脑检查']);
});

test('组件 opened while components are missing lands on the 组件 row; a click event is no target', async () => {
  const p = await panels();
  p.S.check = MISSING;
  p.P.openComponents({ type: 'click' });
  const focused = all(p.dialogs[0].options.body).filter(x => x.focused);
  assert.equal(focused.length, 1);
  assert.equal(focused[0].tagName, 'LI');
  // the row only says how many: 必需组件 below names them, with 补全组件 (once, there)
  assert.match(focused[0].textContent, /^组件未通过缺 2 个必需组件$/);
  assert.doesNotMatch(focused[0].textContent, /补全组件|平台工具/);
});

// ---- 组件 in one style (ModAVD/ModAVD#381): a state is a pill at a row's right end, a group is a bordered list, a fold
// is fold.js's row with the chevron at its right end

const parts = p => {
  const body = p.dialogs[0].options.body;
  const [check, optional] = all(body).filter(x => x.tagName === 'SECTION' && x.className === 'manager-section');
  const groups = all(check).filter(x => /\bgroup\b/.test(x.className));
  return { body, check, optional, groups, rows: all(groups[0]).filter(x => x.tagName === 'LI'), folds: all(body).filter(x => x.tagName === 'DETAILS') };
};

test('every check row says its state with a pill at its right end and has no icon', async () => {
  const p = await panels();
  p.S.check = { ...MISSING, items: [...MISSING.items, { id: 'vulkan', title: '显卡 Vulkan', ok: false, blocking: false, reason: '没有 Vulkan', advice: '装驱动' }] };
  p.P.openComponents();
  const { rows } = parts(p);
  assert.equal(rows.length, 4);
  for (const row of rows) {
    assert.match(row.className, /\brow\b/);
    assert.ok(!all(row).some(x => x.tagName === 'SVG'), 'no icon in ' + row.textContent);
    const pills = all(row).filter(x => /\bpill\b/.test(x.className));
    assert.equal(pills.length, 1, row.textContent);
    assert.equal(row.childNodes[1], pills[0], 'right after the name');
  }
  const pill = row => all(row).find(x => /\bpill\b/.test(x.className));
  const by = title => rows.find(x => x.childNodes[0].textContent === title);
  assert.equal(pill(by('组件')).textContent, '未通过');
  assert.match(pill(by('组件')).className, /tone-err/);
  // a hint: yellow, not pulsing (nothing runs), and its hover text says it does not block
  assert.equal(pill(by('显卡 Vulkan')).textContent, '提示');
  assert.match(pill(by('显卡 Vulkan')).className, /tone-warn is-still/);
  assert.equal(pill(by('显卡 Vulkan')).title, '不影响开机');
  assert.equal(pill(by('硬件加速')).textContent, '通过');
  // the advice is the row's grey text, no box: what was found, then what to do
  assert.equal(by('显卡 Vulkan').childNodes[2].textContent, '没有 Vulkan。装驱动');
  assert.ok(!all(p.dialogs[0].options.body).some(x => /\badvice\b|ci-state|ci-ic/.test(x.className)));
  // the passed one is in the fold, not among the rows on top
  const [failed] = all(parts(p).groups[0]).filter(x => x.tagName === 'UL');
  assert.deepEqual(failed.childNodes.map(x => x.childNodes[0].textContent), ['组件', '显卡', '显卡 Vulkan']);
});

test('三个框: the check items, 必需组件 with 补全组件 as its last row, 可选组件', async () => {
  const p = await panels();
  p.S.check = MISSING;
  p.S.components = OPTIONAL;
  p.P.openComponents();
  const { check, optional, groups } = parts(p);
  assert.equal(groups.length, 2, 'the check items and 必需组件 under 电脑检查');
  const [items, comps] = groups;
  assert.match(items.textContent, /其余 1 项已通过/);
  const fold = comps.childNodes[0];
  assert.equal(fold.tagName, 'DETAILS');
  assert.equal(fold.open, true, 'unfolded while one is missing');
  assert.equal(fold.childNodes[0].textContent, '必需组件1 / 3 已安装');
  const compRows = all(fold).filter(x => /comp-row/.test(x.className));
  assert.deepEqual(compRows.map(x => x.childNodes.at(-1).textContent), ['缺少', '缺少', '已安装']);
  const last = fold.childNodes.at(-1);
  assert.match(last.className, /\brow comp-fetch\b/);
  assert.equal(last.hidden, false);
  assert.match(last.textContent, /先显示许可协议，同意后下载（约 1\.5 GB）/);
  assert.equal(all(check).filter(x => x.tagName === 'BUTTON' && x.textContent === '补全组件').length, 1, '补全组件 once');
  assert.ok(all(last).some(x => x.tagName === 'BUTTON' && x.textContent === '补全组件'));
  // the command line is not said here, and the lamp box is gone
  assert.doesNotMatch(check.textContent, /components fetch|modavd\.exe/);
  // when and 重新检查: one small line under the lists
  const foot = check.childNodes.at(-1).childNodes.at(-1);
  assert.match(foot.className, /check-foot/);
  assert.match(foot.textContent, /重新检查/);
  // 可选组件: one list
  const opt = all(optional).filter(x => /\bgroup\b/.test(x.className));
  assert.equal(opt.length, 1);
  assert.match(opt[0].textContent, /Google Play 商店服务/);
  assert.match(opt[0].textContent, /KernelSU/);
});

test('all passed: the verdict alone, quietly; one row 「N 项都已通过」 folded; 必需组件 folded, no 补全组件', async () => {
  const p = await panels();
  p.S.check = READY;
  p.P.openComponents();
  const { check, groups } = parts(p);
  const sum = all(check).find(x => /check-sum/.test(x.className));
  assert.match(sum.className, /tone-ok/);
  assert.equal(sum.textContent, '这台电脑可以开机');
  const [items, comps] = groups;
  const passed = items.childNodes.find(x => x.tagName === 'DETAILS');
  assert.ok(!passed.open);
  assert.equal(passed.childNodes[0].textContent, '2 项都已通过');
  assert.deepEqual(items.childNodes.find(x => x.tagName === 'UL').childNodes, [], 'nothing on top');
  assert.ok(!comps.childNodes[0].open);
  assert.equal(all(comps).find(x => /comp-fetch/.test(x.className)).hidden, true);
});

test('every fold of 组件 is the one of fold.js: the row, the chevron at its right end', async () => {
  const p = await panels();
  p.S.check = MISSING;
  p.S.components = OPTIONAL;
  p.P.openComponents();
  const { folds } = parts(p);
  assert.equal(folds.length, 2, '其余已通过 and 必需组件 (the optional rows are diagnostics.js stubs here)');
  for (const f of folds) {
    assert.match(f.className, /^fold\b/);
    const sum = f.childNodes[0];
    assert.equal(sum.tagName, 'SUMMARY');
    assert.equal(sum.className, 'row fold-head');
    assert.equal(sum.childNodes.at(-1).getAttribute('data-name'), 'chevron');
  }
  const js = await readFile(new URL('fold.js', base), 'utf8');
  assert.match(js, /h\('summary', \{ class: 'row fold-head' \}, head, icon\('chevron', 'fold-chev'\)\)/);
  // one style for the arrow, nowhere else a summary of its own
  const css = await text('app.css');
  assert.match(css, /\.fold\[open\] > \.fold-head > \.fold-chev \{ transform: rotate\(180deg\); \}/);
  assert.doesNotMatch(css, /\.passed summary|\.comps summary|\.ksu-details|\.job summary|\.store-box \{/);
  for (const name of ['panels.js', 'diagnostics.js']) {
    const src = await readFile(new URL(name, base), 'utf8');
    assert.doesNotMatch(src, /h\('summary'/, name + ' builds its folds with fold()');
  }
});

test('while components are fetched, the 组件 row and the missing ones say 正在补全, with the progress in 必需组件', async () => {
  const p = await panels({ running: { id: 'j1', kind: 'components', state: 'running' } });
  p.S.check = MISSING;
  p.P.openComponents();
  const { rows, groups } = parts(p);
  const comp = rows.find(x => x.childNodes[0].textContent === '组件');
  assert.equal(comp.childNodes[1].textContent, '正在补全');
  assert.match(comp.childNodes[1].className, /tone-warn/);
  assert.doesNotMatch(comp.childNodes[1].className, /is-still/);
  const compRows = all(groups[1]).filter(x => /comp-row/.test(x.className));
  assert.deepEqual(compRows.map(x => x.childNodes.at(-1).textContent), ['正在补全', '正在补全', '已安装']);
  const fetch = all(groups[1]).find(x => /comp-fetch/.test(x.className));
  const running = all(fetch).find(x => /diag-running/.test(x.className));
  assert.equal(running.hidden, false);
  assert.match(running.textContent, /42%/);
});

test('the three dialogs keep their sections apart by space, not a line', async () => {
  const css = await text('app.css');
  assert.match(css, /\.manager-section \+ \.manager-section \{ margin-top: 28px; \}/);
  assert.doesNotMatch(css, /\.manager-section \+ \.manager-section \{[^}]*border/);
});

test('问题反馈 has only 导出日志 and 最近任务和消息: no check, no components', async () => {
  const p = await panels();
  p.S.check = MISSING;
  p.P.openFeedback();
  const d = p.dialogs[0];
  assert.equal(d.options.title, '问题反馈');
  assert.deepEqual(titles(d), ['导出日志', '最近任务和消息']);
  assert.doesNotMatch(d.options.body.textContent, /电脑检查|必需组件|补全组件|可选组件/);
  assert.match(d.options.body.textContent, /EXPORT/);
  p.P.openActivity();
  assert.equal(p.dialogs.length, 1, 'the same dialog, at 最近任务和消息');
});

test('the 组件 chip glows red while the root cannot boot and says why; plain and unmarked once it can', async () => {
  const p = await panels();
  const chip = h('button');
  p.S.check = MISSING;
  p.P.renderComponentsChip(chip);
  assert.ok(chip.classList.contains('is-alarm'));
  assert.equal(chip.getAttribute('aria-label'), '组件 · 这个目录现在还不能开机。缺少的组件：平台工具（adb）、系统镜像。显卡未通过');
  assert.equal(chip.title, chip.getAttribute('aria-label'));
  // a blocking item other than the components alone
  p.S.check = { ready: false, items: [{ id: 'accel', title: '硬件加速', ok: false, blocking: true }], components: [] };
  p.P.renderComponentsChip(chip);
  assert.equal(chip.getAttribute('aria-label'), '组件 · 这个目录现在还不能开机。硬件加速未通过');
  p.S.check = READY;
  p.P.renderComponentsChip(chip);
  assert.ok(!chip.classList.contains('is-alarm'));
  assert.equal(chip.getAttribute('aria-label'), '组件');
  assert.doesNotMatch(chip.title, /就绪|通过/);
  // not checked yet (or the check failed to run): not red
  p.S.check = null;
  p.P.renderComponentsChip(chip);
  assert.ok(!chip.classList.contains('is-alarm'));
});

// ---- 问题反馈 lights up for what went wrong just now (ModAVD/ModAVD#381, 12-02: 「在问题反馈哪里闪红然后点进去提示」
// 「就那种动态类的」): a failed task, a 新建失败 instance with no task; seen once 问题反馈 lists it

const ROOT_INFO = { version: '0.1.0', root: { root: 'X:\\ModAVD' } };
const SEEN = 'modavd.feedback.seen:X:\\ModAVD';
const MEM = { code: 'insufficient_memory', message: '实例 3 启动失败：电脑内存不足', advice: '请关闭部分程序、调小实例内存' };
const inst = (index, title, more = {}) => ({ index, name: 'mas_' + index, title, status: 'offline', ...more });
const job = (id, kind, index, state, more = {}) => ({ id, kind, index, state, created_at: '2026-12-02T10:0' + id.slice(1) + ':00+01:00', ...more });

async function feedbackPage(o = {}) {
  const p = await panels(o);
  p.chip = h('button');
  p.S.info = ROOT_INFO;
  p.S.list = { root: 'X:\\ModAVD', instances: [inst(3, '终末地'), inst(4, '星铁', { software_renderer: true, data_space: { state: 'low', message: '数据盘只剩 1 GB' } })] };
  p.render = () => p.P.renderFeedbackChip(p.chip);
  p.name = () => p.chip.getAttribute('aria-label');
  p.lit = () => p.chip.classList.contains('is-alarm');
  return p;
}

test('a failed task lights 问题反馈 up like 组件 and names it; nothing failed: plain', async () => {
  const p = await feedbackPage({ localStorage: storage() });
  p.render();
  assert.ok(!p.lit());
  assert.equal(p.name(), '问题反馈');
  p.S.jobs.set('j2', job('j2', 'start', 3, 'failed', { error: MEM }));
  p.render();
  assert.ok(p.lit());
  assert.equal(p.name(), '问题反馈 · 1 个任务失败：开机「终末地」');
  assert.equal(p.chip.title, p.name());
  // a task of the root (no instance): its kind alone
  p.S.jobs.set('j3', job('j3', 'components', -1, 'failed', { error: { message: '下载失败' } }));
  p.render();
  assert.equal(p.name(), '问题反馈 · 2 个任务失败：补全组件、开机「终末地」');
});

test('canceled tasks, 软件渲染 and disk space do not light it up; nor anything before the root is known', async () => {
  const p = await feedbackPage({ localStorage: storage() });
  p.S.jobs.set('j1', job('j1', 'start', 3, 'canceled', { error: { code: 'canceled', message: '已停止等待' } }));
  p.S.jobs.set('j2', job('j2', 'stop', 4, 'done'));
  p.render();
  assert.ok(!p.lit());
  assert.equal(p.P.problems().length, 0);
  p.S.jobs.set('j3', job('j3', 'start', 3, 'failed', { error: MEM }));
  p.S.info = null;
  p.S.list = { instances: p.S.list.instances };
  p.render();
  assert.ok(!p.lit(), 'the root folder not known yet: the seen ones are not known either');
});

test('a click on 问题反馈 lands on the newest failure, with why, what to do and 调小内存; seen: plain, remembered', async () => {
  const ls = storage();
  const p = await feedbackPage({ localStorage: ls });
  p.S.jobs.set('j1', job('j1', 'stop', 4, 'failed', { error: { message: '关机超时', advice: '再试一次' } }));
  p.S.jobs.set('j2', job('j2', 'start', 3, 'failed', { error: MEM }));
  p.S.jobs.set('j3', job('j3', 'start', 4, 'running'));
  p.render();
  assert.ok(p.lit());
  p.P.openFeedback();
  const d = p.dialogs[0];
  assert.equal(d.options.title, '问题反馈');
  const focused = all(d.options.body).filter(x => x.focused);
  assert.equal(focused.length, 1);
  const row = focused[0];
  assert.equal(row.tagName, 'LI');
  assert.match(row.textContent, /^开机「终末地」/);
  assert.match(row.textContent, /失败/);
  assert.match(row.textContent, /实例 3 启动失败：电脑内存不足/);
  assert.match(row.textContent, /请关闭部分程序、调小实例内存/);
  // the advice is a plain line under the reason: no bordered box, no light bulb (as in 组件)
  const adv = all(row).filter(x => /\bjob-adv\b/.test(x.className || ''));
  assert.equal(adv.length, 1);
  assert.equal(adv[0].textContent, '请关闭部分程序、调小实例内存');
  assert.equal(adv[0].childNodes.length, 1, 'text only');
  assert.ok(!all(row).some(x => /\badvice\b/.test(x.className || '')), 'no advice box');
  const fix = all(row).find(x => x.tagName === 'BUTTON' && x.textContent === '调小内存');
  assert.ok(fix, '调小内存 on the 内存不够 failure');
  assert.match(fix.className, /link-btn/);
  await fix.dispatch('click');
  assert.deepEqual(p.settings, [[3, 'memory']]);
  // the other failure has no 调小内存
  const other = all(d.options.body).find(x => x.tagName === 'LI' && /^关机「星铁」/.test(x.textContent));
  assert.ok(!all(other).some(x => x.tagName === 'BUTTON' && x.textContent === '调小内存'));
  // seen: plain again, and kept in this browser profile for this root folder
  p.render();
  assert.ok(!p.lit());
  assert.equal(p.name(), '问题反馈');
  // oldest first: the record is cut at its front
  assert.deepEqual(JSON.parse(ls.items.get(SEEN)), ['job:j1@' + p.S.jobs.get('j1').created_at, 'job:j2@' + p.S.jobs.get('j2').created_at]);
  // a reload of the page: the same failures stay seen
  const q = await feedbackPage({ localStorage: ls });
  for (const [k, v] of p.S.jobs) q.S.jobs.set(k, v);
  q.render();
  assert.ok(!q.lit());
  // a new failure lights it up again; opened from elsewhere (a toast's 查看详情) it is seen too
  d.close();
  p.S.jobs.set('j4', job('j4', 'install', 3, 'failed', { error: { message: '安装失败' } }));
  p.render();
  assert.ok(p.lit());
  assert.equal(p.name(), '问题反馈 · 1 个任务失败：安装 APK「终末地」');
  p.P.openActivity('j4');
  p.render();
  assert.ok(!p.lit());
  // the same job id after the manager started over (ids start from j1 again) is a new failure
  p.dialogs.at(-1).close();
  p.S.jobs.set('j2', job('j2', 'start', 3, 'failed', { error: MEM, created_at: '2026-12-03T08:00:00+01:00' }));
  p.render();
  assert.ok(p.lit());
});

test('nothing unseen: 问题反馈 opens at the top as before', async () => {
  const p = await feedbackPage({ localStorage: storage() });
  p.S.jobs.set('j1', job('j1', 'start', 3, 'done'));
  p.P.openFeedback();
  const focused = all(p.dialogs[0].options.body).filter(x => x.focused);
  assert.deepEqual(focused.map(x => x.textContent), ['导出日志']);
});

test('a 新建失败 instance with no task is listed on top of 最近任务和消息, lights the chip up and is landed on', async () => {
  const ls = storage();
  const p = await feedbackPage({ localStorage: ls });
  const failed = inst(6, '命令行新建', { status: 'create_failed', creation_error: '首次初始化没做完：安卓开机超时', creation_log: 'X:\\ModAVD\\logs\\mas_6-create.log' });
  p.S.list.instances.push(failed);
  p.S.jobs.set('j1', job('j1', 'start', 3, 'done'));
  p.render();
  assert.ok(p.lit());
  assert.equal(p.name(), '问题反馈 · 1 台实例新建失败：「命令行新建」');
  p.P.openFeedback();
  const list = all(p.dialogs[0].options.body).find(x => x.tagName === 'UL' && x.className === 'jobs');
  const [top, next] = list.childNodes;
  assert.equal(top.focused, true);
  assert.match(top.className, /^job is-target$/, 'the row of a task, marked as the one landed on');
  assert.match(top.textContent, /^新建「命令行新建」新建失败首次初始化没做完：安卓开机超时点「重试初始化」再做一次，或在「更多」里删除这台实例；日志 X:\\ModAVD\\logs\\mas_6-create\.log$/);
  const pill = all(top).find(x => /\bpill\b/.test(x.className));
  assert.match(pill.className, /tone-err/);
  assert.match(next.textContent, /^开机「终末地」/);
  p.render();
  assert.ok(!p.lit());
  // one with a task of this manager behind it (failed or canceled) is that task's row, not a second one
  const q = await feedbackPage({ localStorage: storage() });
  q.S.list.instances.push(failed);
  q.S.jobs.set('j5', job('j5', 'create', 6, 'canceled', { error: { message: '已取消' } }));
  q.render();
  assert.ok(!q.lit());
  q.P.openFeedback();
  const rows = all(q.dialogs[0].options.body).find(x => x.tagName === 'UL' && x.className === 'jobs').childNodes;
  assert.equal(rows.length, 1);
  assert.match(rows[0].textContent, /^新建「命令行新建」/);
  assert.match(rows[0].textContent, /已取消/);
});

// A card's 开机失败 / 新建失败 label opens 问题反馈 through openActivity(job, inst): it lands there the way a click on the
// glowing chip does (the row focused, everything listed seen), never a second way of marking a row
test('openActivity(job, inst) lands on the task, else on the 新建失败 instance row, and counts as seen', async () => {
  const p = await feedbackPage({ localStorage: storage() });
  const failed = inst(6, '命令行新建', { status: 'create_failed', creation_error: '首次初始化没做完：安卓开机超时' });
  p.S.list.instances.push(failed);
  p.S.jobs.set('j1', job('j1', 'start', 3, 'failed', { error: MEM }));
  p.S.jobs.set('j2', job('j2', 'stop', 4, 'done'));
  p.render();
  assert.ok(p.lit());
  // a 新建失败 with no task: the instance's own row on top, though a failed task is newer
  p.P.openActivity(null, 6);
  assert.equal(p.dialogs.length, 1);
  const focusedText = () => all(p.dialogs[0].options.body).filter(x => x.focused).map(x => x.textContent);
  const blur = () => { for (const x of all(p.dialogs[0].options.body)) x.focused = false; };
  // the row landed on is marked too (a mouse click shows no focus ring): one row at a time, none at the section's top
  const marked = () => all(p.dialogs[0].options.body).filter(x => x.classList?.contains('is-target')).map(x => x.textContent);
  let focused = focusedText();
  assert.equal(focused.length, 1);
  assert.match(focused[0], /^新建「命令行新建」新建失败/);
  assert.deepEqual(marked(), focused);
  p.render();
  assert.ok(!p.lit(), 'listed is seen, as when the chip is clicked');
  // the task's row; an id that is not listed falls back to the instance row, then to the section
  blur();
  p.P.openActivity('j1', 6);
  focused = focusedText();
  assert.match(focused[0], /^开机「终末地」/);
  assert.deepEqual(marked(), focused, 'the mark moved to the task');
  blur();
  p.P.openActivity('j99', 6);
  assert.match(focusedText()[0], /^新建「命令行新建」/);
  assert.deepEqual(marked(), focusedText());
  blur();
  p.P.openActivity('j99');
  assert.deepEqual(focusedText(), ['最近任务和消息']);
  assert.deepEqual(marked(), [], 'nothing is marked at the top of the section');
  assert.equal(p.dialogs.length, 1, 'the same dialog each time');
});

test('the row 问题反馈 lands on has one look for the mark', async () => {
  const css = await text('app.css');
  assert.equal([...css.matchAll(/\.job\.is-target\b/g)].length, 1);
});

test('the seen record keeps the last 100 keys', async () => {
  const ls = storage();
  ls.setItem(SEEN, JSON.stringify(Array.from({ length: 100 }, (_, k) => 'job:old' + k + '@')));
  const p = await feedbackPage({ localStorage: ls });
  p.S.jobs.set('j1', job('j1', 'start', 3, 'failed', { error: MEM }));
  p.P.openFeedback();
  const kept = JSON.parse(ls.items.get(SEEN));
  assert.equal(kept.length, 100);
  assert.equal(kept[0], 'job:old1@');
  assert.equal(kept.at(-1), 'job:j1@' + p.S.jobs.get('j1').created_at);
});

test('more failures than the record holds at once: the newest are kept, 问题反馈 goes plain and stays so', async () => {
  const ls = storage();
  const p = await feedbackPage({ localStorage: ls });
  const at = (n) => new Date(Date.UTC(2026, 11, 2, 8, 0, n)).toISOString();
  for (let n = 1; n <= 105; n++) p.S.jobs.set('j' + n, job('j' + n, 'start', 3, 'failed', { error: MEM, created_at: at(n) }));
  p.render();
  assert.ok(p.lit());
  assert.equal(p.P.problems().length, 100, 'what the record could not hold is not a problem to see');
  p.P.openFeedback();
  const kept = JSON.parse(ls.items.get(SEEN));
  assert.equal(kept.length, 100);
  assert.equal(kept.at(-1), 'job:j105@' + at(105), 'the newest is in the record');
  assert.equal(kept[0], 'job:j6@' + at(6));
  p.render();
  assert.ok(!p.lit(), 'nothing is left unseen, so nothing keeps glowing or redrawing');
  assert.equal(p.P.unseenProblems().length, 0);
  // one more failure: it is the one that lights it up, and the record keeps its newest 100
  p.dialogs.at(-1).close();
  p.S.jobs.set('j106', job('j106', 'start', 3, 'failed', { error: MEM, created_at: at(106) }));
  p.render();
  assert.equal(p.P.unseenProblems().length, 1);
  p.P.openFeedback();
  p.render();
  assert.ok(!p.lit());
  assert.equal(JSON.parse(ls.items.get(SEEN)).at(-1), 'job:j106@' + at(106));
});

test('问题反馈 glows with the very rule of 组件 (no second animation); neither has a dot or a count; the page renders it', async () => {
  const html = await text('index.html');
  // the maintainer on 12-02: 「不要数字和红点」: the red of the chip is the whole signal
  assert.doesNotMatch(html, /feedbackBadge|compBadge|actBadge|feedback-tools/);
  const css = await text('app.css');
  assert.doesNotMatch(css, /actBadge|feedback-tools/);
  assert.equal([...css.matchAll(/@keyframes chip-alarm/g)].length, 1);
  assert.doesNotMatch(css, /is-blocked|is-failed|feedback-alarm/);
  const app = await text('js/app.js');
  assert.match(app, /renderFeedbackChip\(\$\('feedbackChip'\)\);/);
  assert.match(app, /\$\('feedbackChip'\)\.onclick = \(\) => openFeedback\(\);/);
});

// ---- settings-page.js: 更新 and 通用 only

test('设置 opens with one check above update source and general settings', async () => {
  const r = { dialogs: [], toasts: [], errors: [] };
  let checks = 0;
  const m = await load('settings-page.js', {
    'dom.js': dom,
    'ui.js': dialogs(r),
    'api.js': { api: {} },
    'update.js': { createUpdatePanel: () => ({ body: h('div'), source: h('div'), check: () => checks++, dispose: noop }) },
  });
  m.mod.openManagerSettings();
  const d = r.dialogs[0];
  assert.equal(d.options.title, '设置');
  assert.deepEqual(titles(d), ['更新', '更新源', '通用']);
  assert.equal(checks, 1);
  assert.doesNotMatch(d.options.body.textContent, /可选组件|Google Play|KernelSU/);
  assert.match(d.options.body.textContent, /根目录/);
});

test('storage scans on demand, shows partial totals and cancels on close', async () => {
  const r = { dialogs: [] };
  const requests = [];
  const get = (path, { signal }) => new Promise((resolve, reject) => {
    requests.push({ path, signal, resolve });
    signal.addEventListener('abort', () => reject(new Error('aborted')));
  });
  const m = await load('settings-page.js', {
    'dom.js': dom, 'ui.js': dialogs(r), 'api.js': { api: { get } },
    'update.js': { createUpdatePanel: () => ({ body: h('div'), source: h('div'), check: noop, dispose: noop }) },
  }, { AbortController });
  m.S.list = { instances: [{ index: 2, title: 'Test game' }] };
  m.mod.openManagerSettings();
  const d = r.dialogs[0];
  const body = d.options.body;
  assert.equal(requests.length, 0);
  const button = all(body).find(el => el.tagName === 'BUTTON' && el.textContent === '查看用量');
  const pending = button.dispatch('click');
  assert.equal(button.disabled, true);
  await button.dispatch('click');
  assert.equal(requests.length, 1);
  assert.equal(requests[0].path, '/api/usage');
  requests[0].resolve({ total_bytes: 10240, free_bytes: null, instances_bytes: 9216,
    instances: [{ index: 2, total_bytes: 9216, data_bytes: 8192, overlay_bytes: 1024, other_bytes: 0 }],
    components_bytes: 1024, cache_bytes: 0, logs_bytes: 0, other_bytes: 0, unreadable: 3, skipped_links: 1 });
  await pending;
  assert.match(body.textContent, /根目录总占用10 KB磁盘剩余空间—全部实例9 KBTest game9 KB数据盘8 KB/);
  assert.match(body.textContent, /有 3 项无法读取.*已跳过 1 个链接/);
  assert.equal(button.disabled, false);
  const refresh = button.dispatch('click');
  assert.doesNotMatch(body.textContent, /Test game/);
  d.close();
  assert.ok(requests[1].signal.aborted);
  await refresh;
  assert.doesNotMatch(body.textContent, /aborted/);
});

// ---- cards.js: 开机 while the root cannot boot

test('开机 on a card while the root cannot boot says to go to 组件 and opens it, starting nothing', async () => {
  const calls = [];
  const starts = [];
  const m = await load('cards.js', {
    'api.js': { api: {} },
    'dom.js': dom,
    'format.js': { label: inst => inst.title || 'emu-' + inst.index, ownTitle: noop, stripInst: noop, pct: noop, cfgText: () => '' },
    'actions.js': { start: i => starts.push(i), stop: noop, resumeCreate: noop },
    'ui.js': { openMenu: noop },
    'forms.js': { openSettings: noop, openDelete: noop },
    'proxy.js': { openProxy: noop, markOf: noop },
    'viewer.js': { openViewer: noop, openLogs: noop },
    'panels.js': { openActivity: noop, runCheck: noop, openComponents: (...a) => calls.push(a) },
    'playstore.js': { openPlayStore: noop, openGSFID: noop },
    'kernelsu.js': { openKernelSU: noop, openKernelSUModules: noop },
    'gles32.js': { openGLES32: noop, GLES32_NOTE: '' },
  }, {
    IntersectionObserver: class { observe() {} unobserve() {} },
    addEventListener: noop,
    document: { getElementById: () => new Element('input'), addEventListener: noop },
  });
  m.mod.initGrid(new Element('div'));
  m.S.check = { ready: false, items: [], components: [] };
  const card = m.mod.makeCard(3);
  m.mod.updateCard(card, { index: 3, name: 'mas_3', title: 'mas_3', status: 'offline', initialized: true, adb_address: '' });
  const power = all(card.el).find(x => /btn-power/.test(x.className));
  assert.equal(power.dataset.mode, 'blocked');
  assert.equal(power.getAttribute('aria-disabled'), 'true');
  assert.equal(power.title, '这个目录现在还不能开机，先在顶栏「组件」里处理');
  assert.doesNotMatch(power.title, /上方/);
  await power.dispatch('click');
  assert.equal(calls.length, 1);
  assert.deepEqual(starts, []);
  // the root can boot again: 开机 starts it
  m.S.check = { ready: true, items: [], components: [] };
  m.mod.updateCard(card, { index: 3, name: 'mas_3', title: 'mas_3', status: 'offline', initialized: true, adb_address: '' });
  assert.equal(power.dataset.mode, 'start');
  assert.equal(power.title, '');
  await power.dispatch('click');
  assert.deepEqual(starts, [3]);
  assert.equal(calls.length, 1);
});

// ---- the page itself: index.html, app.js, app.css, dom.js

const text = name => readFile(new URL(name, web), 'utf8');
// ic_fluent_puzzle_piece_20_regular.svg of microsoft/fluentui-system-icons (MIT), the path data unchanged
const FLUENT_PUZZLE_20_REGULAR = 'M11 3C10.3096 3 9.75 3.55964 9.75 4.25V5H6.5C6.22386 5 6 5.22386 6 5.5V8.75H5.25C4.55964 8.75 4 9.30964 4 10C4 10.6904 4.55964 11.25 5.25 11.25H6V14.5C6 14.7761 6.22386 15 6.5 15H9.75V15.75C9.75 16.4404 10.3096 17 11 17C11.6904 17 12.25 16.4404 12.25 15.75V15H15.5C15.7761 15 16 14.7761 16 14.5V12.25H15.25C14.0074 12.25 13 11.2426 13 10C13 8.75736 14.0074 7.75 15.25 7.75H16V5.5C16 5.22386 15.7761 5 15.5 5H12.25V4.25C12.25 3.55964 11.6904 3 11 3ZM8.76373 4C8.88809 2.87501 9.84186 2 11 2C12.1581 2 13.1119 2.87501 13.2363 4H15.5C16.3284 4 17 4.67157 17 5.5V8.75H15.25C14.5596 8.75 14 9.30964 14 10C14 10.6904 14.5596 11.25 15.25 11.25H17V14.5C17 15.3284 16.3284 16 15.5 16H13.2363C13.1119 17.125 12.1581 18 11 18C9.84186 18 8.88809 17.125 8.76373 16H6.5C5.67157 16 5 15.3284 5 14.5V12.2363C3.87501 12.1119 3 11.1581 3 10C3 8.84186 3.87501 7.88809 5 7.76373V5.5C5 4.67157 5.67157 4 6.5 4H8.76373Z';

test('the top bar has 组件, 问题反馈 and 设置 in that order; no banner on the main page', async () => {
  const html = await text('index.html');
  const ids = [...html.matchAll(/<button class="tchip" id="(\w+)"/g)].map(x => x[1]);
  assert.deepEqual(ids, ['compChip', 'feedbackChip', 'updChip']);
  assert.match(html, /id="compChip"[^>]*>\s*<span data-icon="puzzle"><\/span><span class="lbl" data-t="">组件<\/span>\s*<\/button>/);
  assert.match(html, /id="feedbackChip"[^>]*>\s*<span data-icon="feedback"><\/span><span class="lbl" data-t="">问题反馈<\/span>\s*<\/button>/);
  assert.doesNotMatch(html, /id="banner"|checkBadge/);
  const app = await text('js/app.js');
  assert.doesNotMatch(app, /renderBanner|checkBadge/);
  assert.match(app, /\$\('compChip'\)\.onclick = \(\) => openComponents\(\);/);
  // deep links: the old ?open=check opens 组件 too
  assert.match(app, /components: \(\) => openComponents\(\), check: \(\) => openComponents\(\)/);
  assert.match(app, /feedback: \(\) => openFeedback\(\)/);
  const panels = await text('js/panels.js');
  assert.doesNotMatch(panels, /renderBanner|bannerCheck/);
});

test('the chip glows about once a second, and only stays red under reduced motion', async () => {
  const css = await text('app.css');
  assert.match(css, /\.tchip\.is-alarm \{[^}]*color: var\(--err\);[^}]*animation: chip-alarm 1s ease-in-out infinite;/);
  assert.match(css, /\.tchip\.is-alarm > \.ic \{ color: var\(--err\); \}/);
  assert.match(css, /@keyframes chip-alarm \{[^@]*50% \{ box-shadow:/);
  const reduced = css.slice(css.indexOf('@media (prefers-reduced-motion: reduce)'));
  assert.match(reduced.slice(0, reduced.indexOf('\n}\n')), /\.tchip\.is-alarm \{ animation: none !important;/);
  assert.doesNotMatch(css, /#banner|\.banner \{|\.banner-actions/);
});

test('组件: an item that did not pass shows all of its text; only the folded passed ones keep to three lines', async () => {
  const css = await text('app.css');
  const rule = (sel) => css.match(new RegExp('\\n' + sel.replace(/[.\\]/g, '\\$&') + ' \\{([^}]*)\\}'))[1];
  assert.doesNotMatch(rule('.row-desc'), /line-clamp|overflow: hidden/);
  assert.match(rule('.passed .row-desc'), /-webkit-line-clamp: 3; overflow: hidden/);
  assert.doesNotMatch(css, /\.check-item \.row-desc \{[^}]*clamp/);
  assert.match(rule('.job-adv'), /margin-top: 2px; color: var\(--text-2\)/);
  assert.doesNotMatch(css, /\.job-err \.advice/);
});

test('the icons: a puzzle piece for 组件, a speech bubble with an exclamation mark for 问题反馈', async () => {
  const js = await text('js/dom.js');
  // 组件 is the Extensions puzzle piece of the Edge toolbar: Fluent UI System Icons, Puzzle Piece 20 Regular (MIT), filled
  // and scaled from its 20x20 canvas to the 24x24 one; its credit is in NOTICE
  assert.match(js, /\n {2}puzzle: '<path fill="currentColor" stroke="none" transform="scale\(1\.2\)" d="M11 3C10\.3096 3 9\.75 3\.55964 /);
  assert.match(js, /Fluent UI System Icons "Puzzle Piece 20 Regular" \(MIT, Copyright \(c\) Microsoft Corporation; see NOTICE\)/);
  const d = js.match(/\n {2}puzzle: '<path [^']*? d="([^"]+)"/)[1];
  assert.equal(d, FLUENT_PUZZLE_20_REGULAR);
  assert.match(await readFile(new URL('../NOTICE', import.meta.url), 'utf8'), /internal\/ui\/web\/js\/dom\.js[^]*Puzzle Piece[^]*Copyright \(c\) Microsoft Corporation\./);
  assert.match(js, /\n {2}feedback: '<path d="M6 4\.25h12[^']*"\/><path d="M12 7\.6v3\.5M12 13\.35h\.01"\/>'/);
});

test('the viewer says where to go while the root cannot boot', async () => {
  const js = await text('js/viewer.js');
  assert.match(js, /这个目录现在还不能开机，先在顶栏「组件」里处理/);
  assert.doesNotMatch(js, /主页上方/);
  await turns(1);
});

test('the live viewer retries an unchanged frame once at 30 fps and keeps the next frame due', async () => {
  const document = new Element('document');
  document.visibilityState = 'visible';
  document.removeEventListener = (type, fn) => {
    document.events.set(type, (document.events.get(type) || []).filter(handler => handler !== fn));
  };
  const timers = new Map();
  const requests = [];
  const timeouts = [];
  const callbacks = [];
  const draws = [];
  let nextTimer = 0, dialog, clock = 0;
  const visible = { index: 3, status: 'online', title: 'Test' };
  const { mod } = await load('viewer.js', {
    'api.js': { api: { get: (path, { signal }) => new Promise((resolve, reject) => {
      requests.push({ path, signal, resolve });
      signal.addEventListener('abort', () => reject(signal.reason), { once: true });
    }) } },
    'i18n.js': { t: text => text },
    'dom.js': { ...dom, h(tag, props, ...kids) {
      const el = h(tag, props, ...kids);
      if (tag === 'input') el.value = props.value; // the target-fps slider, as a browser reflects it
      if (tag === 'canvas') el.getContext = () => ({
        putImageData: image => draws.push(['pixels', [...image.data]]),
        setTransform: (...args) => draws.push(['transform', ...args]),
        drawImage: () => draws.push(['draw']),
      });
      return el;
    } },
    'store.js': { S: { info: {}, pending: {} }, subscribe: () => noop, instance: () => visible, rootBlocked: () => false },
    'ui.js': { openDialog: options => {
      dialog = options;
      return { subEl: { id: 'viewer-sub' }, onClose: callbacks };
    } },
    'format.js': { label: inst => inst.title },
    'actions.js': {},
    'bootview.js': { createBootScreen: () => ({ el: h('div'), update: noop }) },
    'panels.js': { openComponents: noop },
  }, {
    document, AbortController, performance: { now: () => clock },
    AbortSignal: {
      any: signals => AbortSignal.any(signals),
      timeout: ms => {
        const controller = new AbortController();
        timeouts.push({ expires: clock + ms, controller });
        return controller.signal;
      },
    },
    setTimeout: (fn, ms) => { timers.set(++nextTimer, { fn, ms }); return nextTimer; },
    clearTimeout: id => timers.delete(id),
    ImageData: class { constructor(data) { this.data = data; } },
  });
  const tick = () => {
    assert.equal(timers.size, 1);
    const [id, { fn }] = [...timers][0];
    timers.delete(id);
    return fn();
  };
  const nextDelay = () => [...timers.values()][0].ms;
  const frame = id => ({ status: 200,
    arrayBuffer: async () => Uint8Array.of(1, 2, 3, 0, 4, 5, 6, 0, 9, 9, 9, 9).buffer,
    headers: new Headers({ 'X-Shot-Frame': id, 'X-Shot-Width': '2', 'X-Shot-Height': '1',
      'X-Shot-Stride': '12', 'X-Shot-Rotation': '90' }) });
  mod.openViewer(3);
  let polling = tick();
  assert.match(requests[0].path, /\?format=rgba&after=$/);
  assert.equal(timers.size, 0, 'a request in flight must not queue another poll');
  requests[0].resolve(frame('frame-1'));
  clock = 10;
  await polling;
  // Default 15 fps: the next poll is due 66.7 ms after this one started, not after it finished.
  assert.ok(Math.abs(nextDelay() - (1000 / 15 - 10)) < 1e-9);
  const canvas = all(dialog.body).find(el => el.tagName === 'CANVAS');
  assert.deepEqual([canvas.width, canvas.height], [1, 2]);
  assert.deepEqual(draws, [['pixels', [1, 2, 3, 255, 4, 5, 6, 255]], ['transform', 0, -1, 1, 0, 0, 2], ['draw']]);
  clock = 78; // the timer fired late, as Windows rounds longer timers up to its 15.6 ms tick
  polling = tick();
  assert.match(requests.at(-1).path, /\?format=rgba&after=frame-1$/);
  clock = 80;
  requests.at(-1).resolve({ status: 204 });
  await polling;
  assert.ok(Math.abs(nextDelay() - (2000 / 15 - 80)) < 1e-9, 'a late timer must not push back the next frame');
  assert.equal(draws.length, 3, '204 must keep the canvas as it was');
  assert.equal(all(dialog.tools).some(el => el.classList.contains('viewer-status')), false);

  all(dialog.tools).find(el => el.tagName === 'INPUT').value = '30';
  const period = 1000 / 30;
  // One regular poll: wait for its timer, answer it `took` ms later, and return when it started.
  const slot = async (reply, took = 2) => {
    clock += nextDelay();
    const regular = clock;
    polling = tick();
    clock += took;
    requests.at(-1).resolve(reply);
    await polling;
    return regular;
  };
  const onCadence = regular => Math.abs(clock + nextDelay() - (regular + period)) < 1e-9;
  // The 15 fps slot above drew nothing, so this unchanged frame is not retried.
  let regular = await slot({ status: 204 });
  assert.notEqual(nextDelay(), 6, 'no retry unless the previous slot drew a new frame');
  assert.ok(onCadence(regular));
  await slot(frame('frame-2'));
  assert.equal(draws.length, 6);

  regular = await slot({ status: 204 });
  assert.equal(nextDelay(), 6, '30 fps may take one more sample after a new frame');
  clock += nextDelay();
  polling = tick();
  assert.match(requests.at(-1).path, /\?format=rgba&after=frame-2$/);
  assert.equal(timers.size, 0, 'the regular poll must wait for the retry to finish');
  clock += 1;
  requests.at(-1).resolve({ status: 204 });
  await polling;
  assert.ok(onCadence(regular), 'keep the next regular poll on its original cadence');
  // A still screen: from the second unchanged slot on, poll once per frame only.
  for (let n = 0; n < 2; n++) {
    regular = await slot({ status: 204 });
    assert.notEqual(nextDelay(), 6, 'only the first of several unchanged slots is retried');
    assert.ok(onCadence(regular), 'wait for the next regular poll instead');
  }
  assert.equal(draws.length, 6);

  // A new frame from a regular poll allows the retry again.
  await slot(frame('frame-3'));
  assert.equal(draws.length, 9);
  regular = await slot({ status: 204 });
  assert.equal(nextDelay(), 6);
  clock += nextDelay();
  polling = tick();
  assert.match(requests.at(-1).path, /\?format=rgba&after=frame-3$/);
  clock += 1;
  requests.at(-1).resolve(frame('frame-4'));
  await polling;
  assert.ok(onCadence(regular), 'keep the next regular poll on its original cadence');
  assert.equal(draws.length, 12, 'a new frame received on the retry is drawn');

  // So does a new frame from the retry.
  await slot({ status: 204 }, 0);
  assert.equal(nextDelay(), 6, 'a new frame from the retry allows the next retry');
  clock += period + 1;
  polling = tick();
  requests.at(-1).resolve(frame('frame-5'));
  await polling;
  assert.ok(Math.abs(nextDelay() - (period - 1)) < 1e-9, 'a late retry timer takes the regular slot');
  assert.equal(draws.length, 15);

  await slot({ status: 204 }, period - 3);
  assert.match(requests.at(-1).path, /\?format=rgba&after=frame-5$/);
  assert.ok(Math.abs(nextDelay() - 3) < 1e-9, 'skip the retry when the next regular poll is too close');
  await slot(frame('frame-6'));
  assert.equal(draws.length, 18);

  clock += nextDelay();
  const due = clock + period;
  polling = tick();
  clock += 25;
  requests.at(-1).resolve({ status: 204 });
  await polling;
  clock += nextDelay();
  polling = tick();
  const slowRetry = requests.at(-1);
  const { expires, controller } = timeouts.at(-1);
  assert.ok(expires <= due && due - expires < 1, 'a retry must time out by the next regular poll');
  clock = due;
  controller.abort(new DOMException('Retry ran out of time', 'TimeoutError'));
  await polling;
  assert.equal(slowRetry.signal.aborted, true);
  slowRetry.resolve(frame('too-late'));
  assert.equal(draws.length, 18);
  assert.equal(nextDelay(), 0, 'do not back off after an optional retry times out');

  regular = await slot({ status: 204 });
  assert.match(requests.at(-1).path, /\?format=rgba&after=frame-6$/);
  assert.ok(onCadence(regular), 'a retry that timed out drew nothing, so the next unchanged slot is not retried');
  await slot(frame('frame-7'));
  await slot({ status: 204 });
  assert.equal(nextDelay(), 6);
  const requestCount = requests.length;
  document.visibilityState = 'hidden';
  await document.dispatch('visibilitychange');
  assert.equal(timers.size, 0, 'hiding also cancels a scheduled retry');
  assert.equal(requests.length, requestCount);

  document.visibilityState = 'visible';
  await document.dispatch('visibilitychange');
  polling = tick();
  document.visibilityState = 'hidden';
  await document.dispatch('visibilitychange');
  await polling;
  assert.equal(requests.at(-1).signal.aborted, true);
  assert.equal(timers.size, 0);
  document.visibilityState = 'visible';
  await document.dispatch('visibilitychange');
  polling = tick();
  callbacks.forEach(fn => fn());
  await polling;
  assert.equal(requests.at(-1).signal.aborted, true);
  assert.equal(timers.size, 0);
});

// ---- keymap.js: offline profile drafts and revision conflicts

test('a guarded dialog keeps Escape cancelable and releases the toast host on native close', async () => {
  const body = h('body'), host = h('div');
  // Track where the browser moves the single toast host when a modal opens or closes.
  function append(node) {
    if (node === host) host.parentNode = this;
  }
  body.append = append;
  const { mod } = await load('ui.js', {
    'dom.js': { ...dom, h(tag, props, ...kids) {
      const el = h(tag, props, ...kids);
      if (tag === 'dialog') Object.assign(el, { append, showModal: noop, remove: noop });
      return el;
    } },
    'i18n.js': { t: text => text, cap: text => text },
  }, { document: { body, getElementById: () => host } });
  mod.initUI();
  let finish, prompts = 0, closed = 0;
  const dlg = mod.openDialog({ title: 'Draft', beforeClose: () => {
    prompts++;
    return new Promise(resolve => { finish = resolve; });
  } });
  dlg.onClose.push(() => closed++);
  const escape = () => {
    const e = { key: 'Escape', preventDefault() { this.defaultPrevented = true; } };
    for (const handle of dlg.el.events.get('keydown')) handle(e);
    assert.equal(e.defaultPrevented, true);
  };
  for (let i = 1; i <= 3; i++) {
    escape();
    escape();
    assert.equal(prompts, i);
    finish(false);
    await turns(1);
    assert.ok(dlg.isTop());
    assert.equal(host.parentNode, dlg.el);
  }
  await dlg.el.dispatch('close');
  assert.equal(closed, 1);
  assert.equal(dlg.isTop(), false);
  assert.equal(host.parentNode, body);
});

test('offline keymap creates, duplicates, renames, and deletes profiles only on save', async () => {
  const r = { dialogs: [], errors: [], toasts: [] };
  const uploads = [];
  const exported = [];
  const downloads = [];
  let ids = 0;
  let config = { width: 1280, height: 720, orientation: 'portrait' };
  let saved = { schemaVersion: 1, revision: 7, enabled: true, activeProfileId: 'old', profiles: [{
    id: 'old', name: 'Arcade', viewport: { displayId: 0, width: 1280, height: 720, rotation: 0 },
    bindings: [{ id: 'tap', trigger: { type: 'button', device: 'keyboard', code: 'KeyQ' },
      action: { type: 'tap', point: [0.2, 0.5], durationMs: 50 } }],
  }] };
  const ui = dialogs(r);
  const setup = ui.openDialog;
  ui.openDialog = options => {
    const ctl = setup(options);
    const close = ctl.close.bind(ctl);
    ctl.close = async () => { if (!options.beforeClose || await options.beforeClose()) close(); };
    return ctl;
  };
  const { mod } = await load('keymap.js', {
    'api.js': { api: {
      get: async (path, options) => {
        if (!options?.raw) return structuredClone(saved);
        downloads.push(path);
        return { blob: async () => 'native exchange' };
      },
      put: async (path, data) => {
        uploads.push([path, structuredClone(data)]);
        if (data.revision !== saved.revision) {
          throw Object.assign(new Error('Revision conflict'), { details: { reason: 'revision_conflict' } });
        }
        saved = { ...structuredClone(data), revision: saved.revision + 1 };
        return structuredClone(saved);
      },
      post: async (path, draft, options) => {
        assert.equal(path, '/api/keymap/draft-export');
        assert.equal(options.raw, true);
        exported.push(structuredClone(draft));
        return { blob: async () => 'native exchange' };
      },
    } },
    'dom.js': { ...dom, h(tag, props, ...kids) {
      const el = h(tag, props, ...kids);
      if (props?.value !== undefined) el.value = String(props.value);
      if (tag === 'a') el.click = noop;
      if (el.type === 'number') {
        Object.defineProperty(el, 'validity', { get: () => ({ valid: /^\d+$/.test(el.value) && +el.value >= 1 && +el.value <= 16384 }) });
      }
      return el;
    } },
    'i18n.js': { t: (text, vars) => text.replace('{name}', vars?.name ?? '{name}') },
    'store.js': { instance: () => ({ config }) },
    'format.js': { quoted: () => 'Instance 1' },
    'ui.js': ui,
  }, { structuredClone, setTimeout: noop, crypto: { randomUUID: () => 'fresh-' + ++ids },
    URL: { createObjectURL: () => 'blob:profile', revokeObjectURL: noop } });
  await mod.openKeymap(1);
  const main = r.dialogs[0];
  const content = () => all(main.options.body);
  const button = name => [...content(), main.options.actions.ok].find(el => el.tagName === 'BUTTON' && el.textContent === name);
  const [list, active] = content().filter(el => el.tagName === 'SELECT');
  const options = () => list.childNodes.map(el => el.textContent);
  const select = id => { list.value = id; list.onchange(); };
  const confirm = async (pending, title, accept) => {
    const alert = r.dialogs.at(-1);
    assert.equal(alert.options.alert, true);
    assert.equal(alert.options.title, title);
    if (accept) await alert.options.actions.ok.dispatch('click');
    else await alert.close();
    await pending;
  };
  const edit = async (buttonName, name) => {
    await button(buttonName).dispatch('click');
    const form = r.dialogs.at(-1).options;
    const input = all(form.body).find(el => el.type === 'text');
    if (name !== undefined) input.value = name;
    form.onSubmit();
    return form;
  };

  for (const [width, height, orientation, angle] of [
    [1280, 720, 'landscape', '0'],
    [720, 1280, 'portrait', '0'],
    [720, 1280, 'landscape', '270'],
  ]) {
    config = { width, height, orientation };
    await button('新建方案…').dispatch('click');
    const form = r.dialogs.at(-1);
    const fields = all(form.options.body);
    assert.deepEqual(fields.filter(el => el.type === 'number').map(el => el.value),
      orientation === 'portrait' ? ['720', '1280'] : ['1280', '720']);
    assert.equal(fields.find(el => el.tagName === 'SELECT').value, angle);
    form.close();
  }
  config = { width: 1280, height: 720, orientation: 'portrait' };
  await edit('复制方案…');
  assert.deepEqual(options(), ['Arcade', 'Arcade (2)']);
  assert.notEqual(list.value, 'old');
  assert.equal(active.value, 'old');
  await edit('重命名方案…', 'Named draft');
  const create = await edit('新建方案…', 'Portrait');
  assert.deepEqual(all(create.body).filter(el => el.type === 'number').map(el => el.value), ['720', '1280']);
  assert.equal(all(create.body).find(el => el.tagName === 'SELECT').value, '90');
  assert.equal(active.value, 'old');
  await edit('新建方案…', 'Unused');
  await confirm(button('删除方案…').dispatch('click'), '从草稿中删除方案“Unused”？', true);
  assert.equal(active.value, 'old');
  select('old');
  assert.equal(button('导出所选方案').disabled, false);
  await confirm(button('删除方案…').dispatch('click'), '从草稿中删除方案“Arcade”？', false);
  assert.ok(options().includes('Arcade'));
  await confirm(button('删除方案…').dispatch('click'), '从草稿中删除方案“Arcade”？', true);
  assert.deepEqual(options(), ['Named draft', 'Portrait']);
  assert.equal(active.value, '');
  const copy = list.childNodes.find(el => el.textContent === 'Named draft');
  select(copy.value);
  assert.equal(button('导入方案').disabled, true);
  assert.equal(button('导出所选方案').disabled, true);
  assert.equal(uploads.length, 0);
  assert.equal(button('导出草稿').hidden, true);

  // Another writer advances the on-disk revision while the dialog is open.
  saved = { ...saved, revision: 8, showHints: true };
  await button('保存').dispatch('click');
  assert.deepEqual(options(), ['Named draft', 'Portrait']);
  assert.equal(list.value, copy.value);
  assert.ok(content().some(el => !el.hidden && el.textContent === 'Revision conflict'));
  assert.equal(saved.profiles[0].name, 'Arcade');
  await confirm(main.close(), '放弃未保存的方案修改？', false);
  assert.equal(main.closed, false);
  await confirm(button('重新加载').dispatch('click'), '放弃未保存的方案修改？', false);
  assert.ok(options().includes('Named draft'));

  assert.equal(button('导出草稿').hidden, false);
  await button('导出草稿').dispatch('click');
  assert.equal(uploads[0][0], '/api/instances/1/keymap?revision=7');
  assert.deepEqual(exported[0], uploads[0][1]);
  assert.equal(saved.revision, 8);
  assert.equal(exported[0].enabled, false);
  assert.equal(exported[0].profiles[0].id, copy.value);
  assert.notEqual(exported[0].profiles[0].bindings[0].id, 'tap');
  assert.deepEqual(exported[0].profiles[1].viewport, { displayId: 0, width: 720, height: 1280, rotation: 90 });
  await confirm(button('重新加载').dispatch('click'), '放弃未保存的方案修改？', true);
  assert.deepEqual(options(), ['Arcade']);
  assert.equal(button('导出草稿').hidden, true);
  assert.equal(button('导入方案').disabled, false);
  await edit('重命名方案…', 'Retained profile');
  await edit('复制方案…', 'Benched');
  const bench = list.value;
  await button('保存').dispatch('click');
  assert.equal(uploads[1][0], '/api/instances/1/keymap?revision=8');
  assert.equal(saved.revision, 9);
  assert.equal(saved.profiles[0].name, 'Retained profile');
  assert.equal(saved.activeProfileId, 'old');
  assert.equal(saved.enabled, true);
  select('old');
  select(bench);
  assert.equal(button('保存').disabled, true);
  await button('导出所选方案').dispatch('click');
  assert.deepEqual(downloads, ['/api/instances/1/keymap/export?profile=' + bench]);
  active.value = bench;
  active.onchange();
  await button('保存').dispatch('click');
  assert.equal(saved.activeProfileId, bench);
  assert.equal(saved.enabled, true);
  await main.close();
  assert.equal(main.closed, true);
});

test('vendor keymap previews an LD reference and confirms partial import', async () => {
  const requests = [];
  const r = { dialogs: [], errors: [], toasts: [] };
  const en = JSON.parse(await readFile(new URL('../internal/i18n/locales/en/web.json', import.meta.url), 'utf8'));
  let language = 'zh';
  let imported;
  let mumuCandidate;
  const { mod } = await load('keymap-vendor.js', {
    'api.js': { api: { post: async (route, body) => {
      requests.push([route, body]);
      const params = new URLSearchParams(route.split('?')[1]);
      const permitted = params.get('keyboardLayout') === 'us-qwerty';
      if (route.startsWith('/api/keymap/vendor-preview?')) {
        if (params.get('vendor') === 'mumu') {
          return { candidate: mumuCandidate, rows: [
            { row: 1, kind: 'Click', key: 'KeyA', supported: !!mumuCandidate, reason: 'unverified_behavior' },
          ] };
        }
        return { source: 'ldplayer', family: 'ldplayer-keyboard-mappings-json', partial: true,
          viewport: { width: 1280, height: 720, rotation: 0 },
          candidate: permitted ? { profiles: [{}] } : undefined,
          rows: [
            { row: 1, kind: 'ClassKeyboardCurve', key: 'Digit1', supported: permitted, reason: 'keyboard_layout_required' },
            { row: 2, kind: 'ClassKeyboardDisc', keys: ['KeyW', 'KeyS', 'KeyA', 'KeyD'], supported: permitted, reason: 'keyboard_layout_required' },
            { row: 3, kind: 'ClassKeyboardDisc', keys: ['KeyQ', 'KeyE', 'KeyZ', 'KeyC'], supported: false, reason: 'invalid_geometry' },
            { row: 4, kind: 'ClassKeyboardMacros', key: 'Space', supported: false, reason: 'unsupported_action',
              features: ['key_reference', 'key_release', 'multi_touch', 'unknown_feature'],
              references: [{ key: 'BracketLeft', row: 3 }, { key: 'Digit0' }] },
            { row: 5, kind: 'ClassKeyboardPoint', key: 'KeyD', supported: permitted, features: ['fixed_point'] },
            { row: 6, kind: 'ClassKeyboardMacros', key: 'KeyR', supported: false, reason: 'incompatible_retrigger', features: ['tap_sequence'] },
            { row: 7, kind: 'UnknownVendorAction', key: 'MouseBack', supported: false },
          ] };
      }
      return { revision: 12 };
    } } },
    'dom.js': { ...dom, h(tag, props, ...kids) {
      const el = h(tag, props, ...kids);
      if (tag === 'select') el.value = el.firstChild?.getAttribute('value') ?? '';
      return el;
    } },
    'i18n.js': { t: (text, vars) => (language === 'en' ? en[text] ?? text : text)
      .replace(/\{(\w+)\}/g, (token, name) => vars?.[name] ?? token), enumComma: () => '、' },
    'ui.js': dialogs(r),
  }, { Blob });
  mod.openVendorKeymapImport('/api/instances/1/keymap', 11, doc => { imported = doc; });
  const dialog = r.dialogs[0];
  const controls = all(dialog.options.body);
  const inputs = type => controls.filter(el => el.type === type);
  const [vendor, , , , , rotation] = controls.filter(el => el.tagName === 'SELECT');
  const { left: preview, ok: apply } = dialog.options.actions;
  assert.equal(vendor.value, 'ldplayer');
  assert.equal(rotation.value, '0');
  assert.deepEqual(rotation.childNodes.map(el => el.textContent), ['0°']);
  assert.equal(vendor.childNodes[1].textContent, 'MuMu（仅预览）');
  const file = inputs('file')[0];
  vendor.value = 'mumu';
  await vendor.dispatch('change');
  assert.equal(apply.hidden, true);
  assert.deepEqual(rotation.childNodes.map(el => el.textContent), ['选择方向', '0°', '90°', '180°', '270°']);
  rotation.value = '90';
  const [width, height] = inputs('number');
  width.value = '1280';
  height.value = '720';
  for (const input of [width, height]) input.validity = { valid: true };
  file.files = [Object.assign(new Blob(['fixture']), { name: 'mumu.json' })];
  await preview.dispatch('click');
  assert.equal(apply.hidden, true);
  assert.equal(apply.disabled, true);
  assert.ok(controls.some(el => el.textContent === '此 MuMu 方案仅可预览。'));
  await apply.dispatch('click');
  assert.equal(requests.length, 1);
  mumuCandidate = { profiles: [{}] };
  await preview.dispatch('click');
  assert.equal(apply.hidden, false);
  assert.equal(apply.disabled, false);
  requests.length = 0;
  vendor.value = 'ldplayer';
  await vendor.dispatch('change');
  assert.equal(rotation.value, '0');
  assert.equal(apply.hidden, false);
  assert.ok(controls.filter(el => el.tagName === 'LABEL' &&
    all(el).some(input => input.type === 'number')).every(el => el.hidden));
  assert.ok(file.hidden);
  let picked = false;
  file.click = () => { picked = true; };
  await controls.find(el => el.tagName === 'BUTTON' && el.textContent === '选择方案文件…').dispatch('click');
  assert.ok(picked);
  file.files = [Object.assign(new Blob(['fixture']), { name: 'profile.kmp' })];
  await file.dispatch('change');
  assert.ok(controls.some(el => el.textContent === 'profile.kmp'));
  await preview.dispatch('click');
  assert.equal(apply.disabled, true);
  assert.ok(controls.some(el => el.textContent.includes('源画面 1280 × 720')));
  const cells = () => all(dialog.options.body).filter(el => el.tagName === 'TD').map(el => el.textContent);
  for (const label of ['普通按键', '1', '方向盘', 'W、S、A、D', '空格', '固定点', '宏顺序点击', '未知操作', '鼠标后退键']) {
    assert.ok(cells().includes(label), label);
  }
  assert.ok(cells().includes('宏松键步骤、多指触控引用 [（第 3 项）、0'));
  assert.ok(cells().includes('运行时重按行为不兼容'));
  assert.ok(cells().includes('操作类型不受支持'));
  assert.ok(controls.some(el => el.textContent.includes('需确认美式 QWERTY 键盘布局')));
  assert.ok(controls.some(el => el.textContent.includes('摇杆中心或半径无效')));
  assert.equal(requests.length, 1);
  const [qwerty, partial] = inputs('checkbox');
  qwerty.checked = true;
  await inputs('file')[0].dispatch('change');
  assert.equal(qwerty.checked, false);
  qwerty.checked = true;
  await qwerty.dispatch('change');
  await preview.dispatch('click');
  assert.ok(cells().includes('可转换'));
  assert.equal(apply.disabled, true);
  await apply.dispatch('click');
  assert.equal(requests.length, 2);
  partial.checked = true;
  await partial.dispatch('change');
  await preview.dispatch('click');
  assert.equal(partial.checked, false);
  assert.equal(apply.disabled, true);
  partial.checked = true;
  await partial.dispatch('change');
  assert.equal(apply.disabled, false);
  await apply.dispatch('click');
  const [route, bytes] = requests[3];
  assert.equal(route, '/api/instances/1/keymap/import?vendor=ldplayer&rotation=0&keyboardLayout=us-qwerty&revision=11&allowPartial=1');
  assert.equal(bytes, requests[2][1]);
  assert.equal(await bytes.text(), 'fixture');
  assert.equal(imported.revision, 12);

  language = 'en';
  await preview.dispatch('click');
  assert.ok(cells().includes('Repeated presses during playback are incompatible'));
});

test('local vendor keymap stays scoped to the selected install and reviewed source', async () => {
  const r = { dialogs: [], errors: [], toasts: [] };
  const imports = [];
  const { mod } = await load('keymap-vendor.js', {
    'api.js': { api: {
      get: async route => {
        assert.equal(route.split('?')[0], '/api/keymap/vendor-sources');
        const params = new URLSearchParams(route.split('?')[1]);
        assert.equal(params.get('vendor'), 'ldplayer');
        const install = params.get('sourceInstall');
        if (!install) return ['a', 'b'].map(id => ({ id, path: `Fixture ${id}` }));
        if (!params.has('sourceIndex')) return [{ index: 2, name: `Instance ${install}` }];
        assert.equal(params.get('sourceIndex'), '2');
        return [{ id: `file-${install}`, name: 'org.example.game_1280x720.kmp', shared: true }];
      },
      post: async (route, body) => {
        assert.equal(body, undefined);
        const params = new URLSearchParams(route.split('?')[1]);
        assert.equal(params.get('sourceIndex'), '2');
        assert.equal(params.get('sourceFile'), `file-${params.get('sourceInstall')}`);
        if (route.startsWith('/api/keymap/vendor-preview?')) {
          return { source: 'ldplayer', candidate: { profiles: [{}] }, rows: [], sourceHash: `hash-${params.get('sourceInstall')}` };
        }
        assert.equal(params.get('sourceInstall'), 'b');
        assert.equal(params.get('sourceHash'), 'hash-b');
        assert.equal(params.get('revision'), '11');
        return { revision: 12 };
      },
    } },
    'dom.js': dom,
    'i18n.js': { t: text => text, enumComma: () => '、' },
    'ui.js': dialogs(r),
  });
  mod.openVendorKeymapImport('/api/instances/1/keymap', 11, doc => imports.push(doc));
  const { options } = r.dialogs[0];
  const controls = all(options.body);
  const [vendor, mode, install, instance, scheme, rotation] = controls.filter(el => el.tagName === 'SELECT');
  const choose = async (select, value) => { select.value = value; await select.dispatch('change'); };
  const { left: preview, ok: apply } = options.actions;
  await choose(vendor, 'ldplayer');
  await choose(mode, 'installed');
  await choose(rotation, '0');
  assert.deepEqual(install.childNodes.map(el => el.textContent), ['选择安装', 'Fixture a', 'Fixture b']);
  await choose(install, 'a');
  await choose(instance, '2');
  assert.equal(scheme.childNodes[1].getAttribute('value'), 'file-a');
  await choose(scheme, 'file-a');
  await preview.dispatch('click');
  assert.equal(apply.disabled, false);
  await choose(install, 'b');
  assert.equal(apply.disabled, true);
  assert.equal(scheme.value, '');
  await choose(instance, '2');
  assert.equal(scheme.childNodes[1].getAttribute('value'), 'file-b');
  await choose(scheme, 'file-b');
  await preview.dispatch('click');
  await apply.dispatch('click');
  assert.deepEqual(imports, [{ revision: 12 }]);
});
