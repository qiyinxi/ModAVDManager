// Run: node --experimental-vm-modules --test scripts/test_create_cancel.mjs
// Execute the actual card menu, settings and actions, stubbing only their browser / HTTP dependencies.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

async function harness() {
  const requests = [];
  const notices = [];
  const context = vm.createContext({ requestAnimationFrame() {} });
  const base = new URL('../internal/ui/web/js/', import.meta.url);
  const cache = new Map();
  const noop = () => {};
  const stubs = {
    'api.js': { api: { post: async (path, body) => {
      requests.push({ path, body });
      return { id: 'j2', kind: 'stop', state: 'running', index: 3 };
    } } },
    'dom.js': Object.fromEntries(['h', 'icon', 'btn', 'ibtn', 'keyed', 'setText', 'attr'].map(k => [k, noop])),
    'format.js': Object.fromEntries(['label', 'ownTitle', 'defaultName', 'uptime', 'stripInst', 'pct', 'cfgText', 'quoted', 'dur', 'diskCompactText', 'playStoreText', 'ksuText', 'gles32Text'].map(k => [k, noop])),
    'ui.js': { toast: notice => notices.push(notice), toastError: e => { throw e; }, copyText: noop, openMenu: noop },
    'forms.js': { openSettings: noop, openDelete: noop },
    'proxy.js': { openProxy: noop, markOf: noop },
    'viewer.js': { openViewer: noop, openLogs: noop },
    'panels.js': { openActivity: noop, runCheck: noop },
    'playstore.js': { openPlayStore: noop, openGSFID: noop },
    'kernelsu.js': { openKernelSU: noop, openKernelSUModules: noop },
    'gles32.js': { openGLES32: noop, GLES32_NOTE: '' },
  };
  async function load(name) {
    if (cache.has(name)) return cache.get(name);
    const values = stubs[name];
    const text = values ? '' : await readFile(new URL(name, base), 'utf8');
    // two modules importing this one while its file was read: one instance (the page's S is shared that way)
    if (cache.has(name)) return cache.get(name);
    const mod = values
      ? new vm.SyntheticModule(Object.keys(values), function() {
        for (const [k, v] of Object.entries(values)) this.setExport(k, v);
      }, { context })
      : new vm.SourceTextModule(text + (name === 'cards.js' ? '\nexport { menuItems };' : ''), { context });
    cache.set(name, mod);
    await mod.link(specifier => load(specifier.replace(/^\.\//, '')));
    return mod;
  }
  const cards = await load('cards.js');
  await cards.evaluate();
  const state = cache.get('store.js').namespace.S;
  return { cards: cards.namespace, actions: cache.get('actions.js').namespace, state, requests, notices };
}

test('a shutdown that canceled startup reports the shutdown cause', async () => {
  const h = await harness();
  const start = { kind: 'start', index: 3, state: 'canceled' };
  h.actions.notifyJob({ ...start, error: { message: '开机被关机打断', details: { reason: 'stopped' } } });
  h.actions.notifyJob(start);
  assert.equal(h.notices[0].text, '开机被关机打断');
  assert.match(h.notices[1].text, /继续开机/);
});

test('cancel creation started by another process requests explicit graceful interruption', async () => {
  const h = await harness();
  const menu = h.cards.menuItems({ i: 3, inst: { index: 3, status: 'creating', running: true } });
  await menu.find(x => x.label === '取消新建').run();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].path, '/api/instances/3/stop');
  assert.equal(h.requests[0].body.cancel_create, true);
  assert.notEqual(h.requests[0].body.force, true);
});

test('cancel this window creation cancels its own job', async () => {
  const h = await harness();
  h.state.jobs.set('j1', { id: 'j1', kind: 'create', index: 3, state: 'running' });
  const menu = h.cards.menuItems({ i: 3, inst: { index: 3, status: 'creating', running: true } });
  await menu.find(x => x.label === '取消新建').run();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].path, '/api/jobs/j1/cancel');
});

test('ordinary force stop does not opt into canceling creation', async () => {
  const h = await harness();
  const menu = h.cards.menuItems({ i: 3, inst: { index: 3, status: 'online', running: true } });
  await menu.find(x => x.label === '强制关机').run();
  assert.equal(h.requests[0].path, '/api/instances/3/stop');
  assert.equal(h.requests[0].body.force, true);
  assert.notEqual(h.requests[0].body.cancel_create, true);
});

// ModAVD/ModAVD#352: an instance that reads 关机中 only because its guest stopped answering and nobody stops it
// (closing_itself) may stay so for as long as its emulator hangs; 强制关机 stays open there. A stop that is running
// (ours, the command line's: no closing_itself) keeps it grey.
test('force stop stays open on an instance that is going down by itself or hangs', async () => {
  const h = await harness();
  const hung = { index: 3, status: 'starting', running: true, busy: 'stopping', closing_itself: true };
  const force = inst => h.cards.menuItems({ i: 3, inst }).find(x => x && x.label === '强制关机');
  assert.equal(force(hung).disabled, false);
  await force(hung).run();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].path, '/api/instances/3/stop');
  assert.equal(h.requests[0].body.force, true);
  // another process holds the stop lock: no closing_itself
  assert.equal(force({ ...hung, closing_itself: undefined }).disabled, true);
  // this page's own stop runs (or is being sent)
  h.state.jobs.set('j1', { id: 'j1', kind: 'stop', index: 3, state: 'running', created_at: '2026-12-02T10:00:00Z' });
  assert.equal(force(hung).disabled, true);
  h.state.jobs.clear();
  h.state.pending[3] = 'stop';
  assert.equal(force(hung).disabled, true);
  delete h.state.pending[3];
  // a start of this page is still running: a stop is accepted next to it
  h.state.jobs.set('j3', { id: 'j3', kind: 'start', index: 3, state: 'running', created_at: '2026-12-02T10:00:00Z' });
  assert.equal(force(hung).disabled, false);
  h.state.jobs.clear();
});

test('import-from-emulator menu entry only where the manager can import', async () => {
  const h = await harness();
  const item = () => h.cards.menuItems({ i: 3, inst: { index: 3, status: 'online', running: true } }).find(x => x && x.label === '从模拟器导入游戏…');
  assert.equal(item(), undefined);
  h.state.list = { instances: [] };
  assert.equal(item(), undefined);
  h.state.list = { instances: [], game_import_supported: true };
  assert.equal(item().disabled, false);
});

// Small browser boundary for the actual settings submit and card update paths. No emulator or network is used.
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
    for (const kid of kids.flat(Infinity)) if (kid != null && kid !== false) this.childNodes.push(kid);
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
  dispatch(type) { for (const fn of this.events.get(type) || []) fn(); }
  querySelector(selector) { return descendants(this).find(x => selector.startsWith('#') ? x.id === selector.slice(1) : x.tagName.toLowerCase() === selector) || null; }
  focus() {}
}

function descendants(root) {
  return root.childNodes.flatMap(x => x instanceof Element ? [x, ...descendants(x)] : []);
}

