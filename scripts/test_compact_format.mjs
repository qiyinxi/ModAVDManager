import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';

const source = await readFile(new URL('../internal/ui/web/js/format.js', import.meta.url), 'utf8');
const fmt = await import(new URL('../internal/ui/web/js/format.js', import.meta.url));
const i18n = await import(new URL('../internal/ui/web/js/i18n.js', import.meta.url));
const { diskCompactText } = fmt;
const read = (name) => readFile(new URL(`../internal/ui/web/js/${name}`, import.meta.url), 'utf8');
const moduleBody = (s) => s.replace(/^import .*;\r?\n/gm, '').replace(/^export /gm, '');

test('compact text reports small growth without claiming a saving', () => {
  const text = diskCompactText({ before_on_disk_bytes: 2 ** 30, after_on_disk_bytes: 2 ** 30 + 1, freed_bytes: 0 });
  assert.match(text, /增加 1 B/);
  assert.doesNotMatch(text, /缩到|释放|省下/);
});
test('compact text reports shrinkage and unchanged allocation', () => {
  assert.match(diskCompactText({ before_on_disk_bytes: 2 ** 30, after_on_disk_bytes: 0, freed_bytes: 2 ** 30 }), /释放 1.0 GB/);
  assert.match(diskCompactText({ before_on_disk_bytes: 4096, after_on_disk_bytes: 4096, freed_bytes: 0 }), /释放 0 B/);
});
test('compact text uses signed delta when host sizes exceed exact JavaScript integers', () => {
  const text = diskCompactText({ before_on_disk_bytes: 2 ** 54, after_on_disk_bytes: 2 ** 54, freed_bytes: 0, on_disk_delta_bytes: 1 });
  assert.match(text, /增加 1 B/);
});
test('compact text distinguishes skip from rewrite', () => {
  const text = diskCompactText({ before_on_disk_bytes: 4096, after_on_disk_bytes: 4096, freed_bytes: 0, skipped: true, reclaim_threshold_bytes: 16 * 2 ** 20 });
  assert.match(text, /不足 16 MB，已跳过重写/);
  assert.match(text, /占用 4 KB/);
});

test('compact notifications: growth, skip, and a stale snapshot does not reopen a done job', async () => {
  const notices = [];
  const S = { jobs: new Map(), watch: new Set(), logs: [] };
  const scope = { ...i18n, ...fmt, S, instance: () => null, update() {}, toast: (r) => notices.push(r) };
  vm.runInNewContext(moduleBody(await read('actions.js')) + '\nglobalThis.accept = onJob;', scope);
  const send = (id, kind, result) => {
    S.watch.add(id);
    scope.accept({ id, index: 2, kind, state: 'done', result });
    return notices.at(-1);
  };
  const growth = send('growth', 'disk-compact', { before_on_disk_bytes: 32 * 2 ** 20, after_on_disk_bytes: 33 * 2 ** 20, on_disk_delta_bytes: 2 ** 20, freed_bytes: 0 });
  assert.match(growth.text, /增加 1 MB/);
  assert.doesNotMatch(growth.text, /省下|释放/);
  const skip = send('skip', 'disk-compact', { before_on_disk_bytes: 4096, skipped: true, reclaim_threshold_bytes: 16 * 2 ** 20 });
  assert.match(skip.title, /已跳过磁盘重写/);
  assert.match(skip.text, /已跳过重写/);
  assert.equal(notices.length, 2);
  // An old progress snapshot must not replace a completed job.
  scope.accept({ id: 'growth', kind: 'disk-compact', state: 'running' });
  assert.equal(S.jobs.get('growth').state, 'done');
  assert.equal(notices.length, 2);
});

test('最近任务 shows the name the user gave, never mas_N; the file name and the number are the hover text', async () => {
  const element = () => ({ hidden: false, style: {}, classList: { toggle() {} }, replaceChildren(...kids) { this.kids = kids; } });
  const row = () => Object.fromEntries(['title', 'meta', 'pill', 'prog', 'acts', 'cancel', 'cancelHint', 'why', 'err', 'warn', 'res', 'det', 'sum', 'msg', 'pctEl', 'bar', 'fill'].map((k) => [k, element()]));
  const insts = { 2: { index: 2, name: 'mas_2', title: '明日方舟 · 主号' }, 3: { index: 3, name: 'mas_3', title: 'mas_3' } };
  const scope = { ...i18n, ...fmt, S: { logs: [] }, instance: (i) => insts[i] || null, setText: (el, text) => { el.text = text; }, attr: (el, k, v) => { el[k] = v; }, h: element, icon: element };
  vm.runInNewContext(moduleBody(await read('panels.js')) + '\nglobalThis.render = updateJob;', scope);
  const common = { created_at: '2026-11-05T00:00:00Z', finished_at: '2026-11-05T00:00:02Z', kind: 'stop', state: 'done' };
  const named = row();
  scope.render(named, { ...common, id: 'a', index: 2 });
  assert.deepEqual(named.title.kids, ['关机「明日方舟 · 主号」']);
  assert.equal(named.title.title, 'mas_2 · 编号 2');
  // no title of its own: the card says emu-N, and mas_N stays out of the row
  const plain = row();
  scope.render(plain, { ...common, id: 'b', index: 3 });
  assert.deepEqual(plain.title.kids, ['关机「emu-3」']);
  assert.equal(plain.title.title, 'mas_3 · 编号 3');
  // an instance that is not in the list (yet / any more) has no hover text
  const gone = row();
  scope.render(gone, { ...common, id: 'c', index: 6 });
  assert.equal(gone.title.title, null);
  // a job of the root: no instance, no hover text
  const rootJob = row();
  scope.render(rootJob, { ...common, id: 'd', index: -1, kind: 'components' });
  assert.equal(rootJob.title.title, null);
  for (const r of [named, plain, gone, rootJob]) assert.doesNotMatch(JSON.stringify(r.title.kids), /mas_/);
});

test('activity shows compact cancellation while running and the result when done', async () => {
  const element = () => ({ hidden: false, style: {}, classList: { toggle() {} }, replaceChildren() {} });
  const row = () => Object.fromEntries(['title', 'meta', 'pill', 'prog', 'acts', 'cancel', 'cancelHint', 'why', 'err', 'warn', 'res', 'det', 'sum', 'msg', 'pctEl', 'bar', 'fill'].map((k) => [k, element()]));
  const scope = { ...i18n, ...fmt, S: { logs: [] }, instance: () => null, setText: (el, text) => { el.text = text; }, attr() {}, h: element, icon: element };
  vm.runInNewContext(moduleBody(await read('panels.js')) + '\nglobalThis.render = updateJob;', scope);
  const r = row();
  const common = { id: 'one', index: 2, created_at: '2026-11-05T00:00:00Z', finished_at: '2026-11-05T00:00:02Z' };
  scope.render(r, { ...common, kind: 'disk-compact', state: 'running', finished_at: undefined, progress: { done: 1, total: 10 } });
  assert.equal(r.acts.hidden, false);
  assert.equal(r.cancel.text, '取消整理');
  assert.match(r.meta.text, /已进行/);
  scope.render(r, { ...common, kind: 'disk-compact', state: 'done', result: { before_on_disk_bytes: 2 ** 54, after_on_disk_bytes: 2 ** 54, on_disk_delta_bytes: 1, freed_bytes: 0 } });
  assert.match(r.res.text, /增加 1 B/);
  assert.equal(r.acts.hidden, true);
  assert.equal(r.pill.text, '完成');
  assert.match(r.meta.text, /用时/);
});
