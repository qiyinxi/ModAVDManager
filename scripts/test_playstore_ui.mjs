// Run: node --experimental-vm-modules --test scripts/test_playstore_ui.mjs
// The Google Play Store in the manager's page (ModAVD/ModAVD#125): the instance menu's 补全 / 移除, the question before
// the job, the way to the root's files when they are missing, 补全组件's option and 「使用我自己的文件」, and a create
// without the store. Runs the page's own modules, stubbing only their browser / HTTP neighbours.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

const base = new URL('../internal/ui/web/js/', import.meta.url);
const noop = () => {};
const turn = () => new Promise(resolve => setImmediate(resolve));
// values made inside the page's realm compared by their content
const plain = x => JSON.parse(JSON.stringify(x));
const turns = async (n = 6) => { for (let k = 0; k < n; k++) await turn(); };

// A small DOM: what h(), the dialogs and the form code touch.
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
    this.classList = {
      toggle: (name, on) => {
        const names = new Set(this.className.split(' ').filter(Boolean));
        if (on) names.add(name); else names.delete(name);
        this.className = [...names].join(' ');
      },
      add: name => this.classList.toggle(name, true),
      remove: name => this.classList.toggle(name, false),
    };
  }
  append(...kids) {
    for (const kid of kids.flat(Infinity)) if (kid != null && kid !== false && kid !== '') this.childNodes.push(kid);
  }
  replaceChildren(...kids) { this.childNodes = []; this.append(...kids); }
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
  querySelector(selector) { return all(this).find(x => selector.startsWith('#') ? x.id === selector.slice(1) : x.tagName.toLowerCase() === selector) || null; }
  focus() {}
  click() { this.clicked = (this.clicked || 0) + 1; }
}
const all = root => root.childNodes.flatMap(x => x instanceof Element ? [x, ...all(x)] : []);
const byText = (root, text) => all(root).find(x => x.tagName === 'BUTTON' && x.textContent.includes(text));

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
  ibtn: (ic, text, fn) => h('button', { onclick: fn, 'aria-label': text }), add: noop, hydrateIcons: noop,
  // dom.js's keyed on this small DOM: the rows made once, patched every time, in the items' order
  keyed: (parent, rows, items, key, make, upd) => {
    const seen = new Set();
    const els = [];
    for (const it of items) {
      const k = key(it);
      if (!rows.has(k)) rows.set(k, make(it));
      const row = rows.get(k);
      upd(row, it);
      seen.add(k);
      els.push(row.el);
    }
    for (const k of [...rows.keys()]) if (!seen.has(k)) rows.delete(k);
    parent.replaceChildren(...els);
  },
  attr: (el, key, value) => value == null || value === false ? el.removeAttribute(key) : el.setAttribute(key, value),
  setText: (el, text) => { el.textContent = text == null ? '' : text; },
  showError: (el, e) => { el.textContent = e.message + (e.advice ? ' / ' + e.advice : ''); el.hidden = false; },
};