async function settingsHarness({ diagnostics = true, running = true, get, patch, config, bossKeys = { supported: true, taken: [] }, checkTaken = () => false, requestAnimationFrame = () => {}, markOf = () => null, openProxy = () => {}, openViewer = () => {}, start = () => {}, stop = () => {}, resumeCreate = () => {} } = {}) {
  const requests = [], dialogs = [], toasts = [], errors = [], activity = [];
  const noop = () => {};
  const h = (tag, props, ...kids) => {
    const el = new Element(tag);
    for (const [key, value] of Object.entries(props || {})) {
      if (key === 'checked') el.checked = !!value;
      else if (value == null || value === false) continue;
      else if (key === 'text') el.textContent = value;
      else if (key === 'value') el.value = value;
      else if (key.startsWith('on')) el.addEventListener(key.slice(2), value);
      else if (key === 'hidden') el.hidden = value;
      else el.setAttribute(key, value);
    }
    el.append(...kids);
    return el;
  };
  const openDialog = options => {
    const form = h('form', null, options.body, options.actions?.ok);
    const ctl = { form, options, busy: false, onClose: [], closed: false,
      close() { if (!this.closed) { this.closed = true; for (const fn of this.onClose) fn(); } },
    };
    dialogs.push(ctl);
    return ctl;
  };
  // what cards.js's initGrid touches, so that makeCard builds a whole card
  const context = vm.createContext({ requestAnimationFrame, setInterval: noop, addEventListener: noop,
    IntersectionObserver: class { observe() {} unobserve() {} },
    document: { visibilityState: 'hidden', addEventListener: noop, getElementById: () => h('input') } });
  const base = new URL('../internal/ui/web/js/', import.meta.url);
  const cache = new Map();
  let state;
  const stubs = {
    'api.js': { api: {
      get: async path => {
        // the boss key field asks once when the drawer opens; the diagnostics tests count only their own requests
        if (path === '/api/boss-keys') return bossKeys;
        requests.push({ method: 'GET', path });
        return get ? get() : { index: 3, files: 3, bytes: 6 * 2 ** 20 };
      },
      post: async (path, body) => {
        requests.push({ method: 'POST', path, body: JSON.parse(JSON.stringify(body)) });
        return { key: body.key, taken: checkTaken(body.key) };
      },
      patch: async (path, body) => {
        requests.push({ method: 'PATCH', path, body: JSON.parse(JSON.stringify(body)) });
        return patch ? patch(body) : {
          instance: { ...state.list.instances[0], diagnostics: body.diagnostics ?? diagnostics },
          applies_next_boot: running,
          diagnostics_cleanup: { files: 2, bytes: 4 * 2 ** 20 },
        };
      },
    } },
    'dom.js': { h, icon: () => h('svg'), btn: (cls, kids, fn, more) => h('button', { class: cls, onclick: fn, ...more }, kids),
      ibtn: (ic, text, fn) => h('button', { onclick: fn, 'aria-label': text }), keyed: noop,
      attr: (el, key, value) => value == null || value === false ? el.removeAttribute(key) : el.setAttribute(key, value),
      setText: (el, text) => { el.textContent = text; },
      showError: (el, error) => { el.textContent = error.message; el.hidden = false; errors.push(error); },
    },
    'ui.js': { openDialog, toast: value => toasts.push(value), openMenu: noop },
    'actions.js': { copy: noop, openFolder: noop, stop, start, resumeCreate, onJob: noop },
    'proxy.js': { openProxy, markOf },
    'viewer.js': { openViewer, openLogs: noop },
    // where 问题反馈 is opened at: [job, inst] (a task id; an instance number for a 新建失败 with no task)
    'panels.js': { openActivity: (job, inst) => activity.push([job ?? null, inst ?? null]) },
    'playstore.js': { openPlayStore: noop, openGSFID: noop },
    'kernelsu.js': { openKernelSU: noop, openKernelSUModules: noop },
    'gles32.js': { openGLES32: noop, GLES32_NOTE: '' },
  };
  async function load(name) {
    if (cache.has(name)) return cache.get(name);
    const values = stubs[name];
    const text = values ? '' : await readFile(new URL(name, base), 'utf8');
    // two modules importing this one while its file was read: one instance (the page's S is shared that way)
    if (cache.has(name)) return cache.get(name);
    const mod = values
      ? new vm.SyntheticModule(Object.keys(values), function() {
        for (const [key, value] of Object.entries(values)) this.setExport(key, value);
      }, { context })
      : new vm.SourceTextModule(text + (name === 'cards.js' ? '\nexport { makeCard, updateCard, menuItems, tick, cards };' : ''), { context });
    cache.set(name, mod);
    return mod;
  }
  const cards = await load('cards.js');
  await cards.link(specifier => load(specifier.replace(/^\.\//, '')));
  await cards.evaluate();
  state = cache.get('store.js').namespace.S;
  const inst = { index: 3, name: 'mas_3', title: 'mas_3', status: running ? 'online' : 'offline', running, initialized: true, diagnostics, boss_key: 'Ctrl+Alt+Shift+3',
    config: { memory_mb: 6144, cpu: 6, fps: 60, resolution: 1080, data_partition_gb: 64, ...config }, ports: {}, screencap: {} };
  state.list = { instances: [inst] };
  cache.get('forms.js').namespace.openSettings(3);
  const settings = dialogs[0];
  return { context, requests, dialogs, toasts, errors, activity, settings, state, inst, forms: cache.get('forms.js').namespace, update: cache.get('store.js').namespace.update,
    control: id => settings.form.querySelector('#' + id),
    // a keydown on the boss key field: { code, key, ctrlKey, altKey, shiftKey, metaKey }
    press(e) {
      const ev = { ctrlKey: false, altKey: false, shiftKey: false, metaKey: false, key: '', ...e, preventDefault() {}, stopPropagation() {} };
      for (const fn of this.control('s-bosskey').events.get('keydown') || []) fn(ev);
    },
    toggle(on) { this.control('s-diagnostics').checked = on; settings.form.dispatch('change'); },
    select(id, value) {
      const control = this.control(id);
      control.value = String(value);
      control.dispatch('change');
      settings.form.dispatch('change');
    },
    submit: () => settings.options.onSubmit(),
    // a card as the grid builds it (makeCard), then patched with inst
    makeCard(inst) {
      if (!this.gridReady) { cards.namespace.initGrid(h('div')); this.gridReady = true; }
      const c = cards.namespace.makeCard(inst.index);
      cards.namespace.updateCard(c, inst);
      return c;
    },
    cards: cards.namespace,
    setView: v => cards.namespace.setView(v),
    patchCard: (c, inst) => cards.namespace.updateCard(c, inst),
    cardsMap: () => cards.namespace.cards,
    tickCards: () => cards.namespace.tick(),
  };
}

const turn = () => new Promise(resolve => setImmediate(resolve));

test('settings has a diagnostic checkbox with limits, privacy and immediate application', async () => {
  const h = await settingsHarness();
  assert.deepEqual(descendants(h.settings.form).filter(x => x.type === 'checkbox').map(x => x.attrs.get('id')), ['s-keepalive', 's-diagnostics']);
  assert.equal(h.control('s-diagnostics').checked, true);
  const text = h.settings.options.body.textContent;
  for (const expected of ['历史日志上限 4 GiB', '客体内存最多增加 48 MiB', '账号信息', '仅保存在本机', '诊断设置立即生效']) assert.ok(text.includes(expected), text);
});

test('enabling diagnostics patches a boolean immediately without a deletion preview', async () => {
  const h = await settingsHarness({ diagnostics: false });
  h.toggle(true);
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { diagnostics: true } }]);
  assert.equal(h.state.list.instances[0].diagnostics, true);
  assert.match(h.toasts[0].text, /已开启，立即生效/);
  assert.doesNotMatch(h.toasts[0].title + h.toasts[0].text, /下次开机/);
});

// ModAVD/ModAVD#373: a drop-down like the other settings rows, off unless config says otherwise; a change patches the
// mode alone, for the next boot.
test('the sound drop-down offers three modes, is off by default and patches the mode', async () => {
  const h = await settingsHarness();
  const sound = h.control('s-sound');
  assert.equal(sound.tagName, 'SELECT');
  assert.deepEqual(optionValues(sound), ['always', 'window', 'off']);
  assert.equal(sound.value, 'off');
  const text = h.settings.options.body.textContent;
  for (const expected of ['声音', '一直开启', '只在带窗口时开启', '不开启', '下次开机生效', '多占一些 CPU', '无头开机']) assert.ok(text.includes(expected), text);
  h.select('s-sound', 'window');
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { sound: 'window' } }]);
});

test('the sound drop-down shows the saved mode', async () => {
  for (const [config, want] of [[{ sound: 'always' }, 'always'], [{ sound: 'window' }, 'window'], [{ sound: 'off' }, 'off'],
    [{}, 'off'], [{ sound: 'loud' }, 'off']]) {
    const h = await settingsHarness({ config });
    assert.equal(h.control('s-sound').value, want, JSON.stringify(config));
    await h.submit();
    assert.deepEqual(h.requests, [], JSON.stringify(config));
  }
  const h = await settingsHarness({ config: { sound: 'always' } });
  h.select('s-sound', 'off');
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { sound: 'off' } }]);
});

