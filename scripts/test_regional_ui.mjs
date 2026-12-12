// Run: node --experimental-vm-modules --test scripts/test_regional_ui.mjs
// Language and time zone are set once from Windows (ModAVD/ModAVD#372): 新建 and 设置 have no fields for them, send
// neither, and 设置 no longer reads Android's current values. Runs the page's own forms.js, stubbing only its browser /
// HTTP neighbours.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

const base = new URL('../internal/ui/web/js/', import.meta.url);
const noop = () => {};
const turn = () => new Promise(resolve => setImmediate(resolve));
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
  click() {}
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

// load(entry, stubs): the page module entry with every module named in stubs replaced (the others are the real ones).
async function load(entry, stubs) {
  const ctx = vm.createContext({ requestAnimationFrame: noop, setTimeout, clearTimeout, FormData, File, URLSearchParams, console });
  const cache = new Map();
  async function get(name) {
    if (cache.has(name)) return cache.get(name);
    const values = stubs[name];
    const text = values ? '' : await readFile(new URL(name, base), 'utf8');
    if (cache.has(name)) return cache.get(name);
    const mod = values
      ? new vm.SyntheticModule(Object.keys(values), function() {
        for (const [k, v] of Object.entries(values)) this.setExport(k, v);
      }, { context: ctx })
      : new vm.SourceTextModule(text, { context: ctx });
    cache.set(name, mod);
    await mod.link(specifier => get(specifier.replace(/^\.\//, '')));
    return mod;
  }
  const mod = await get(entry);
  await mod.evaluate();
  return { mod: mod.namespace, S: cache.get('store.js')?.namespace.S };
}

async function forms() {
  const r = { gets: [], posts: [], patches: [], dialogs: [] };
  const m = await load('forms.js', {
    'dom.js': dom,
    'api.js': { api: {
      get: async path => { r.gets.push(path); return {}; },
      post: async (path, body) => { r.posts.push({ path, body }); return { id: 'j1', kind: 'create', index: 0, state: 'running' }; },
      patch: async (path, body) => { r.patches.push({ path, body }); return {}; },
    } },
    'ui.js': {
      openDialog: o => {
        const form = h('form', null, o.body, o.actions?.ok);
        const inputs = all(form).filter(x => x.tagName === 'INPUT');
        form.elements = {};
        for (const name of new Set(inputs.filter(x => x.name).map(x => x.name))) {
          Object.defineProperty(form.elements, name, { get: () => ({ value: inputs.find(x => x.name === name && x.checked)?.value ?? '' }) });
        }
        const ctl = { form, options: o, onClose: [], close() { this.closed = true; } };
        r.dialogs.push(ctl);
        return ctl;
      },
      toast: noop, toastError: noop, copyText: noop,
    },
    'actions.js': { onJob: noop, copy: noop, openFolder: noop, stop: noop },
  });
  return { ...r, F: m.mod, S: m.S };
}

const regionalIds = form => all(form).filter(x => /language|timezone|time_zone|regional/i.test(x.id || '') || /regional/.test(x.className));

test('新建 has no language or time zone and never sends them', async () => {
  const f = await forms();
  f.S.list = { instances: [], port_base: 20000, regional_supported: true };
  f.F.openCreate();
  const form = f.dialogs[0].form;
  assert.deepEqual(regionalIds(form), []);
  assert.doesNotMatch(f.dialogs[0].options.body.textContent, /语言|时区/);
  form.querySelector('#c-disk').value = '64';
  await f.dialogs[0].options.onSubmit();
  await turns();
  assert.equal(f.posts.length, 1);
  assert.equal('language' in f.posts[0].body, false);
  assert.equal('time_zone' in f.posts[0].body, false);
});

test('设置 has neither field nor 安卓当前, reads nothing from Android, and still names a broken saved section', async () => {
  const f = await forms();
  const inst = { index: 3, name: 'mas_3', status: 'online', running: true, config: {}, regional: { language: 'host', time_zone: 'host', error: 'regional.timeZone 无效' } };
  f.S.list = { instances: [inst], port_base: 20000, regional_supported: true };
  f.F.openSettings(3);
  await turns();
  const dlg = f.dialogs[0];
  assert.deepEqual(regionalIds(dlg.form), []);
  const text = dlg.options.body.textContent;
  assert.doesNotMatch(text, /安卓当前|语言、时区|指定时区|保持安卓语言|沿用原行为/);
  assert.equal(f.gets.some(p => p.includes('/regional')), false);
  assert.match(text, /语言\/时区配置无效：regional\.timeZone 无效/);
});
