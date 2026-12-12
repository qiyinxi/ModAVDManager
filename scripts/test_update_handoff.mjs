// Copyright 2026 jinghero
// SPDX-License-Identifier: AGPL-3.0-or-later
// Run: node --experimental-vm-modules --test scripts/test_update_handoff.mjs
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import vm from 'node:vm';

const source = await readFile(new URL('../internal/ui/web/js/update.js', import.meta.url), 'utf8');
const i18n = await import(new URL('../internal/ui/web/js/i18n.js', import.meta.url));
const settle = () => new Promise(resolve => setImmediate(resolve));

async function page(post, instances = []) {
  const notices = [];
  const requests = [];
  const dialogs = [];
  const noop = () => {};
  const stubs = {
    './dom.js': { h: (tag, attrs, ...kids) => ({ tag, attrs, kids }), icon: noop,
      btn: (_cls, label, run) => ({ label, run }), attr: noop, setText: noop, showError: noop },
    './store.js': { S: { list: { instances }, jobs: new Map(), watch: new Set() }, update: noop, subscribe: noop },
    './api.js': { api: { post } },
    './ui.js': { openDialog: options => {
      const dialog = { ...options, close() { this.closed = true; } };
      dialogs.push(dialog);
      return dialog;
    }, toast: value => notices.push(value), toastError: noop },
    './diagnostics.js': { openDiagnostics: noop, activeJob: noop, latestJob: noop, progressText: noop },
    './actions.js': { onJob: noop, notifyJob: noop },
    './i18n.js': { ...i18n },
    './format.js': { quoted: x => `「${x.title}」` },
  };
  const context = vm.createContext({});
  const module = new vm.SourceTextModule(source + '\nexport { confirmInstall, handoffResult };', { context });
  await module.link(specifier => {
    const values = stubs[specifier];
    return new vm.SyntheticModule(Object.keys(values), function() {
      for (const [key, value] of Object.entries(values)) this.setExport(key, value);
    }, { context });
  });
  await module.evaluate();
  return { update: value => module.namespace.onUpdate({ handoff: value }),
    confirm: () => module.namespace.confirmInstall(confirmed => requests.push(JSON.stringify(confirmed))),
    result: () => module.namespace.handoffResult, requests, notices, dialogs };
}

test('two windows claim once, then repeated events and reloads stay silent', async () => {
  const result = { id: 'a'.repeat(32), at: 'same-second', ok: true, updated: true, version: 'v0.40.0' };
  let pending = result;
  let calls = 0;
  const post = async (path, body) => {
    assert.equal(path, '/api/update/handoff/take');
    assert.equal(body.id, result.id);
    calls++;
    const claimed = pending;
    pending = null;
    return claimed;
  };
  const first = await page(post);
  const second = await page(post);
  first.update(result);
  first.update(result);
  second.update(result);
  await settle();
  assert.equal(first.notices.length + second.notices.length, 0);
  assert.equal(first.result(), result);
  assert.equal(second.result(), null);
  assert.equal(calls, 2);
  first.update(result);
  const reloaded = await page(post);
  reloaded.update(result);
  await settle();
  assert.equal(reloaded.result(), null);
});

test('different IDs in the same second replace the inline result', async () => {
  const results = [
    { id: 'a'.repeat(32), at: 'same-second', ok: true, message: 'already current' },
    { id: 'b'.repeat(32), at: 'same-second', ok: false, error: { message: 'busy', advice: 'close manager' } },
  ];
  const p = await page(async (_path, body) => results.find(x => x.id === body.id));
  p.update(results[0]);
  await settle();
  assert.equal(p.result(), results[0]);
  p.update(results[1]);
  await settle();
  assert.equal(p.result(), results[1]);
  assert.equal(p.notices.length, 0);
});

test('a failed request retries on the next update without showing unclaimed data', async () => {
  const result = { id: 'a'.repeat(32), ok: true, message: 'done' };
  let calls = 0;
  const p = await page(async () => {
    if (++calls === 1) throw new Error('disconnected');
    return result;
  });
  p.update({ ok: true }); // legacy payload has no owner
  p.update(result);
  await settle();
  assert.equal(p.notices.length, 0);
  p.update(result);
  await settle();
  assert.equal(calls, 2);
  assert.equal(p.result(), result);
  assert.equal(p.notices.length, 0);
});

test('updating with running instances opens one confirmation and names the instances', async () => {
  const p = await page(async () => { assert.fail('unexpected network request'); },
    [{ index: 3, title: '甲', running: true }, { index: 4, title: '乙', running: true }]);
  p.confirm();
  assert.equal(p.dialogs.length, 1);
  assert.equal(p.requests.length, 0);
  assert.equal(p.dialogs[0].title, '要关掉 2 台实例');
  assert.match(JSON.stringify(p.dialogs[0].body), /「甲」「乙」/);
  p.dialogs[0].actions.ok.run();
  assert.deepEqual(p.requests, ['[3,4]']);
});

test('updating with nothing running submits an empty list directly', async () => {
  const p = await page(async () => { assert.fail('unexpected network request'); },
    [{ index: 3, title: '甲', running: false }]);
  p.confirm();
  assert.equal(p.dialogs.length, 0);
  assert.deepEqual(p.requests, ['[]']);
});

test('dismissing the shutdown confirmation never starts an update', async () => {
  const p = await page(async () => { assert.fail('unexpected network request'); },
    [{ index: 3, title: '甲', running: true }]);
  p.confirm();
  p.dialogs[0].close();
  assert.equal(p.requests.length, 0);
});