test('a title-bar rotation refreshes the open drawer and saving another edit keeps the new orientation', async () => {
  const h = await settingsHarness({ requestAnimationFrame: fn => fn() });
  h.select('s-memory_mb', 4096);
  h.state.list.instances = [{ ...h.inst, config: { ...h.inst.config, orientation: 'portrait' } }];
  h.update();
  assert.equal(h.control('s-orientation').value, 'portrait');
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { memory_mb: 4096 } }]);
});

test('the display hint names the title-bar rotate button only when the instance has a window', async () => {
  const h = await settingsHarness({ requestAnimationFrame: fn => fn() });
  assert.match(h.control('s-display-h').textContent, /标题栏/);
  h.state.list.instances = [{ ...h.inst, window: false }];
  h.update();
  assert.doesNotMatch(h.control('s-display-h').textContent, /标题栏/);
  assert.match(h.control('s-display-h').textContent, /下次开机生效/);
  h.state.list.instances = [{ ...h.inst, window: true }];
  h.update();
  assert.match(h.control('s-display-h').textContent, /标题栏/);
});

test('keep background apps defaults to off and sends a settings patch', async () => {
  const h = await settingsHarness();
  const control = h.control('s-keepalive');
  assert.equal(control.checked, false);
  control.checked = true;
  h.settings.form.dispatch('change');
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { app_keepalive: true } }]);
});

test('diagnostic save displays the external capture warning from its result', async () => {
  const h = await settingsHarness({ diagnostics: false, patch: async () => ({
    instance: { index: 3, diagnostics: true }, warnings: ['已有其它程序采集 logcat，诊断模式未接管宿主采集'],
  }) });
  h.toggle(true);
  await h.submit();
  assert.match(h.toasts[0].text, /未接管宿主采集/);
});

test('disabling waits for preview and confirmation, then reports actual cleanup', async () => {
  const h = await settingsHarness();
  h.toggle(false);
  const pending = h.submit();
  await turn();
  assert.deepEqual(h.requests, [{ method: 'GET', path: '/api/instances/3/diagnostics/preview' }]);
  assert.equal(h.control('s-diagnostics').disabled, true);
  const confirm = h.dialogs[1];
  assert.match(confirm.options.body.textContent, /3 个日志文件（6 MB）/);
  assert.equal(confirm.options.body.querySelector('#' + confirm.options.desc).textContent, confirm.options.body.textContent);
  await h.submit(); // a second Save must not start another preview or patch
  assert.equal(h.requests.length, 1);
  confirm.options.onSubmit();
  confirm.options.onSubmit(); // native dialog close has an animation; a second click must be harmless
  await pending;
  assert.deepEqual(h.requests[1], { method: 'PATCH', path: '/api/instances/3', body: { diagnostics: false } });
  assert.match(h.toasts[0].text, /已清理 2 个文件（4 MB）/);
  assert.doesNotMatch(h.toasts[0].text, /3 个|6 MB|下次开机/);
});

test('canceling diagnostic cleanup makes no patch and a retry gets a fresh preview', async () => {
  let previews = 0;
  const h = await settingsHarness({ get: () => ({ index: 3, files: ++previews, bytes: 0 }) });
  h.toggle(false);
  h.select('s-memory_mb', 4096);
  const first = h.submit();
  await turn();
  h.dialogs[1].close();
  await first;
  assert.equal(h.requests.filter(x => x.method === 'PATCH').length, 0);
  assert.equal(h.settings.closed, false);
  assert.equal(h.settings.busy, false);
  const retry = h.submit();
  await turn();
  assert.match(h.dialogs[2].options.body.textContent, /2 个日志文件/);
  h.dialogs[2].close();
  await retry;
  assert.equal(h.requests.filter(x => x.method === 'PATCH').length, 0);
  assert.equal(h.toasts.length, 0);
});

test('a failed or malformed preview never permits a diagnostic patch', async () => {
  for (const get of [() => { throw new Error('preview failed'); }, () => null, () => ({ index: 4, files: 1, bytes: 0 }),
    () => ({ index: 3, files: -1, bytes: 0 }), () => ({ index: 3, files: 1, bytes: -1 })]) {
    const h = await settingsHarness({ get });
    h.toggle(false);
    await h.submit();
    assert.equal(h.requests.length, 1);
    assert.equal(h.requests[0].method, 'GET');
    assert.equal(h.dialogs.length, 1);
    assert.equal(h.settings.closed, false);
    assert.equal(h.control('s-diagnostics').disabled, false);
    assert.equal(h.errors.length, 1);
  }
});

test('diagnostics and ordinary settings share one patch with separate application timing', async () => {
  const h = await settingsHarness();
  h.toggle(false);
  h.select('s-memory_mb', 4096);
  const pending = h.submit();
  await turn();
  h.dialogs[1].options.onSubmit();
  await pending;
  assert.deepEqual(h.requests[1].body, { diagnostics: false, memory_mb: 4096 });
  assert.match(h.toasts[0].text, /诊断模式已关闭.*其他设置在下次开机生效/);
});

test('ordinary settings omit diagnostics and keep the existing next-boot response', async () => {
  const h = await settingsHarness();
  h.select('s-memory_mb', 4096);
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { memory_mb: 4096 } }]);
  assert.equal(h.toasts[0].title, '已保存，下次开机生效');
});

test('closing settings while preview is pending cannot open confirmation or patch later', async () => {
  let finish;
  const h = await settingsHarness({ get: () => new Promise(resolve => { finish = resolve; }) });
  h.toggle(false);
  const pending = h.submit();
  await turn();
  h.settings.close();
  finish({ index: 3, files: 1, bytes: 0 });
  await pending;
  assert.equal(h.requests.length, 1);
  assert.equal(h.dialogs.length, 1);
  assert.equal(h.toasts.length, 0);
});

test('closing settings also cancels an open diagnostic confirmation without patching', async () => {
  const h = await settingsHarness();
  h.toggle(false);
  const pending = h.submit();
  await turn();
  h.settings.close();
  await pending;
  assert.equal(h.dialogs[1].closed, true);
  assert.equal(h.requests.length, 1);
  assert.equal(h.toasts.length, 0);
});

test('a failed diagnostic patch preserves settings and retries from a fresh preview', async () => {
  const h = await settingsHarness({ patch: () => { throw new Error('patch failed'); } });
  h.toggle(false);
  const pending = h.submit();
  await turn();
  h.dialogs[1].options.onSubmit();
  await pending;
  assert.equal(h.settings.closed, false);
  assert.equal(h.state.list.instances[0].diagnostics, true);
  assert.equal(h.errors[0].message, 'patch failed');
  assert.equal(h.toasts.length, 0);
  const retry = h.submit();
  await turn();
  assert.deepEqual(h.requests.map(x => x.method), ['GET', 'PATCH', 'GET']);
  h.dialogs[2].close();
  await retry;
  assert.equal(h.requests.filter(x => x.method === 'PATCH').length, 1);
});

// ---- boss key (ModAVD/ModAVD#101)

test('a keydown becomes a boss key only with Ctrl, Alt or Shift and never with Win', async () => {
  const { forms } = await settingsHarness();
  const of = (e) => forms.bossKeyOf({ ctrlKey: false, altKey: false, shiftKey: false, metaKey: false, key: 'x', ...e });
  assert.deepEqual({ ...of({ code: 'Digit1', ctrlKey: true, altKey: true, shiftKey: true }) }, { key: 'Ctrl+Alt+Shift+1' });
  assert.deepEqual({ ...of({ code: 'KeyA', altKey: true }) }, { key: 'Alt+A' });
  assert.deepEqual({ ...of({ code: 'F12', shiftKey: true }) }, { key: 'Shift+F12' });
  assert.deepEqual({ ...of({ code: 'Numpad0', ctrlKey: true }) }, { key: 'Ctrl+Num0' });
  assert.deepEqual({ ...of({ code: 'ArrowUp', ctrlKey: true }) }, { key: 'Ctrl+Up' });
  assert.ok(of({ code: 'Digit1' }).error, 'no modifier');
  assert.ok(of({ code: 'Digit1', ctrlKey: true, metaKey: true }).error, 'Win');
  assert.ok(of({ code: 'Minus', ctrlKey: true }).error, 'a key we do not take');
  assert.equal(of({ code: 'ShiftLeft', key: 'Shift', shiftKey: true, ctrlKey: true }).partial, 'Ctrl+Shift');
  assert.equal(of({ code: 'Tab', key: 'Tab' }), null, 'Tab moves on');
  assert.equal(forms.bossKeyName('F25'), '');
});