// load(entry, stubs): the page module entry with every module named in stubs replaced (the others are the real ones).
async function load(entry, stubs, context = {}) {
  const ctx = vm.createContext({ requestAnimationFrame: noop, setTimeout, clearTimeout, FormData, File, URLSearchParams, console, ...context });
  const cache = new Map();
  const sources = new Map(); // name -> the file's text (a promise), read once
  async function get(name) {
    if (cache.has(name)) return cache.get(name);
    const values = typeof stubs[name] === 'function' ? stubs[name](cache) : stubs[name];
    const extra = name === 'cards.js' ? '\nexport { menuItems };' : '';
    let text = '';
    if (!values) {
      if (!sources.has(name)) sources.set(name, readFile(new URL(name, base), 'utf8'));
      text = await sources.get(name);
      // two modules importing this one while its file was read: one instance (the page's S is shared that way)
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

// ---- the instance menu (cards.js)

async function menuFor(inst, jobs = []) {
  const calls = [];
  const m = await load('cards.js', {
    'api.js': { api: {} },
    'dom.js': dom,
    'format.js': Object.fromEntries(['label', 'ownTitle', 'defaultName', 'uptime', 'stripInst', 'pct', 'cfgText', 'quoted', 'dur', 'diskCompactText', 'playStoreText', 'gles32Text', 'ksuText'].map(k => [k, noop])),
    'ui.js': { toast: noop, toastError: noop, copyText: noop, openMenu: noop },
    'forms.js': { openSettings: noop, openDelete: noop },
    'proxy.js': { openProxy: noop, markOf: noop },
    'viewer.js': { openViewer: noop, openLogs: noop },
    'panels.js': { openActivity: noop, runCheck: noop },
    'playstore.js': { openPlayStore: (i, action) => calls.push([i, action]), openGSFID: i => calls.push([i, 'gsfid']) },
    'kernelsu.js': { openKernelSU: noop, openKernelSUModules: noop },
    'gles32.js': { openGLES32: noop, GLES32_NOTE: '' },
  });
  for (const j of jobs) m.S.jobs.set(j.id, j);
  const items = m.mod.menuItems({ i: 3, inst: { index: 3, status: 'offline', running: false, initialized: true, bridge: 'installed', ...inst } }).filter(Boolean);
  const named = label => items.find(x => x.label === label);
  return { items, calls, named, store: items.find(x => /Google Play 商店/.test(x.label || '')) };
}

test('an instance without the store offers 补全 Google Play 商店, which asks playstore.js to install', async () => {
  const { items, store, calls } = await menuFor({});
  assert.equal(items.filter(x => /Google Play 商店/.test(x.label || '')).length, 1);
  assert.equal(store.label, '补全 Google Play 商店…');
  assert.ok(!store.disabled);
  store.run();
  assert.deepEqual(calls, [[3, 'install']]);
});

test('an instance with the store offers 移除 Google Play 商店 instead', async () => {
  const { store, calls } = await menuFor({ play_store: true, status: 'online', running: true });
  assert.equal(store.label, '移除 Google Play 商店…');
  assert.ok(!store.disabled);
  store.run();
  assert.deepEqual(calls, [[3, 'uninstall']]);
});

test('without the execution bridge 补全 is off and says why; removing still works', async () => {
  const off = await menuFor({ bridge: 'off' });
  assert.ok(off.store.disabled);
  assert.equal(off.store.hint, '要执行桥');
  const had = await menuFor({ bridge: 'off', play_store: true });
  assert.ok(!had.store.disabled);
});

test('with the store 复制 GSF ID reads it from the running instance; off it waits for a boot', async () => {
  const on = await menuFor({ play_store: true, status: 'online', running: true });
  const gsf = on.named('复制 GSF ID');
  assert.ok(gsf && !gsf.disabled);
  assert.equal(on.items.indexOf(gsf), on.items.indexOf(on.named('移除 Google Play 商店…')) + 1);
  gsf.run();
  assert.deepEqual(on.calls, [[3, 'gsfid']]);
  const off = await menuFor({ play_store: true });
  assert.ok(off.named('复制 GSF ID').disabled);
  assert.equal(off.named('复制 GSF ID').hint, '开机后可用');
  const busy = await menuFor({ play_store: true, status: 'online', running: true }, [{ id: 'j9', kind: 'install', index: 3, state: 'running' }]);
  assert.ok(busy.named('复制 GSF ID').disabled);
  const none = await menuFor({ status: 'online', running: true });
  assert.equal(none.named('复制 GSF ID'), undefined);
});

test('after an install that failed half way (partial) both 补全 and 移除 are offered', async () => {
  const { items, named, calls } = await menuFor({ play_store_partial: true });
  assert.deepEqual(plain(items.filter(x => /Google Play 商店/.test(x.label || '')).map(x => x.label)), ['补全 Google Play 商店…', '移除 Google Play 商店…']);
  assert.ok(!named('补全 Google Play 商店…').disabled && !named('移除 Google Play 商店…').disabled);
  assert.equal(named('复制 GSF ID'), undefined);
  named('移除 Google Play 商店…').run();
  assert.deepEqual(calls, [[3, 'uninstall']]);
  const noBridge = await menuFor({ play_store_partial: true, bridge: 'off' });
  assert.ok(noBridge.named('补全 Google Play 商店…').disabled);
  assert.ok(!noBridge.named('移除 Google Play 商店…').disabled);
});

test('the store items wait while the instance is being created, set up or busy with a job', async () => {
  for (const [inst, jobs] of [[{ status: 'creating', running: true }, []], [{ status: 'create_failed' }, []],
    [{}, [{ id: 'j9', kind: 'disk-compact', index: 3, state: 'running' }]],
    [{ play_store: true, status: 'online', running: true }, [{ id: 'j8', kind: 'playstore-uninstall', index: 3, state: 'running' }]]]) {
    const { store } = await menuFor(inst, jobs);
    assert.ok(store.disabled, JSON.stringify(inst));
  }
});

// ---- the question and the way to the files (playstore.js)

async function playstore({ components, loaded, gsfid } = {}) {
  const r = { dialogs: [], toasts: [], errors: [], targets: [], posts: [], gets: [], copied: [], loads: 0 };
  let S;
  const m = await load('playstore.js', {
    'dom.js': dom,
    'api.js': { api: { get: async path => { r.gets.push(path); if (gsfid instanceof Error) throw gsfid; return gsfid; } } },
    'ui.js': {
      openDialog: o => {
        const ctl = { options: o, onClose: [], closed: false, close() { if (!this.closed) { this.closed = true; for (const fn of this.onClose) fn(); } } };
        r.dialogs.push(ctl);
        return ctl;
      },
      toast: t => r.toasts.push(t), toastError: e => r.errors.push(e),
      copyText: async t => { r.copied.push(t); return true; },
    },
    'diagnostics.js': { loadDiagnostics: async () => { r.loads++; if (loaded) S.components = loaded; } },
    'panels.js': { openComponents: target => r.targets.push(target) },
    'actions.js': { playStore: (i, action, onErr) => r.posts.push({ i, action, onErr }) },
  });
  S = m.S;
  S.list = { instances: [{ index: 3, name: 'mas_3', title: '明日方舟', status: 'online', running: true }] };
  S.components = components ?? null;
  return Object.assign(r, { open: m.mod.openPlayStore, gsf: m.mod.openGSFID, S });
}
const files = ready => ({ play_store: { ready, source: ready ? 'download' : '', files: [] } });

test('补全 without the root\'s five files goes to the store block under 组件 and starts nothing', async () => {
  const p = await playstore({ components: files(false) });
  await p.open(3, 'install');
  assert.equal(p.dialogs.length, 0);
  assert.equal(p.posts.length, 0);
  assert.deepEqual(p.targets, ['playStore']);
  assert.match(p.toasts[0].title, /先补全 Google Play 商店服务/);
});

test('补全 reads the files\' state first (the page may not have it, or an old one)', async () => {
  const p = await playstore({ components: null, loaded: files(true) });
  await p.open(3, 'install');
  assert.equal(p.loads, 1);
  assert.equal(p.dialogs.length, 1);
});

test('补全 asks first, says it boots cold, and only then starts the job', async () => {
  const p = await playstore({ components: files(true) });
  await p.open(3, 'install');
  const d = p.dialogs[0];
  assert.equal(d.options.title, '补全 Google Play 商店？');
  assert.match(d.options.body.textContent, /冷启动一次/);
  assert.match(d.options.body.textContent, /会先关机/); // it is running
  assert.equal(p.posts.length, 0);
  await p.open(3, 'install'); // a second click while it asks opens nothing more
  assert.equal(p.dialogs.length, 1);
  d.options.onSubmit();
  assert.equal(d.closed, true);
  assert.equal(p.posts.length, 1);
  assert.equal(p.posts[0].action, 'install');
});

test('the server saying the files are missing leads to them; other refusals are a toast', async () => {
  const p = await playstore({ components: files(true) });
  await p.open(3, 'install');
  p.dialogs[0].options.onSubmit();
  const onErr = p.posts[0].onErr;
  onErr({ code: 'not_ready', message: '没有五个文件', details: { reason: 'playstore_files_missing' } });
  assert.deepEqual(p.targets, ['playStore']);
  assert.equal(p.errors.length, 0);
  const noBridge = { code: 'not_ready', message: '没有执行桥', details: { reason: 'no_bridge' } };
  onErr(noBridge);
  assert.deepEqual(p.errors, [noBridge]);
  assert.equal(p.targets.length, 1);
});

test('移除 asks with its own words and does not need the files', async () => {
  const p = await playstore({ components: files(false) });
  await p.open(3, 'uninstall');
  assert.equal(p.targets.length, 0);
  const d = p.dialogs[0];
  assert.equal(d.options.title, '移除 Google Play 商店？');
  assert.match(d.options.body.textContent, /换回系统原来的占位应用/);
  d.options.onSubmit();
  assert.equal(p.posts[0].action, 'uninstall');
});

test('复制 GSF ID copies the decimal ID and shows both spellings with where to register them', async () => {
  const p = await playstore({ gsfid: { index: 3, decimal: '3881793548573364239', hex: '35dee6aa721e500f' } });
  await p.gsf(3);
  assert.deepEqual(p.gets, ['/api/instances/3/playstore-gsfid']);
  assert.deepEqual(p.copied, ['3881793548573364239']);
  const d = p.dialogs[0];
  const text = d.options.body.textContent;
  for (const want of ['已把十进制的 GSF ID 复制到剪贴板', '3881793548573364239', '35dee6aa721e500f', 'https://www.google.com/android/uncertified/', '关机再开机']) {
    assert.ok(text.includes(want), want);
  }
  assert.match(d.options.sub, /「明日方舟」/);
  // each spelling (and the page's address) has its own copy button
  const copies = all(d.options.body).filter(x => /^复制/.test(x.getAttribute('aria-label') || ''));
  assert.equal(copies.length, 3);
  await copies[1].dispatch('click');
  assert.equal(p.copied.at(-1), '35dee6aa721e500f');
  await d.options.actions.ok.dispatch('click');
  assert.equal(d.closed, true);
});

test('复制 GSF ID without an ID yet says to wait online; other errors are the usual toast', async () => {
  const none = Object.assign(new Error('实例 3 还没有 GSF ID'), { code: 'not_ready', details: { reason: 'no_gsf_id' } });
  const p = await playstore({ gsfid: none });
  await p.gsf(3);
  assert.equal(p.dialogs.length, 0);
  assert.equal(p.copied.length, 0);
  assert.equal(p.toasts[0].tone, 'info');
  assert.match(p.toasts[0].title, /还没有 GSF ID/);
  assert.match(p.toasts[0].text, /等一两分钟/);
  assert.equal(p.errors.length, 0);
  const off = Object.assign(new Error('实例 3 没有开机'), { code: 'busy', details: {} });
  const q = await playstore({ gsfid: off });
  await q.gsf(3);
  assert.deepEqual(q.errors, [off]);
  assert.equal(q.dialogs.length, 0);
});

// ---- the jobs (actions.js)

async function actions(post) {
  const r = { toasts: [], requests: [] };
  const m = await load('actions.js', {
    'api.js': { api: {
      post: async (path, body) => { r.requests.push(['POST', path, body]); return post ? post(path) : { id: 'j5', kind: 'playstore-install', index: 3, state: 'running' }; },
      get: async path => { r.requests.push(['GET', path]); return { root: 'X', components: [], play_store: { ready: true } }; },
    } },
    'ui.js': { toast: t => r.toasts.push(t), toastError: e => r.toasts.push({ error: e }), copyText: noop },
    'panels.js': { openActivity: noop, runCheck: noop },
  });
  m.S.list = { instances: [{ index: 3, name: 'mas_3', title: 'mas_3' }] };
  return { ...r, A: m.mod, S: m.S };
}

test('补全 and 移除 post an empty body to their endpoints and watch the job', async () => {
  const a = await actions();
  await a.A.playStore(3, 'install', noop);
  await a.A.playStore(3, 'uninstall', noop);
  assert.deepEqual(plain(a.requests.map(x => x.slice(0, 3))), [['POST', '/api/instances/3/playstore-install', {}], ['POST', '/api/instances/3/playstore-uninstall', {}]]);
  assert.ok(a.S.watch.has('j5'));
});

test('a refusal before the job goes to the caller\'s handler, not the generic toast', async () => {
  const a = await actions(() => { throw Object.assign(new Error('没有五个文件'), { details: { reason: 'playstore_files_missing' } }); });
  const seen = [];
  await a.A.playStore(3, 'install', e => seen.push(e.details.reason));
  assert.deepEqual(seen, ['playstore_files_missing']);
  assert.equal(a.toasts.length, 0);
});

test('a refused import says what to give instead; the server\'s own advice wins', async () => {
  const a = await actions();
  assert.match(a.A.importAdvice({ code: 'components_rejected', details: { reason: 'mismatch' } }), /重新下载/);
  assert.match(a.A.importAdvice({ code: 'components_rejected', details: { reason: 'unknown_file' } }), /x86_64-34_r14\.zip/);
  assert.equal(a.A.importAdvice({ code: 'components_rejected', advice: '把五个文件一起给出', details: { reason: 'incomplete' } }), '把五个文件一起给出');
  a.S.watch.add('j7');
  a.A.onJob({ id: 'j7', kind: 'playstore-import', index: -1, state: 'running', created_at: '' });
  a.A.onJob({ id: 'j7', kind: 'playstore-import', index: -1, state: 'failed', created_at: '', error: { code: 'components_rejected', message: 'a.apk 的 SHA-256 对不上', advice: '', details: { reason: 'mismatch' } } });
  assert.equal(a.toasts[0].tone, 'err');
  assert.match(a.toasts[0].title, /导入 Google Play 商店的文件没有成功/);
  assert.match(a.toasts[0].advice, /重新下载/);
  await turns();
  assert.ok(a.requests.some(x => x[1] === '/api/components'), 'the store state is read again');
});

test('a finished install says the instance booted cold and what the store needs next', async () => {
  const a = await actions();
  a.S.watch.add('j6');
  a.A.onJob({ id: 'j6', kind: 'playstore-install', index: 3, state: 'running', created_at: '' });
  a.A.onJob({ id: 'j6', kind: 'playstore-install', index: 3, state: 'done', created_at: '',
    result: { index: 3, action: 'install', state: 'installed', installed: true, restarted: true, stopped: false, warnings: [] } });
  assert.match(a.toasts[0].title, /已补全 Google Play 商店/);
  assert.match(a.toasts[0].text, /冷启动过一次/);
  // it points at 复制 GSF ID and the page, not at the documentation's script (instances it installs have none)
  assert.match(a.toasts[0].text, /「复制 GSF ID」/);
  assert.match(a.toasts[0].text, /https:\/\/www\.google\.com\/android\/uncertified\//);
  assert.doesNotMatch(a.toasts[0].text, /文档/);
});

// ---- 补全组件's option and 使用我自己的文件 (diagnostics.js)

async function diagnostics({ store = false, get } = {}) {
  const r = { posts: [], puts: [], dialogs: [], toasts: [], jobs: [] };
  const m = await load('diagnostics.js', {
    'dom.js': dom,
    'api.js': { api: {
      get: async path => get?.(path) ?? (path.startsWith('/api/components/license') ? { license: 'TERMS', license_source: 'mock', license_sha256: 'ab'.repeat(32) }
        : path === '/api/components' ? { root: 'X', components: [], play_store: { ready: store, source: store ? 'import' : '', version: store ? '14' : '', files: [] } } : {}),
      post: async (path, body) => { r.posts.push({ path, body }); return { id: 'j' + r.posts.length, kind: path.endsWith('fetch') ? 'components' : 'playstore-import', index: -1, state: 'running' }; },
      put: async (path, body) => { r.puts.push({ path, body }); return {}; },
    } },
    'ui.js': {
      openDialog: o => {
        const ctl = { options: o, onClose: [], closed: false, close() { if (!this.closed) { this.closed = true; for (const fn of this.onClose) fn(); } } };
        r.dialogs.push(ctl);
        return ctl;
      },
      toast: t => r.toasts.push(t), toastError: noop, copyText: noop,
    },
    'panels.js': {},
    'actions.js': { onJob: j => r.jobs.push(j), notifyJob: noop, cancelJob: noop, importAdvice: e => e.advice || '' },
  });
  return { ...r, D: m.mod, S: m.S };
}
const file = (name, size = 3) => new File(['x'.repeat(size)], name);

test('使用我自己的文件 sends each picked file as a "file" part and watches the import', async () => {
  const d = await diagnostics();
  const j = await d.D.importPlayStore([file('x86_64-34_r14.zip'), file('Phonesky.apk')]);
  assert.equal(d.posts.length, 1);
  assert.equal(d.posts[0].path, '/api/components/import-playstore');
  assert.ok(d.posts[0].body instanceof FormData);
  assert.deepEqual(d.posts[0].body.getAll('file').map(f => f.name), ['x86_64-34_r14.zip', 'Phonesky.apk']);
  assert.equal(j.kind, 'playstore-import');
  assert.ok(d.S.watch.has(j.id));
});

test('an import the server would refuse anyway is stopped before the upload', async () => {
  const d = await diagnostics();
  await assert.rejects(d.D.importPlayStore(Array.from({ length: 9 }, (_, k) => file(`f${k}.apk`))), /最多选 8 个/);
  await assert.rejects(d.D.importPlayStore([file('Phonesky.apk'), file('empty.apk', 0)]), /empty\.apk 是空文件/);
  d.S.jobs.set('j1', { id: 'j1', kind: 'components', index: -1, state: 'running', created_at: '' });
  await assert.rejects(d.D.importPlayStore([file('Phonesky.apk')]), /正在补全或导入/);
  assert.equal(d.posts.length, 0);
});

test('the option is off unless asked for, and moot once the files are there', async () => {
  const d = await diagnostics();
  assert.equal(d.D.storeBox('fetch', false).wanted(), false);
  const on = d.D.storeBox('fetch', true);
  assert.equal(on.wanted(), true);
  d.S.components = { play_store: { ready: true, source: 'download', version: '14' } };
  d.D.fillStoreBox(on);
  assert.equal(on.wanted(), false);
  assert.equal(on.choose.hidden, true);
  assert.match(on.state.textContent, /已就绪（从 Google 官方下载，r14）/);
});

test('组件 block: the download and import note is for the box with nothing yet, ready says it once', async () => {
  const d = await diagnostics();
  d.S.components = { play_store: { ready: false, download_bytes: 1510752654 } };
  const b = d.D.storeBox('check');
  assert.equal(b.note.hidden, false);
  assert.match(b.note.textContent, /从 Google 官方下载 Google Play 版系统镜像/);
  assert.match(b.note.textContent, /新建的实例不带商店/);
  assert.equal(b.state.hidden, true);

  d.S.components = { play_store: { ready: true, source: 'download', version: '14' } };
  d.D.fillStoreBox(b);
  assert.equal(b.note.hidden, true);
  assert.equal(b.state.hidden, false);
  assert.match(b.state.textContent, /已就绪（从 Google 官方下载，r14）/);
  const shown = [b.state, b.note].filter(x => !x.hidden).map(x => x.textContent).join('\n');
  assert.equal(shown.split('新建的实例不带商店').length - 1, 1, 'the install note once');
  assert.doesNotMatch(shown, /从 Google 官方下载 Google Play 版系统镜像|导入 x86_64/);

  // back to nothing (the files removed): the note comes back
  d.S.components = { play_store: { ready: false } };
  d.D.fillStoreBox(b);
  assert.equal(b.note.hidden, false);
});

// ModAVD/ModAVD#381: a row of 可选组件 that unfolds (fold.js), its name and pill folded; it unfolds by itself when
// its own import starts, so the progress is in sight
test('组件 block: one folding row, folded to start with; its own import unfolds it and its pill says so', async () => {
  const d = await diagnostics();
  d.S.components = { play_store: { ready: false } };
  const b = d.D.storeBox('check');
  assert.equal(b.el.tagName, 'DETAILS');
  assert.match(b.el.className, /^fold\b/);
  assert.equal(b.sum, b.el.childNodes[0]);
  assert.equal(b.sum.textContent, 'Google Play 商店服务没有');
  assert.ok(!b.el.open);
  assert.equal(all(b.el).filter(x => x.tagName === 'DETAILS').length, 0);
  d.S.jobs.set('j5', { id: 'j5', kind: 'playstore-import', index: -1, state: 'running', created_at: '' });
  d.D.fillStoreBox(b);
  assert.equal(b.el.open, true);
  assert.equal(b.pill.textContent, '进行中');
  assert.match(b.pill.className, /tone-warn/);
  // folded by hand while it runs, it stays folded
  b.el.open = false;
  d.D.fillStoreBox(b);
  assert.equal(b.el.open, false);
  d.S.jobs.set('j5', { id: 'j5', kind: 'playstore-import', index: -1, state: 'done', created_at: '' });
  d.D.fillStoreBox(b);
  assert.equal(b.pill.textContent, '没有');
});

async function agreeIn(d) {
  d.D.openComponentFetch({ playStore: true });
  await turns();
  const dlg = d.dialogs[0];
  await dlg.options.actions.ok.dispatch('click');
  await turns();
  return d.posts.find(x => x.path === '/api/components/fetch');
}

test('补全组件 with the option ticked and no files of the user\'s own fetches the store along', async () => {
  const d = await diagnostics();
  const fetch = await agreeIn(d);
  assert.equal(fetch.body.accept_license, true);
  assert.equal(fetch.body.play_store, true);
});

test('补全组件 leaves the store out when it is not ticked or its files are there already', async () => {
  const d = await diagnostics();
  d.D.openComponentFetch();
  await turns();
  await d.dialogs[0].options.actions.ok.dispatch('click');
  await turns();
  assert.equal('play_store' in d.posts.find(x => x.path === '/api/components/fetch').body, false);
  const ready = await diagnostics({ store: true });
  assert.equal('play_store' in (await agreeIn(ready)).body, false);
});

test('补全组件 waits while an import of the store\'s files runs', async () => {
  const d = await diagnostics();
  d.D.openComponentFetch({ playStore: true });
  await turns();
  d.S.jobs.set('j3', { id: 'j3', kind: 'playstore-import', index: -1, state: 'running', created_at: '' });
  await d.dialogs[0].options.actions.ok.dispatch('click');
  await turns();
  assert.equal(d.posts.length, 0);
  assert.match(d.dialogs[0].options.body.textContent, /正在导入 Google Play 商店的文件/);
});

// ---- 新建 without the store (forms.js)

test('新建 has no Google Play Store choice and never sends play_store', async () => {
  const posts = [];
  const dialogs = [];
  const m = await load('forms.js', {
    'dom.js': dom,
    'api.js': { api: { post: async (path, body) => { posts.push({ path, body }); return { id: 'j1', kind: 'create', index: 0, state: 'running' }; } } },
    'ui.js': {
      openDialog: o => {
        const form = h('form', null, o.body, o.actions?.ok);
        const inputs = all(form).filter(x => x.tagName === 'INPUT');
        form.elements = {};
        for (const name of new Set(inputs.filter(x => x.name).map(x => x.name))) {
          Object.defineProperty(form.elements, name, { get: () => ({ value: inputs.find(x => x.name === name && x.checked)?.value ?? '' }) });
        }
        const ctl = { form, options: o, onClose: [], close() { this.closed = true; } };
        dialogs.push(ctl);
        return ctl;
      },
      toast: noop,
    },
    'actions.js': { onJob: noop, copy: noop, openFolder: noop, stop: noop },
  });
  m.S.list = { instances: [], port_base: 20000 };
  m.mod.openCreate();
  const form = dialogs[0].form;
  assert.equal(all(form).filter(x => x.type === 'checkbox').length, 0);
  assert.doesNotMatch(dialogs[0].options.body.textContent, /Google Play/);
  form.querySelector('#c-disk').value = '64';
  await dialogs[0].options.onSubmit();
  await turns();
  assert.equal(posts.length, 1);
  assert.equal(posts[0].path, '/api/instances');
  assert.equal('play_store' in posts[0].body, false);
});

// ---- 导出日志 (ModAVD/ModAVD#466): actual ZIP size

test('a package over 25 MB says to tick fewer instances or drop mas and crash', async () => {
  for (const [bytes, warned] of [[30 * 2 ** 20, true], [25 * 2 ** 20, false], [undefined, false]]) {
    const d = await diagnostics({ get: path => path === '/api/diag/recent-instances' ? { instances: [] } : undefined });
    const zipSize = bytes == null ? undefined : `${bytes / 2 ** 20} MB`;
    d.S.jobs.set('c1', { id: 'c1', kind: 'collect-info', index: -1, state: 'done', created_at: '',
      result: { zip_path: 'X\\a.zip', zip_bytes: bytes, zip_size: zipSize, privacy_note: 'note' } });
    const panel = d.D.createExportPanel();
    await turns();
    const text = panel.body.textContent;
    assert.equal(/超过 GitHub Issue 附件上限 25 MB/.test(text), warned, String(bytes));
    assert.doesNotMatch(text, /预计约|压缩前/);
    if (zipSize) assert.ok(text.includes(zipSize));
    assert.doesNotMatch(text, /收集问题信息/);
    panel.dispose();
  }
});

// ---- 导出日志: the instances, named as the cards name them, folded to a line of what is ticked

const INSTANCES = [
  { index: 0, name: 'mas_0', title: 'e2e-a', running: true },
  { index: 1, name: 'mas_1', title: '', running: true },
  { index: 2, name: 'mas_2', title: '明日方舟', running: false },
  { index: 3, name: 'mas_3', title: 'mas_3', running: false },
  { index: 4, name: 'mas_4', title: '终末地', running: false },
];

async function exportPanel(instances = INSTANCES, S = {}) {
  const d = await diagnostics({ get: path => path === '/api/diag/recent-instances' ? { instances: [] } : undefined });
  d.S.list = { instances };
  Object.assign(d.S, S);
  const panel = d.D.createExportPanel();
  await turns();
  const parts = {
    panel,
    pick: all(panel.body).find(x => x.tagName === 'DETAILS'),
    head: all(panel.body).find(x => x.tagName === 'SUMMARY'),
    boxes: all(panel.body).filter(x => x.type === 'checkbox'),
    rows: all(panel.body).filter(x => x.tagName === 'LABEL'),
  };
  parts.line = () => parts.head.textContent;
  parts.tick = async (indexes) => {
    for (const box of parts.boxes) {
      box.checked = indexes.includes(parts.boxes.indexOf(box));
      await box.dispatch('change');
    }
  };
  return parts;
}

test('the instance line says which instances are ticked: all, their names, a few and the count, or none', async () => {
  const names = ['A', 'B', 'C', 'D', 'E'];
  const d = await diagnostics();
  assert.equal(d.D.instanceSummary(names, 5), '全部 5 台');
  assert.equal(d.D.instanceSummary(['A', 'B'], 5), 'A、B');
  assert.equal(d.D.instanceSummary(['A', 'B', 'C'], 5), 'A、B、C');
  assert.equal(d.D.instanceSummary(['A', 'B', 'C', 'D'], 5), 'A、B、C 等 4 台');
  assert.equal(d.D.instanceSummary([], 5), '不含实例');
  assert.equal(d.D.instanceSummary([], 0), '不含实例');
});

test('the export panel starts folded, on a line naming the running instances by the names the cards show', async () => {
  const p = await exportPanel();
  assert.ok(!p.pick.hidden);
  assert.ok(!p.pick.open);
  assert.equal(p.head.getAttribute('aria-expanded'), 'false');
  assert.equal(p.line(), 'e2e-a、emu-1');
  assert.deepEqual(p.rows.map(x => x.textContent), ['e2e-a', 'emu-1', '明日方舟', 'emu-3', '终末地']);
  assert.deepEqual(p.boxes.map(x => x.checked), [true, true, false, false, false]);
});

test('the file name and the number are only the hover text of an instance, never the label', async () => {
  const p = await exportPanel();
  assert.doesNotMatch(p.panel.body.textContent, /mas_/);
  assert.deepEqual(p.rows.map(x => x.getAttribute('title')), ['mas_0 · 编号 0', 'mas_1 · 编号 1', 'mas_2 · 编号 2', 'mas_3 · 编号 3', 'mas_4 · 编号 4']);
});

test('the line follows the ticks: all, a part by name, many as a few and a count, none', async () => {
  const p = await exportPanel();
  await p.tick([0, 1, 2, 3, 4]);
  assert.equal(p.line(), '全部 5 台');
  await p.tick([2, 4]);
  assert.equal(p.line(), '明日方舟、终末地');
  await p.tick([0, 1, 2, 4]);
  assert.equal(p.line(), 'e2e-a、emu-1、明日方舟 等 4 台');
  await p.tick([]);
  assert.equal(p.line(), '不含实例');
});

test('opening and closing the list does not change what is ticked, and aria-expanded follows', async () => {
  const p = await exportPanel();
  await p.tick([2, 3]);
  p.pick.open = true;
  await p.pick.dispatch('toggle');
  assert.equal(p.head.getAttribute('aria-expanded'), 'true');
  assert.deepEqual(p.boxes.map(x => x.checked), [false, false, true, true, false]);
  assert.equal(p.line(), '明日方舟、emu-3');
  p.pick.open = false;
  await p.pick.dispatch('toggle');
  assert.equal(p.head.getAttribute('aria-expanded'), 'false');
  assert.deepEqual(p.boxes.map(x => x.checked), [false, false, true, true, false]);
  assert.equal(p.line(), '明日方舟、emu-3');
});

test('the export picker changes its selection summary without displaying a pre-compression estimate', async () => {
  const d = await diagnostics({ get: path => path === '/api/diag/recent-instances'
    ? { instances: [] } : undefined });
  d.S.list = { instances: INSTANCES.slice(0, 2) };
  const panel = d.D.createExportPanel();
  await turns();
  assert.doesNotMatch(panel.body.textContent, /勾选要导出的实例|即使不选实例/);
  assert.doesNotMatch(panel.body.textContent, /预计约|压缩前/);
  assert.match(panel.body.textContent, /全部 2 台/);
  const boxes = all(panel.body).filter(x => x.type === 'checkbox');
  boxes[1].checked = false;
  await boxes[1].dispatch('change');
  assert.doesNotMatch(panel.body.textContent, /预计约|压缩前/);
  assert.match(panel.body.textContent, /e2e-a/);
  panel.dispose();
});

test('without a readable instance list the panel says so and shows no list', async () => {
  const d = await diagnostics({ get: path => path === '/api/diag/recent-instances' ? { instances: [] } : undefined });
  d.S.list = null;
  d.S.loadError = new Error('x');
  const panel = d.D.createExportPanel();
  await turns();
  assert.match(panel.body.textContent, /实例列表读取失败，只导出电脑和组件信息。/);
  // the fold's list (fold.js in a .group of its own) is hidden whole
  assert.ok(all(panel.body).find(x => /\bexport-pick\b/.test(x.className)).hidden);
  panel.dispose();
});

test('the instance menu has 查看日志 but no 导出日志: logs are exported from 问题反馈 only', async () => {
  const { items } = await menuFor({});
  assert.ok(items.some(x => x.label === '查看日志'));
  assert.equal(items.some(x => /导出/.test(x.label || '')), false);
});
