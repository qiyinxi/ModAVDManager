import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';

async function loadWindowUI({ webview = true } = {}) {
  const messages = [];
  const listeners = {};
  const makeElement = (id) => ({
    id,
    firstElementChild: { textContent: id === 'windowMaximize' ? '\uE922' : '' },
    title: '',
    attributes: {},
    classList: { add() {} },
    getBoundingClientRect: () => ({ left: 10, top: 20, right: id === 'windowControls' ? 100 : 56, bottom: 56 }),
    addEventListener(type, fn) { listeners[`${id}:${type}`] = fn; },
    setAttribute(name, value) { this.attributes[name] = value; },
  });
  const elements = Object.fromEntries(['windowControls', 'windowMinimize', 'windowMaximize', 'windowClose'].map((id) => [id, makeElement(id)]));
  const document = {
    documentElement: { classList: { add() {} }, dataset: {} },
    querySelector(selector) { return selector === '.top' ? makeElement('top') : null; },
    getElementById(id) { return elements[id]; },
    addEventListener(type, fn) { listeners[`document:${type}`] = fn; },
  };
  const windowObject = {
    devicePixelRatio: 1.5,
    matchMedia: () => ({ matches: false }),
    ResizeObserver: class { observe() {} },
  };
  if (webview) windowObject.chrome = { webview: { postMessage: (message) => messages.push(message) } };
  const context = {
    window: windowObject,
    document,
    location: { href: 'http://127.0.0.1:8765/?mock=normal', origin: 'http://127.0.0.1:8765' },
    addEventListener(type, fn) { listeners[`window:${type}`] = fn; },
    JSON, Math, console, URL,
    ResizeObserver: class { observe() {} },
  };
  context.window.window = context.window;
  vm.runInNewContext(await readFile(new URL('../internal/ui/web/js/window-ui.js', import.meta.url), 'utf8'), context);
  listeners['window:DOMContentLoaded']?.();
  return { context, elements, listeners, messages };
}

test('window controls are installed only for WebView2 and report scaled regions', async () => {
  const { elements, listeners, messages } = await loadWindowUI();
  assert.equal(messages[0].startsWith('wails:non-client-region:'), true);
  const payload = JSON.parse(messages[0].slice('wails:non-client-region:'.length));
  assert.equal(payload.version, 1);
  // The whole top bar must not be a caption region: that would swallow the header buttons.
  assert.deepEqual(payload.regions.map((region) => region.kind), ['minimize', 'maximize', 'close']);
  assert.deepEqual(payload.regions[0], { kind: 'minimize', left: 15, top: 30, right: 84, bottom: 84 });
  listeners['windowMinimize:click']({ preventDefault() {}, stopPropagation() {} });
  assert.equal(messages.at(-1), 'modavd:window:minimize');
  listeners['windowMaximize:click']({ preventDefault() {}, stopPropagation() {} });
  assert.equal(messages.at(-1), 'modavd:window:maximize');
  listeners['windowClose:click']({ preventDefault() {}, stopPropagation() {} });
  assert.equal(messages.at(-1), 'modavd:window:close');
  listeners['window:modavd-window-maximized']?.({ detail: { maximized: true } });
  assert.equal(elements.windowMaximize.firstElementChild.textContent, '\uE923');
  const clickLink = (href) => {
    let prevented = false;
    listeners['document:click']({ target: { closest: () => ({ href }) },
      preventDefault() { prevented = true; }, stopPropagation() {} });
    return prevented;
  };
  assert.equal(clickLink('https://example.com/help'), true);
  assert.equal(messages.at(-1), 'modavd:open:https://example.com/help');
  assert.equal(clickLink('http://127.0.0.1:8765/settings'), false);
});

test('nothing is installed without the WebView2 bridge', async () => {
  const { listeners, messages } = await loadWindowUI({ webview: false });
  assert.deepEqual(messages, []);
  assert.deepEqual(Object.keys(listeners), []);
});