test('the boss key field takes a combination, tries it at once and saves it with the others', async () => {
  const h = await settingsHarness({ running: false, checkTaken: (key) => key === 'Ctrl+Alt+Shift+7' });
  await turn();
  assert.equal(h.control('s-bosskey').value, 'Ctrl+Alt+Shift+3');
  assert.match(h.settings.options.body.textContent, /老板键/);
  h.press({ code: 'Digit7', key: '7', ctrlKey: true, altKey: true, shiftKey: true });
  await turn();
  assert.equal(h.control('s-bosskey').value, 'Ctrl+Alt+Shift+7');
  assert.deepEqual(h.requests, [{ method: 'POST', path: '/api/boss-keys/check', body: { key: 'Ctrl+Alt+Shift+7' } }]);
  const warn = descendants(h.settings.form).find((x) => x.className === 'bk-warn');
  assert.equal(warn.hidden, false, 'taken key marked');
  h.press({ code: 'Digit8', key: '8' }); // no modifier: refused, value kept
  assert.equal(h.control('s-bosskey').value, 'Ctrl+Alt+Shift+7');
  await h.submit();
  assert.deepEqual(h.requests.at(-1), { method: 'PATCH', path: '/api/instances/3', body: { boss_key: 'Ctrl+Alt+Shift+7' } });
});

test('clearing the boss key saves an empty one; a taken key on open is marked; no boss keys hides the row', async () => {
  const h = await settingsHarness({ running: false, bossKeys: { supported: true, taken: ['Ctrl+Alt+Shift+3'] } });
  await turn();
  const warn = descendants(h.settings.form).find((x) => x.className === 'bk-warn');
  assert.equal(warn.hidden, false);
  descendants(h.settings.form).find((x) => x.getAttribute('aria-label')?.startsWith('清空老板键')).dispatch('click');
  await turn();
  assert.equal(warn.hidden, true);
  await h.submit();
  assert.deepEqual(h.requests.at(-1), { method: 'PATCH', path: '/api/instances/3', body: { boss_key: '' } });

  const none = await settingsHarness({ bossKeys: { supported: false, taken: [] } });
  await turn();
  assert.equal(none.control('s-bosskey').hidden ?? false, false); // the input itself; its row is what hides
  const label = descendants(none.settings.form).find((x) => x.getAttribute('for') === 's-bosskey');
  assert.equal(label.hidden, true);
});

test('cards show diagnostics mode on the list line under the name, on the name\'s hover text and in the status name', async () => {
  const h = await settingsHarness();
  const plain = h.makeCard({ ...h.inst, diagnostics: false });
  assert.equal(plain.title.title, '');
  assert.equal(plain.sub.textContent, '');
  assert.equal(plain.sub.hidden, true);
  assert.ok(!plain.pill.getAttribute('title'));
  assert.ok(!plain.pill.getAttribute('aria-label'));
  h.patchCard(plain, { ...h.inst, title: 'Arknights Daily Main Account', diagnostics: false });
  assert.equal(plain.title.title, 'Arknights Daily Main Account');
  // the card view has no status label for running and shut down, so diagnostics mode is a line on the name's hover text
  h.patchCard(plain, { ...h.inst, title: 'Arknights Daily Main Account' });
  assert.equal(plain.title.title, 'Arknights Daily Main Account\n诊断模式');
  for (const status of ['online', 'offline']) {
    const inst = { ...h.inst, status, running: status === 'online' };
    h.patchCard(plain, inst);
    assert.equal(plain.title.title, '诊断模式');
    assert.equal(plain.sub.textContent, '诊断模式');
    assert.ok(!plain.pill.getAttribute('title'), 'the card view label has no hover text');
    assert.equal(plain.pill.getAttribute('aria-label'), `${plain.pillText.textContent} · 诊断模式`);
    h.patchCard(plain, { ...inst, diagnostics: undefined });
    assert.equal(plain.title.title, '');
    assert.equal(plain.sub.hidden, true);
    assert.ok(!plain.pill.getAttribute('title'));
    assert.ok(!plain.pill.getAttribute('aria-label'));
  }
  // headless is a mark in the title line, not a word on the line under the name
  h.patchCard(plain, { ...h.inst, status: 'online', running: true, window: false });
  assert.equal(plain.sub.textContent, '诊断模式');
  assert.doesNotMatch(plain.sub.textContent + plain.sub.title, /无头/);
  assert.equal(plain.hmark.hidden, false);
  h.patchCard(plain, { ...h.inst, status: 'online', running: true, window: false, diagnostics: false });
  assert.equal(plain.sub.textContent, '');
  assert.equal(plain.sub.hidden, true);
});

// ModAVD/ModAVD#377: the card is the title and one config line, so running without a window is a small mark after
// the others in the title line (a monitor with a slash through it), not a line of its own.
test('cards mark a headless instance in the title line, after the G and KernelSU marks', async () => {
  const h = await settingsHarness();
  const running = { ...h.inst, status: 'online', running: true, diagnostics: false };
  const c = h.makeCard({ ...running, window: false, play_store: true });
  const tline = descendants(c.el).find((x) => x.className === 'card-tline');
  assert.deepEqual(tline.childNodes, [c.title, c.pmark, c.smark, c.kmark, c.hmark, c.adbTag]);
  assert.equal(c.hmark.className, 'hmark');
  assert.equal(c.hmark.getAttribute('role'), 'img');
  const tip = '无头：命令行开的，没有窗口，可以在这里关机';
  assert.equal(c.hmark.getAttribute('title'), tip);
  assert.equal(c.hmark.getAttribute('aria-label'), tip);
  assert.equal(c.hmark.hidden, false);
  assert.equal(c.smark.hidden, false);
  assert.equal(c.sub.hidden, true);
  assert.doesNotMatch(c.sub.textContent + c.sub.title, /无头/);
  // with a window, stopped, creating, and a record that does not say: no mark
  for (const inst of [{ ...running, window: true }, { ...h.inst, status: 'offline', running: false, window: false }, { ...running }]) {
    h.patchCard(c, inst);
    assert.equal(c.hmark.hidden, true, JSON.stringify(inst));
  }
  h.patchCard(c, { ...running, window: false });
  assert.equal(c.hmark.hidden, false);
  h.patchCard(c, { ...h.inst, status: 'creating', running: true, window: false });
  assert.equal(c.hmark.hidden, true, 'a create in progress runs headless but is not marked');
});

// ModAVD/ModAVD#435: the card's ADB address is a small letter A mark after the title (the full address on hover and
// for screen readers), hidden without a port; the config line keeps its full wording on hover and for screen readers.
test('cards show the ADB letter mark and the short config line', async () => {
  const h = await settingsHarness();
  const c = h.makeCard({ ...h.inst, adb_address: '127.0.0.1:20011' });
  assert.equal(c.adbTag.textContent, 'A');
  assert.equal(c.adbTag.hidden, false);
  assert.equal(c.adbTag.getAttribute('title'), '127.0.0.1:20011');
  assert.equal(c.adbTag.getAttribute('aria-label'), '复制 ADB 地址 127.0.0.1:20011');
  assert.equal(c.adb.textContent, '127.0.0.1:20011');
  assert.equal(c.cfg.textContent, '6C · 6G · 60 Hz');
  assert.equal(c.cfg.getAttribute('title'), '6 核 CPU · 内存 6 GB · 帧率 60 Hz');
  assert.equal(c.cfgFull.textContent, '6 核 CPU · 内存 6 GB · 帧率 60 Hz');
  h.patchCard(c, { ...h.inst, adb_address: '' });
  assert.equal(c.adbTag.hidden, true);
  assert.equal(c.adbList.hidden, true);
});

// ModAVD/ModAVD#298, #315: an instance with the Google Play Store has a "G" mark after its title, named for screen
// readers and on hover; without the store (or after a partial install) the mark is hidden. It follows the instance's
// updates.
test('cards mark an instance that has the Google Play Store', async () => {
  const h = await settingsHarness();
  const c = h.makeCard({ ...h.inst, play_store: true });
  const tline = descendants(c.el).find((x) => x.className === 'card-tline');
  assert.deepEqual(tline.childNodes, [c.title, c.pmark, c.smark, c.kmark, c.hmark, c.adbTag]);
  assert.equal(c.smark.className, 'smark');
  assert.equal(c.smark.getAttribute('role'), 'img');
  assert.equal(c.smark.getAttribute('aria-label'), '已装 Google Play 商店');
  assert.equal(c.smark.getAttribute('title'), '已装 Google Play 商店');
  assert.equal(c.smark.textContent, 'G');
  assert.equal(c.smark.hidden, false);
  // the same card, patched: the store removed, then only partly added
  h.patchCard(c, { ...h.inst, play_store: false });
  assert.equal(c.smark.hidden, true);
  h.patchCard(c, { ...h.inst, play_store: false, play_store_partial: true });
  assert.equal(c.smark.hidden, true);
  assert.equal(h.makeCard({ ...h.inst }).smark.hidden, true);
  h.patchCard(c, { ...h.inst, play_store: true });
  assert.equal(c.smark.hidden, false);
});

// ModAVD/ModAVD#305, #315: the marks after the name are single-glyph blocks (the rule is written in cards.js): at most
// one capital letter or one icon, no words; the meaning is in title and aria-label. The proxy mark is the cat head
// alone, and looks like the other marks unless something is wrong.
test('the proxy mark is a cat-head button without words; only a problem gives it a state colour', async () => {
  const opened = [];
  let mark = { tone: 'ok', text: '已生效：2 个应用 → socks5://10.0.2.2:7890' };
  const h = await settingsHarness({ markOf: () => mark, openProxy: i => opened.push(i) });
  const proxied = { ...h.inst, status: 'online', running: true, app_proxy: { enabled: true, server: 's', apps: 2 } };
  const c = h.makeCard(proxied);
  assert.equal(c.pmark.hidden, false);
  assert.equal(c.pmark.className, 'pmark', 'working: no state colour, like the other marks');
  assert.equal(c.pmark.textContent, '', 'no words in the mark');
  assert.equal(c.pmark.childNodes.length, 1, 'the cat-head icon only');
  const tip = '按应用走代理：已生效：2 个应用 → socks5://10.0.2.2:7890';
  assert.equal(c.pmark.title, tip);
  assert.equal(c.pmark.getAttribute('aria-label'), tip);
  // still a button: a click opens the dialog of this instance
  c.pmark.dispatch('click');
  assert.deepEqual(opened, [3]);
  // every tone markOf gives: ok and info are plain; warn and err carry their colour; the shape and words do not change
  for (const [tone, text, cls] of [['info', '正在问客体里的状态', 'pmark'], ['warn', 'UDP 没试通', 'pmark tone-warn'], ['err', '代理连不上', 'pmark tone-err'], ['ok', '已生效', 'pmark']]) {
    mark = { tone, text };
    h.patchCard(c, proxied);
    assert.equal(c.pmark.className, cls, tone);
    assert.equal(c.pmark.textContent, '', tone);
    assert.equal(c.pmark.getAttribute('aria-label'), '按应用走代理：' + text, tone);
  }
  mark = null;
  h.patchCard(c, { ...h.inst });
  assert.equal(c.pmark.hidden, true);
});

// ModAVD/ModAVD#463: the card view shows no status label in any state (the screen says it); the label stays in the DOM
// for screen readers (the sr-only styling is in the stylesheet, only in the card view) and takes no click, focus or
// hover text there. The list view keeps it as it was.
test('the card view has no visible status label in any state; the list view keeps it', async () => {
  const h = await settingsHarness({ diagnostics: false });
  const c = h.makeCard({ ...h.inst, status: 'online', running: true });
  const failed = { id: 'j9', index: 3, kind: 'start', state: 'failed', created_at: '2026-12-02T10:00:00Z', finished_at: '2026-12-02T10:00:02Z',
    error: { message: '原因', advice: '建议' } };
  const states = [
    [{ ...h.inst, status: 'online', running: true }, '运行中', []],
    [{ ...h.inst, status: 'offline', running: false }, '已关机', []],
    [{ ...h.inst, status: 'starting', running: true, busy: 'starting' }, '开机中', []],
    [{ ...h.inst, status: 'online', running: true, busy: 'stopping' }, '关机中', []],
    [{ ...h.inst, status: 'creating', running: true }, '新建中', []],
    [{ ...h.inst, status: 'create_failed', running: false }, '新建失败', []],
    [{ ...h.inst, status: 'offline', running: false }, '开机失败', [failed]],
  ];
  for (const [inst, text, jobs] of states) {
    h.state.jobs.clear();
    for (const j of jobs) h.state.jobs.set(j.id, j);
    h.patchCard(c, inst);
    assert.equal(c.pillText.textContent, text, 'the state name stays in the DOM for screen readers');
    assert.match(c.pill.className, /^pill tone-\w+$/, `${text}: nothing but the tone in the card view`);
    assert.equal(c.pill.getAttribute('title'), null, text);
    assert.equal(c.pill.getAttribute('role'), null, text);
    assert.equal(c.pill.getAttribute('tabindex'), null, `${text}: the invisible label is not a tab stop`);
    h.activity.length = 0;
    c.pill.dispatch('click');
    for (const fn of c.pill.events.get('keydown') || []) fn({ key: 'Enter', preventDefault() {} });
    assert.deepEqual(h.activity, [], `${text}: the card view's label opens nothing`);
  }
  // the list view still shows the label, and a failed one is the link it was
  h.setView('list');
  h.patchCard(c, states.at(-1)[0]);
  assert.match(c.pill.className, /\bpill-link\b/);
  assert.equal(c.pill.getAttribute('tabindex'), '0');
  assert.equal(c.pill.getAttribute('title'), '开机失败：原因\n建议');
  c.pill.dispatch('click');
  assert.deepEqual(h.activity, [['j9', null]]);
  h.setView('card');
  h.state.jobs.clear();
  // 诊断模式 stays in the status name for screen readers
  h.patchCard(c, { ...h.inst, status: 'online', running: true, diagnostics: true });
  assert.equal(c.pill.getAttribute('aria-label'), '运行中 · 诊断模式');
});
// ModAVD/ModAVD#377: nothing is under the config line, in any state: no box for a failure, a first start, software
// rendering or a nearly full disk, so no state makes a card taller. What the boxes said is in hover texts.
const failedStart = { id: 'j9', index: 3, kind: 'start', state: 'failed', created_at: '2026-12-02T10:00:00Z', finished_at: '2026-12-02T10:00:02Z',
  error: { code: 'insufficient_memory', message: '电脑内存不足，模拟器分不到实例的内存', advice: '请关闭部分程序、调小实例内存' } };
const lowDisk = { state: 'low', message: '数据盘只剩 1.8 GB（共 47.0 GB）', advice: '改成自动扩盘：modavd set 3 --data-gb auto' };

test('no state puts a box under the card', async () => {
  const h = await settingsHarness({ diagnostics: false });
  const states = [
    [{ ...h.inst, status: 'online', running: true }, []],
    [{ ...h.inst, status: 'offline', running: false }, [failedStart]],
    [{ ...h.inst, status: 'create_failed', running: false, initialized: false, creation_error: '模拟器退出了', creation_log: 'logs\\x.log' }, []],
    [{ ...h.inst, status: 'online', running: true, software_renderer: true }, []],
    [{ ...h.inst, status: 'offline', running: false, data_space: lowDisk }, []],
    [{ ...h.inst, status: 'offline', running: false, initialized: false }, []],
    [{ ...h.inst, status: 'offline', running: false, initialized: false, software_renderer: true, data_space: lowDisk }, [failedStart]],
  ];
  for (const [inst, jobs] of states) {
    h.state.jobs.clear();
    for (const j of jobs) h.state.jobs.set(j.id, j);
    const c = h.makeCard(inst);
    assert.equal(c.notes, undefined, 'the card has no notes block');
    const body = descendants(c.el).find(x => x.className === 'card-body');
    assert.deepEqual(body.childNodes.map(x => x.className), ['card-head', 'card-meta', 'adb'], inst.status);
    assert.deepEqual(descendants(c.el).filter(x => /\bnotes?\b|note-/.test(x.className)), [], inst.status);
  }
  h.state.jobs.clear();
});

test('software rendering and a nearly full disk are lines on the name hover text', async () => {
  const h = await settingsHarness({ diagnostics: false });
  const name = inst => h.makeCard(inst).title.title;
  assert.equal(name({ ...h.inst }), '');
  assert.equal(name({ ...h.inst, software_renderer: true }), '软件渲染：显卡驱动不可用，游戏会卡');
  assert.equal(name({ ...h.inst, data_space: lowDisk }), '数据盘只剩 1.8 GB（共 47.0 GB），改成自动扩盘：modavd set 3 --data-gb auto');
  // a data_space without a message (the disk is fine) adds nothing; one without advice is the message alone
  assert.equal(name({ ...h.inst, data_space: { state: '', message: '', advice: '' } }), '');
  assert.equal(name({ ...h.inst, data_space: { state: 'host_low', message: '宿主盘只剩 12.0 GB', advice: '' } }), '宿主盘只剩 12.0 GB');
  // one line each, after the diagnostics line
  assert.equal(name({ ...h.inst, title: '星铁', diagnostics: true, software_renderer: true, data_space: lowDisk }),
    '星铁\n诊断模式\n软件渲染：显卡驱动不可用，游戏会卡\n数据盘只剩 1.8 GB（共 47.0 GB），改成自动扩盘：modavd set 3 --data-gb auto');
  const c = h.makeCard({ ...h.inst, software_renderer: true, data_space: lowDisk });
  assert.equal(c.pill.getAttribute('aria-label'), null, 'the status name for screen readers does not carry them');
});

test('a failed boot or create: the reason is the screen hover text, and the screen opens 问题反馈 at the task', async () => {
  const h = await settingsHarness({ diagnostics: false });
  h.state.jobs.clear();
  h.state.jobs.set(failedStart.id, failedStart);
  const c = h.makeCard({ ...h.inst, status: 'offline', running: false });
  assert.equal(c.el.dataset.status, 'error');
  assert.equal(c.phText.textContent, '开机失败', 'the screen says it');
  assert.equal(c.screen.title, '开机失败：电脑内存不足，模拟器分不到实例的内存\n请关闭部分程序、调小实例内存');
  assert.equal(c.screen.getAttribute('aria-label'), '开机失败 · 查看详情');
  assert.equal(c.screen.getAttribute('role'), 'button');
  assert.equal(c.screen.getAttribute('tabindex'), '0');
  assert.equal(c.screen.getAttribute('aria-disabled'), null);
  // the label is not the way in any more (no title, no button role, no tab stop); screen readers still read its text
  assert.equal(c.pillText.textContent, '开机失败');
  assert.equal(c.pill.getAttribute('title'), null);
  assert.equal(c.pill.getAttribute('tabindex'), null);
  // click, Enter and Space on the screen open 问题反馈 at the failed job (not a start); other keys do nothing
  const started = h.started;
  c.screen.dispatch('click');
  for (const key of ['Enter', ' ', 'a']) for (const fn of c.screen.events.get('keydown')) fn({ key, preventDefault() {} });
  assert.deepEqual(h.activity, [['j9', null], ['j9', null], ['j9', null]]);
  if (started) assert.deepEqual(started, []);
  // with the diagnostics line: it is on the name's hover text, not the screen's
  h.patchCard(c, { ...h.inst, status: 'offline', running: false, diagnostics: true });
  assert.equal(c.title.title, '诊断模式');
  assert.equal(c.screen.title, '开机失败：电脑内存不足，模拟器分不到实例的内存\n请关闭部分程序、调小实例内存');
  // nothing on the card closes it: it stays through updates, until a newer job (the next boot) starts
  h.patchCard(c, { ...h.inst, status: 'offline', running: false });
  assert.equal(c.phText.textContent, '开机失败');
  assert.equal(h.state.dismissed, undefined, 'there is no way to dismiss it any more');
  h.state.jobs.set('j10', { id: 'j10', index: 3, kind: 'start', state: 'running', created_at: '2026-12-02T10:05:00Z' });
  h.patchCard(c, { ...h.inst, status: 'starting', running: true, busy: 'starting' });
  assert.equal(c.pillText.textContent, '开机中');
  assert.equal(c.screen.title, null);
  assert.equal(c.screen.getAttribute('aria-label'), null);
  h.activity.length = 0;
  c.screen.dispatch('click');
  assert.deepEqual(h.activity, [], 'a screen that is not a failure opens no 问题反馈');
  // a failed job of another kind is not a card state: the screen is the plain 开机 one and opens nothing
  h.state.jobs.clear();
  h.state.jobs.set('j11', { ...failedStart, id: 'j11', kind: 'install' });
  h.patchCard(c, { ...h.inst, status: 'offline', running: false });
  assert.equal(c.pillText.textContent, '已关机');
  assert.equal(c.screen.getAttribute('aria-label'), '开机');
  c.screen.dispatch('click');
  assert.deepEqual(h.activity, []);

  // 新建失败: the reason and the advice (with the log) on the screen's hover; its create job when there is one, else the instance's own row
  h.state.jobs.clear();
  const created = { ...h.inst, status: 'create_failed', running: false, initialized: false, creation_error: '后台开机做初始化时模拟器退出了', creation_log: 'logs\\mas_3.log' };
  const cf = h.makeCard(created);
  assert.equal(cf.pillText.textContent, '新建失败');
  assert.equal(cf.phText.textContent, '新建失败');
  assert.equal(cf.screen.title, '新建失败：后台开机做初始化时模拟器退出了\n点「重试初始化」再做一次，或在「更多」里删除这台实例；日志 logs\\mas_3.log');
  assert.equal(cf.screen.getAttribute('aria-label'), '新建失败 · 查看详情');
  cf.screen.dispatch('click');
  assert.deepEqual(h.activity, [[null, 3]]);
  h.state.jobs.set('j12', { ...failedStart, id: 'j12', kind: 'create' });
  h.patchCard(cf, created);
  cf.screen.dispatch('click');
  assert.deepEqual(h.activity, [[null, 3], ['j12', null]]);
  // the newest 新建 / 重试初始化 task, failed or canceled, is the row (问题反馈 lists the instance as that task); a newer
  // task of another kind does not take its place
  h.state.jobs.set('j13', { ...failedStart, id: 'j13', kind: 'resume', state: 'canceled', created_at: '2026-12-02T10:01:00Z' });
  h.state.jobs.set('j14', { ...failedStart, id: 'j14', kind: 'disk-compact', state: 'done', created_at: '2026-12-02T10:02:00Z' });
  h.patchCard(cf, created);
  h.activity.length = 0;
  cf.screen.dispatch('click');
  assert.deepEqual(h.activity, [['j13', null]]);
  h.patchCard(cf, { ...created, creation_error: '', creation_log: '' });
  assert.equal(cf.screen.title, '新建失败：初始化没做完\n点「重试初始化」再做一次，或在「更多」里删除这台实例');
  // no 调小内存 link (it is on the task in 问题反馈), no dismiss button, no 详情 link: the visible text buttons are the retry and 画面 controls (not the A mark)
  const buttons = descendants(cf.el).filter(x => x.tagName === 'BUTTON' && x !== cf.adbTag).map(x => x.textContent.trim()).filter(Boolean);
  assert.deepEqual(buttons, ['重试初始化', '画面']);
  assert.doesNotMatch(cf.el.textContent, /调小内存|不再显示|详情/);
  h.state.jobs.clear();
});
test('the first start of a new instance is a line on the 开机 button hover text', async () => {
  const h = await settingsHarness({ diagnostics: false, running: false });
  const line = '首次开机会做初始化，约 1⁠–⁠2 分钟';
  const first = h.makeCard({ ...h.inst, initialized: false });
  assert.equal(first.primary.title, line);
  assert.equal(h.makeCard({ ...h.inst, initialized: true }).primary.title, '');
  // the button changes with the instance: having booted before, or a start under way, drops the line
  h.patchCard(first, { ...h.inst, initialized: true });
  assert.equal(first.primary.title, '');
  h.patchCard(first, { ...h.inst, initialized: false });
  assert.equal(first.primary.title, line);
  h.patchCard(first, { ...h.inst, initialized: false, status: 'starting', running: true, busy: 'starting' });
  assert.equal(first.primary.title, '');
  // creating, and a create that failed (the button is 重试初始化): no first-start line either
  assert.equal(h.makeCard({ ...h.inst, initialized: false, status: 'creating', running: true }).primary.title, '');
  assert.equal(h.makeCard({ ...h.inst, initialized: false, status: 'create_failed' }).primary.title, '');
});

// The styling the tests above rely on, read from the stylesheet: quiet is the sr-only way (not display: none, which
// would take it from screen readers) and only in the card view; the card head keeps the label's height; the proxy mark
// is plain unless it carries tone-warn or tone-err; the name takes the width so the marks are at the right end.
test('the stylesheet hides the status label in the card view only and keeps the card height', async () => {
  const css = await readFile(new URL('../internal/ui/web/app.css', import.meta.url), 'utf8');
  const rule = sel => {
    const i = css.indexOf(sel + ' {');
    assert.ok(i >= 0, sel);
    return css.slice(i, css.indexOf('}', i));
  };
  const srOnly = rule('.sr-only, .grid:not(.is-list) .pill');
  assert.match(srOnly, /position: absolute; width: 1px; height: 1px/);
  assert.match(srOnly, /clip: rect\(0 0 0 0\)/);
  assert.doesNotMatch(css, /\.grid:not\(\.is-list\) \.pill[^{]*\{[^}]*display: none/);
  assert.doesNotMatch(css, /pill-quiet/);
  assert.match(rule('.grid:not(.is-list) .card-head'), /min-height: 23px/);
  assert.match(rule('.grid:not(.is-list) .card-tline .card-title'), /flex: 1/);
  assert.doesNotMatch(rule('.pmark, .smark, .kmark, .hmark'), /var\(--(tb|sunken)\)/, 'no background colour behind a mark');
  assert.doesNotMatch(rule('.pmark.tone-warn, .pmark.tone-err'), /background/, 'the state colour is the icon only');
  assert.doesNotMatch(rule('.adb-tag'), /var\(--tb\)/);
  assert.match(rule('.hmark .ic'), /width: 12\.83px; height: 12\.83px/, 'the monitor drawing is 12.5px of ink at 16px: 10px at 12.83px, the cap height of the 14px letters');
  assert.match(rule('.pmark.tone-warn, .pmark.tone-err'), /color: var\(--tf\)/);
  // no box under the card in either view: no styles for it, and the list row is one grid row
  assert.doesNotMatch(css, /\.notes\b|\.note \{|\.note-main|\.note-text|\.note-adv|\.note-links|\.is-list \.note\b/);
  assert.match(rule('.is-list .card'), /grid-template-areas: "pill title cfg adb power view more";/);
  assert.match(rule('.grid:not(.is-list) .card-actions'), /display: none/);
  assert.match(rule('.grid:not(.is-list) .card-body'), /gap: 4px/);
  assert.match(rule('.adb-tag'), /display: inline-grid/);
  assert.match(rule('.card-title'), /font-size: 15px/);
  assert.match(rule('.smark, .kmark'), /font-size: 14px/);
  assert.match(rule('.pmark, .smark, .kmark, .hmark'), /box-shadow: inset 0 0 0 1px var\(--line-2\)/, 'a thin frame, no background colour');
  assert.match(rule('.pill-link'), /cursor: pointer/);
});

test('list view keeps the power and screen controls wired to the card', async () => {
  const opened = [], started = [];
  const h = await settingsHarness({ openViewer: i => opened.push(i), start: i => started.push(i), running: false });
  const c = h.makeCard({ ...h.inst, status: 'offline', running: false });
  assert.ok(c.primary && c.view);
  assert.equal(c.primary.dataset.mode, 'start');
  c.primary.dispatch('click');
  assert.deepEqual(started, [3]);
  c.view.dispatch('click');
  assert.deepEqual(opened, []);
  h.patchCard(c, { ...h.inst, status: 'online', running: true, window: true });
  c.view.dispatch('click');
  assert.deepEqual(opened, [3]);
  c.screen.dispatch('click');
  assert.deepEqual(opened, [3, 3]);
  assert.equal(c.screen.getAttribute('role'), 'button');
  const meta = descendants(c.el).find(x => x.className === 'card-meta');
  assert.ok(meta.childNodes.includes(c.more), 'the card view more button stays at the config line');
});

// A card's screen is the one button over the picture: a second button inside it would bubble its click to the screen
// and open the viewer twice, so the hover glyph is decoration. The power button is hidden in the card view, so what it
// did moves to the screen (开机, 重试初始化, 打开组件), the 更多 menu (关机, 重试初始化) and the screen's hover text.
test('card screen: one button, decoration inside, and every hidden power action reachable', async () => {
  const opened = [], started = [], resumed = [];
  const h = await settingsHarness({ openViewer: i => opened.push(i), start: i => started.push(i), resumeCreate: i => resumed.push(i), running: false });
  const c = h.makeCard({ ...h.inst, status: 'online', running: true });
  assert.equal(c.peek.tagName, 'SPAN');
  assert.notEqual(c.peek.tagName, 'BUTTON');
  assert.equal(c.peek.getAttribute('aria-hidden'), 'true');
  assert.equal(c.peek.getAttribute('aria-label'), null);
  assert.equal((c.peek.events.get('click') || []).length, 0);
  c.screen.dispatch('click');
  assert.deepEqual(opened, [3], 'one click, one viewer');
  // a failed create: the screen opens 问题反馈 (ModAVD/ModAVD#463); the retry is in 更多
  const f = h.makeCard({ ...h.inst, status: 'create_failed', running: false, initialized: false });
  assert.equal(f.primary.dataset.mode, 'resume');
  assert.equal(f.screen.getAttribute('tabindex'), '0');
  assert.equal(f.screen.getAttribute('aria-label'), '新建失败 · 查看详情');
  f.screen.dispatch('click');
  assert.deepEqual(resumed, []);
  assert.deepEqual(h.activity, [[null, 3]]);
  assert.deepEqual(started, []);
  h.activity.length = 0;
  // a stopped one starts, with the first start's line as the screen's hover text
  const s = h.makeCard({ ...h.inst, status: 'offline', running: false, initialized: false });
  assert.equal(s.screen.title, '首次开机会做初始化，约 1⁠–⁠2 分钟');
  s.screen.dispatch('click');
  assert.deepEqual(started, [3]);
  h.patchCard(s, { ...h.inst, status: 'offline', running: false, initialized: true });
  assert.equal(s.screen.title, null);
  h.patchCard(s, { ...h.inst, status: 'online', running: true, initialized: false });
  assert.equal(s.screen.title, null);
  // the menu: 关机 for a running instance, 重试初始化 for a failed create and 开机 for a failed boot in the card view, none in the list view
  const labels = inst => h.cards.menuItems({ i: 3, inst }).filter(Boolean).map(x => x.label);
  const on = { index: 3, status: 'online', running: true }, bad = { index: 3, status: 'create_failed', running: false };
  assert.ok(labels(on).includes('关机'));
  assert.ok(labels(bad).includes('重试初始化'));
  h.state.jobs.set(failedStart.id, failedStart);
  const failedBoot = { index: 3, status: 'offline', running: false };
  assert.ok(labels(failedBoot).includes('开机'), 'a failed boot is retried from 更多');
  h.state.jobs.clear();
  assert.ok(!labels(failedBoot).includes('开机'), 'a plain shut down instance starts from the screen');
  h.state.jobs.set(failedStart.id, failedStart);
  h.setView('list');
  assert.ok(!labels(on).includes('关机'), 'the list view has the power button');
  assert.ok(!labels(bad).includes('重试初始化'));
  assert.ok(!labels(failedBoot).includes('开机'));
  h.state.jobs.clear();
  h.setView('card');
  assert.ok(labels(on).includes('关机'));
});

// A card in 关机中 is still status 'online' and the backend still answers /screenshot: no frame may come back.
// Drives the page's own tick() with a fake fetch; the grid's keyed() is stubbed, so the card is put in the map here.
async function shotHarness() {
  const h = await settingsHarness();
  const shots = [], revoked = [];
  let n = 0;
  Object.assign(h.context, {
    fetch: path => new Promise(resolve => shots.push({ path, answer: () => resolve({ status: 200, ok: true, headers: { get: () => 'shm' }, blob: async () => ({}) }) })),
    URL: { createObjectURL: () => `blob:${++n}`, revokeObjectURL: url => revoked.push(url) },
    Image: class { async decode() {} },
    AbortSignal: { timeout: () => undefined },
  });
  Object.assign(h.context.document, { visibilityState: 'visible', hasFocus: () => true, querySelector: () => null });
  const live = { ...h.inst, status: 'online', running: true, window: false };
  const c = h.makeCard(live);
  c.visible = true;
  c.el.isConnected = true;
  const map = h.cardsMap();
  map.set(3, c);
  return { h, c, live, shots, revoked, tick: () => h.tickCards() };
}

test('a card that enters 关机中 loses its thumbnail and is not polled again', async () => {
  const { h, c, live, shots, revoked, tick } = await shotHarness();
  tick();
  assert.equal(shots.length, 1);
  shots[0].answer();
  await turn(); await turn();
  assert.ok(c.url, 'the frame is shown while online');
  assert.ok(c.screen.className.split(' ').includes('has-shot'));
  h.patchCard(c, { ...live, busy: 'stopping' });
  assert.equal(c.url, null);
  assert.ok(!c.screen.className.split(' ').includes('has-shot'));
  assert.equal(c.img.getAttribute('src'), null);
  assert.deepEqual(revoked, ['blob:1']);
  assert.equal(shots.length, 1, 'updateCard does not fetch another frame');
  tick();
  assert.equal(shots.length, 1, 'tick skips a stopping card');
  // back to online (the stop was refused): polling resumes
  h.patchCard(c, live);
  tick();
  assert.equal(shots.length, 2);
});

test('a frame still in flight when the card enters 关机中 is discarded', async () => {
  const { h, c, live, shots, revoked, tick } = await shotHarness();
  tick();
  assert.equal(shots.length, 1);
  h.patchCard(c, { ...live, busy: 'stopping' });
  shots[0].answer();
  await turn(); await turn();
  assert.equal(c.url, null);
  assert.ok(!c.screen.className.split(' ').includes('has-shot'));
  assert.deepEqual(revoked, ['blob:1'], 'the late frame is released');
  assert.equal(c.inflight, false);
});

test('every mark after the name is one letter or one icon, never a word', async () => {
  const h = await settingsHarness({ markOf: () => ({ tone: 'ok', text: 'x' }) });
  const c = h.makeCard({ ...h.inst, status: 'online', running: true, window: false, play_store: true, kernelsu: true });
  const text = { pmark: '', smark: 'G', kmark: 'K', hmark: '' };
  for (const [name, letter] of Object.entries(text)) {
    const mark = c[name];
    assert.equal(mark.hidden, false, name);
    assert.equal(mark.textContent, letter, name);
    assert.ok(mark.getAttribute('aria-label'), `${name} carries its meaning in aria-label`);
    // the test's elements keep the title property apart from the attribute; in the page they are the same
    assert.ok(mark.title || mark.getAttribute('title'), `${name} carries its meaning in title`);
    if (!letter) assert.equal(mark.childNodes.length, 1, `${name} is one icon`);
  }
  assert.equal(c.kmark.getAttribute('title'), '已配置 KernelSU');
});

const optionValues = select => select.childNodes.map(x => x.value);

test('settings offer three frame rates with what each is for, and patch the chosen one', async () => {
  const h = await settingsHarness();
  assert.deepEqual(optionValues(h.control('s-fps')), ['60', '30', '15']);
  assert.equal(h.control('s-fps').value, '60');
  const text = h.settings.options.body.textContent;
  for (const expected of ['60 Hz', '30 Hz', '15 Hz', '60 是默认', '30 给锁 30 帧的游戏，帧间隔最匀', '15 只适合纯挂机，整个系统都是 15 帧']) assert.ok(text.includes(expected), text);
  assert.doesNotMatch(text, /1–60/);
  h.select('s-fps', 30);
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { fps: 30 } }]);
});

test('settings keep current performance values when they are outside the presets', async () => {
  const h = await settingsHarness({ config: { memory_mb: 3584, cpu: 3, fps: 15 } });
  const memory = h.control('s-memory_mb');
  const cpu = h.control('s-cpu');
  assert.deepEqual(optionValues(memory), ['3072', '4096', '5120', '6144', '8192', '3584']);
  assert.equal(memory.value, '3584');
  assert.deepEqual(optionValues(cpu), ['2', '4', '6', '3']);
  assert.equal(cpu.value, '3');
  assert.equal(h.control('s-fps').value, '15');
  assert.equal(h.settings.options.actions.ok.getAttribute('aria-disabled'), 'true');
  h.select('s-cpu', 4);
  assert.equal(h.settings.options.actions.ok.getAttribute('aria-disabled'), null);
  h.select('s-cpu', 3);
  assert.equal(h.settings.options.actions.ok.getAttribute('aria-disabled'), 'true');
  h.select('s-memory_mb', 4096);
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { memory_mb: 4096 } }]);
});

test('the new-instance dialog offers the performance presets and sends the selected values', async () => {
  const h = await settingsHarness({ running: false });
  h.forms.openCreate();
  const create = h.dialogs.at(-1);
  const memory = create.form.querySelector('#c-memory_mb');
  const cpu = create.form.querySelector('#c-cpu');
  const fps = create.form.querySelector('#c-fps');
  assert.deepEqual(optionValues(memory), ['3072', '4096', '5120', '6144', '8192']);
  assert.equal(memory.value, '6144');
  assert.deepEqual(optionValues(cpu), ['2', '4', '6']);
  assert.equal(cpu.value, '6');
  assert.deepEqual(optionValues(fps), ['60', '30', '15']);
  assert.equal(fps.value, '60');
  assert.match(create.options.body.textContent, /15 只适合纯挂机/);
  memory.value = '4096';
  cpu.value = '4';
  fps.value = '15';
  create.options.onSubmit();
  await turn();
  const post = h.requests.find((x) => x.method === 'POST' && x.path === '/api/instances');
  assert.equal(post.body.memory_mb, 4096);
  assert.equal(post.body.cpu, 4);
  assert.equal(post.body.fps, 15);
  assert.equal(post.body.resolution, 1080);
  assert.equal(post.body.dpi, 280);
});

test('legacy DPI shows the effective value and is omitted when another setting changes', async () => {
  for (const dpi_setting of [undefined, 0]) {
    const h = await settingsHarness({ config: { resolution: 720, dpi_setting } });
    assert.equal(h.control('s-dpi').value, '240');
    await h.submit();
    assert.deepEqual(h.requests, []);
    h.select('s-orientation', 'portrait');
    await h.submit();
    assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { orientation: 'portrait' } }]);
  }
});

test('changing resolution sets its default DPI, which can then be overridden', async () => {
  const h = await settingsHarness({ config: { resolution: 720, dpi_setting: 320, orientation: 'portrait' } });
  assert.equal(h.control('s-dpi').value, '320');
  h.select('s-resolution', 1080);
  assert.equal(h.control('s-dpi').value, '280');
  assert.equal(h.control('s-orientation').value, 'portrait');
  h.select('s-dpi', 480);
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { resolution: 1080, dpi: 480 } }]);
});

test('changing resolution saves a concrete DPI even if it matches the initial effective value', async () => {
  const h = await settingsHarness({ config: { dpi_setting: 240 } });
  h.select('s-resolution', 720);
  assert.equal(h.control('s-dpi').value, '240');
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { resolution: 720, dpi: 240 } }]);
});

test('changing only DPI leaves the resolution untouched', async () => {
  const h = await settingsHarness({ config: { dpi_setting: 0 } });
  h.select('s-dpi', 400);
  await h.submit();
  assert.deepEqual(h.requests, [{ method: 'PATCH', path: '/api/instances/3', body: { dpi: 400 } }]);
});
