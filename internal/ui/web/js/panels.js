// The top bar's 组件 (the check and the components) and 问题反馈 (export logs, recent tasks and messages).

import { t, comma, stop, gap, quote, cap, enumComma } from './i18n.js';
import { h, icon, btn, keyed, showError, setText, attr } from './dom.js';
import { api } from './api.js';
import { S, update, subscribe, instance, jobsSorted, ksuOffered } from './store.js';
import { openDialog } from './ui.js';
import { fold } from './fold.js';
import { openSettings } from './forms.js';
import { openComponentFetch, activeJob, latestJob, progressText, createExportPanel, loadDiagnostics, storeBox, fillStoreBox, ksuBox, fillKSUBox } from './diagnostics.js';
import { KIND, KIND_ICON, STATE, STATE_TONE, clock, dur, label, quoted, defaultName, parseTime, pct, stripInst, stopMethod, diskCompactText, playStoreText, ksuText, gles32Text } from './format.js';
import * as A from './actions.js';

// what to do about a failure: a plain line under its reason (no box, no icon: the same as in 组件)
const advice = (text) => h('div', { class: 'job-adv', text });

// ---- check
let refreshAgain = false;

// The check is the host's and the root's, the same for every instance (host memory is not checked).
// refresh: a new check, not the cached one. Asked while one runs (components just installed), it runs again after.
export async function runCheck(refresh) {
  if (S.checking) {
    if (refresh) refreshAgain = true;
    return;
  }
  S.checking = true;
  S.checkError = null;
  update();
  try {
    S.check = await api.get('/api/check' + (refresh ? '?refresh=1' : ''));
    S.checkedAt = Date.now();
  } catch (e) {
    S.checkError = e;
  }
  S.checking = false;
  update();
  if (refreshAgain) {
    refreshAgain = false;
    runCheck(true);
  }
}

function checkSummary(c) {
  if (!c) return null;
  const items = c.items || [];
  const blockers = items.filter((x) => x.blocking && x.ok === false);
  const hints = items.filter((x) => (x.ok === false && !x.blocking) || x.ok == null);
  const tone = !c.ready || blockers.length ? 'err' : hints.length ? 'warn' : 'ok';
  return { tone, blockers, hints, n: items.length };
}

// One way to say a state in 组件 (ModAVD/ModAVD#381): the pill at the right end of the row. A failed item that does
// not block the boot is only a hint (yellow, not red, and it does not pulse: nothing is running).
function itemView(it) {
  if (it.ok === false && !it.blocking) return ['warn is-still', cap(t('提示'))];
  return it.ok ? ['ok', cap(t('通过'))] : it.ok === false ? ['err', cap(t('未通过'))] : ['idle', cap(t('未查'))];
}

// what needs doing first: blocking failures, then hints, then not checked, then passed (server order within each)
const RANK = (it) => (it.ok === false ? (it.blocking ? 0 : 1) : it.ok == null ? 2 : 3);

// the required components the 组件 item is about: the emulator has its own item (internal/emu/check.go)
const missingRequired = (c) => (c?.components || []).filter((x) => !x.optional && !x.installed && x.id !== 'emulator');

// A check item: its name and the pill on one line, below it what was found and what to do, all of it for an item that
// did not pass (the words to follow), at most three lines for a passed one. The 组件 item only says how many are
// missing: the list below names them, with 补全组件.
function checkRow() {
  const r = { title: h('span', { class: 'row-title' }), pill: h('span', { class: 'pill' }), desc: h('p', { class: 'row-desc' }) };
  r.el = h('li', { class: 'row check-item', tabindex: '-1' }, r.title, r.pill, r.desc);
  return r;
}

function fillCheckRow(r, it) {
  let [tone, word] = itemView(it);
  const components = it.id === 'components' && it.ok === false;
  if (components && activeJob('components')) [tone, word] = ['warn', cap(t('正在补全'))];
  attr(r.pill, 'class', 'pill tone-' + tone);
  setText(r.pill, word);
  attr(r.pill, 'title', it.blocking ? null : t('不影响开机'));
  setText(r.title, it.title);
  const n = components ? missingRequired(S.check).length : 0;
  const text = n ? t('缺 {n} 个必需组件', { n }) : [it.reason, it.ok !== true && it.advice].filter(Boolean).join(stop() + gap());
  setText(r.desc, text);
  r.desc.hidden = !text;
  attr(r.desc, 'title', it.ok !== true && it.advice && !n ? text : null);
}

// 补全组件, the last row of 必需组件 while a required component is missing: what it does in one line and the button
// (license dialog); the running job's progress with 取消; when the last fetch failed, why and 重试. Built once, updated.
function fetchRow() {
  const b = { id: '' };
  b.go = btn('btn btn-secondary btn-sm', null, openComponentFetch);
  b.note = h('span', { class: 'row-desc', text: t('先显示许可协议，同意后下载（约 1.5 GB）') });
  b.text = h('span');
  b.running = h('div', { class: 'diag-running', role: 'status', hidden: true }, h('span', { class: 'spin' }), b.text,
    btn('btn btn-ghost btn-sm', t('取消'), () => b.id && A.cancelJob(b.id)));
  b.err = h('div', { class: 'form-error', role: 'alert', hidden: true });
  b.idle = h('div', { class: 'fetch-go' }, b.note, b.go);
  b.el = h('div', { class: 'row comp-fetch' }, b.err, b.running, b.idle);
  return b;
}

function fillFetchRow(b) {
  const run = activeJob('components');
  const last = run ? null : latestJob('components');
  const failed = last && last.state === 'failed' ? last : null;
  b.running.hidden = !run;
  b.idle.hidden = !!run;
  if (run) {
    b.id = run.id;
    setText(b.text, progressText(run));
  }
  const sig = failed ? failed.id : '';
  if (b.sig !== sig) {
    b.sig = sig;
    if (failed) showError(b.err, { message: t('补全组件没有成功：{reason}', { reason: failed.error?.message || t('原因未知') }), advice: failed.error?.advice });
    b.err.hidden = !failed;
    b.go.replaceChildren(icon(failed ? 'refresh' : 'download'), failed ? t('重试') : t('补全组件'));
  }
}

// 电脑检查: the summary (the page's one emphasis), then two lists: the check items (what did not pass on top, the
// passed ones folded into one row) and 必需组件 (unfolded while one is missing, with 补全组件 as its last row); when
// it was checked and 重新检查 in a small line under them.
function checkPanel() {
  const sum = h('div', { class: 'check-sum' });
  const box = h('div', { class: 'form-error', role: 'alert', hidden: true });
  const list = h('ul', { class: 'check-list' });
  const passList = h('ul', { class: 'check-list' });
  const passText = h('span');
  const passed = fold('passed', [passText], passList);
  passed.el.hidden = true;
  const checks = h('div', { class: 'group' }, list, passed.el);
  const compsCount = h('span', { class: 'muted' });
  const compRows = h('div');
  const fetch = fetchRow();
  const comps = fold('comps', [h('span', { class: 'row-title', text: t('必需组件') }), compsCount], compRows, fetch.el);
  const compsBox = h('div', { class: 'group', hidden: true }, comps.el);
  const when = h('span', { class: 'check-when' });
  const again = btn('btn btn-ghost btn-sm', null, () => runCheck(true));
  const rows = new Map();
  const passRows = new Map();
  const sigs = [];

  const render = () => {
    const c = S.check;
    if (sigs[0] !== S.checking) {
      sigs[0] = S.checking;
      again.replaceChildren(S.checking ? h('span', { class: 'spin' }) : icon('refresh'), S.checking ? t('正在检查…') : t('重新检查'));
      attr(again, 'aria-busy', S.checking || null);
      attr(again, 'aria-disabled', S.checking || null);
    }
    setText(when, S.checking ? t('要几秒：硬件加速检查和 Vulkan 探测') : S.checkedAt ? t('检查于 {time}', { time: clock(S.checkedAt) }) : '');
    if (S.checkError) showError(box, S.checkError);
    box.hidden = !S.checkError;
    if (!c) {
      if (S.checking && !list.firstChild) {
        sum.replaceChildren(h('div', { class: 'sk sk-row' }));
        list.replaceChildren(...[1, 2, 3, 4, 5, 6, 7].map(() => h('li', { class: 'row sk sk-row' })));
        sum.classList.add('skel');
        list.classList.add('skel');
      }
      checks.hidden = !list.firstChild; // no check could run: the error only, no empty list
      return;
    }
    if (list.classList.contains('skel')) {
      list.replaceChildren();
      list.classList.remove('skel');
      sum.classList.remove('skel');
    }
    const s = checkSummary(c);
    // all passed: only the verdict, quietly (the list right under it has the count)
    const [head, line] = {
      err: [t('暂时不能开机'), t('{blockers} 项必需检查没通过，按下面的建议处理后再检查一次。', { blockers: s.blockers.length })],
      warn: [t('可以开机，有提示'), t('{hints} 项需要留意，不影响开机。', { hints: s.hints.length })],
      ok: [t('这台电脑可以开机'), ''],
    }[s.tone];
    sum.className = 'check-sum tone-' + s.tone;
    sum.replaceChildren(icon({ ok: 'ok', warn: 'alert', err: 'bad' }[s.tone]), h('div', null, h('strong', { text: head }), line && h('span', { text: line })));

    const items = [...(c.items || [])].sort((a, b) => RANK(a) - RANK(b));
    const good = items.filter((x) => x.ok === true);
    keyed(list, rows, items.filter((x) => x.ok !== true), (it) => it.id, checkRow, fillCheckRow);
    keyed(passList, passRows, good, (it) => it.id, checkRow, fillCheckRow);
    passed.el.hidden = !good.length;
    checks.hidden = !items.length;
    setText(passText, good.length === items.length ? t('{n} 项都已通过', { n: good.length }) : t('其余 {n} 项已通过', { n: good.length }));

    const cs = (c.components || []).filter((x) => !x.optional);
    compsBox.hidden = !cs.length;
    const fetching = !!activeJob('components');
    const sig = JSON.stringify([cs, fetching]);
    if (sig !== sigs[1]) {
      // unfolded when a component is missing (again); folded by hand, it stays so while nothing changes
      if (cs.some((x) => !x.installed) && JSON.stringify(cs) !== sigs[2]) comps.el.open = true;
      sigs[1] = sig;
      sigs[2] = JSON.stringify(cs);
      setText(compsCount, t('{n} / {total} 已安装', { n: cs.filter((x) => x.installed).length, total: cs.length }));
      compRows.replaceChildren(...cs.map((x) => {
        const [tone, word] = x.installed ? ['ok', t('已安装')] : fetching && x.id !== 'emulator' ? ['warn', t('正在补全')] : ['err', t('缺少')];
        return h('div', { class: 'row comp-row' },
          h('span', { text: x.name }),
          h('span', { class: 'v', text: [x.version, x.build].filter(Boolean).join(' · ') }),
          h('span', { class: 'pill tone-' + tone, text: cap(word) }));
      }));
    }
    // 补全组件 only where the 组件 item did not pass (the emulator comes with the package, not from a fetch)
    const needsFetch = (c.items || []).some((x) => x.id === 'components' && x.ok === false);
    fetch.el.hidden = !needsFetch;
    if (needsFetch) fillFetchRow(fetch);
  };
  // focus(id): the row of that check item, the passed ones unfolded first when it is among them (ModAVD/ModAVD#368:
  // 组件 opened from a refused 开机 lands on the item that did not pass); null when there is no such row
  const focus = (id) => {
    const failed = rows.get(id);
    if (failed) return failed.el;
    const ok = passRows.get(id);
    if (!ok) return null;
    passed.el.open = true;
    return ok.el;
  };
  const un = subscribe(render);
  render();
  if (!S.check && !S.checking) runCheck(false);
  return { body: h('div', null, sum, box, checks, compsBox, h('div', { class: 'check-foot' }, when, again)), dispose: un, focus };
}

// The optional components of the root, one list: the Google Play Store's files and KernelSU's (when this root offers
// it), each a row that unfolds to what it is and its buttons, then any other optional component the server lists.
// box(target) is the row of 'playStore' or 'ksu' while it is shown.
function optionalPanel() {
  const store = storeBox('check');
  const ksu = ksuBox();
  const error = h('div', { class: 'form-error', role: 'alert', hidden: true });
  const list = h('div', { class: 'opt-list', 'data-empty': t('正在读取组件状态…') });
  const group = h('div', { class: 'group' }, store.el, ksu.el, list);
  let components;
  let shownError;
  const render = () => {
    store.el.hidden = !S.components?.play_store;
    if (!store.el.hidden) fillStoreBox(store);
    ksu.el.hidden = !ksuOffered();
    if (!ksu.el.hidden) fillKSUBox(ksu);
    if (shownError !== S.componentsError) {
      shownError = S.componentsError;
      if (shownError) showError(error, shownError);
      error.hidden = !shownError;
    }
    if (components !== S.components) {
      components = S.components;
      const rows = (components?.components || []).filter((component) => component.optional && (component.id !== 'play-store' || !components.play_store));
      list.replaceChildren(...rows.map((component) => h('div', { class: 'row comp-row' },
        h('span', { text: component.name || component.id }),
        h('span', { class: 'v', text: [component.version, component.build].filter(Boolean).join(' · ') }),
        h('span', { class: 'pill tone-' + (component.installed ? 'ok' : 'idle'),
          text: cap(component.installed ? t('已安装') : t('未安装')) }))));
    }
    list.hidden = !list.childElementCount && !!(components || shownError);
    group.hidden = store.el.hidden && ksu.el.hidden && list.hidden;
  };
  const un = subscribe(render);
  render();
  loadDiagnostics().catch(() => {});
  const box = (target) => {
    const b = target === 'playStore' ? store : target === 'ksu' ? ksu : null;
    return b && !b.el.hidden ? b : null;
  };
  return { body: h('div', null, error, group), dispose: un, render, box };
}

// The item that keeps the root from booting: the first blocking check that did not pass, else 组件 when a required
// component is missing; null while the root can boot.
function blocker() {
  const c = S.check;
  if (!c || c.ready !== false) return null;
  const first = (c.items || []).find((x) => x.blocking && x.ok === false);
  return first ? first.id : (c.components || []).some((x) => !x.installed && !x.optional) ? 'components' : null;
}

// ---- 组件: 电脑检查 (what blocks a boot, the required components and 补全组件) above, 可选组件 below
let comps = null;

// openComponents(target): the dialog at target: a check item id (its row), 'playStore' or 'ksu' (that block, once the
// components are read), or nothing: the item that keeps the root from booting, else the top. A click handler passes
// an event: ignored.
export function openComponents(target) {
  if (typeof target !== 'string') target = null;
  if (!comps?.ctl.isTop()) {
    const previous = comps;
    const check = checkPanel();
    const optional = optionalPanel();
    const sections = [[t('电脑检查'), check, 'components-check'], [t('可选组件'), optional, 'components-optional']].map(([title, panel, id]) =>
      h('section', { class: 'manager-section', 'aria-labelledby': id }, h('h3', { class: 'sec-title', id, text: title, tabindex: '-1' }), panel.body));
    const ctl = openDialog({ title: t('组件'), cls: 'dlg-check', light: true, body: h('div', { class: 'dlg-body' }, sections) });
    const self = { ctl, sections, check, optional, pending: null };
    // a block of 可选组件 shows up once GET /api/components answers: go there then (the first render after it)
    self.un = subscribe(() => { if (self.pending) goOptional(self); });
    comps = self;
    ctl.onClose.push(() => { check.dispose(); optional.dispose(); self.un(); comps = previous; });
  }
  if (target === 'playStore' || target === 'ksu') {
    comps.pending = target;
    goOptional(comps);
    return;
  }
  comps.pending = null;
  const item = target || blocker();
  const row = item && comps.check.focus(item);
  const destination = row || comps.sections[0].firstElementChild;
  destination.focus({ preventScroll: true });
  // a row: only as far as needed, so the summary above it stays in sight when it fits
  destination.scrollIntoView({ block: row ? 'nearest' : 'start' });
}

function goOptional(c) {
  c.optional.render();
  const box = c.optional.box(c.pending);
  if (!box) return;
  c.pending = null;
  box.el.open = true; // its row unfolded: the buttons are inside
  const element = [box.get || box.download, box.own].find((button) =>
    button && !button.disabled && !button.closest?.('[hidden]') && button.getAttribute('aria-disabled') !== 'true') || box.sum || box.el;
  element.scrollIntoView({ block: 'nearest' });
  element.focus({ preventScroll: true });
}

// The 组件 chip in the top bar: plain while the root can boot; red, glowing on and off, while it cannot (ModAVD/ModAVD#381:
// no banner on the main page). Its name says why: the missing components and the other checks that did not pass.
export function renderComponentsChip(chip) {
  const c = S.check;
  const blocked = !!c && c.ready === false;
  let why = [];
  if (blocked) {
    const missing = (c.components || []).filter((x) => !x.installed && !x.optional).map((x) => x.name);
    const failed = (c.items || []).filter((x) => x.blocking && x.ok === false && !(x.id === 'components' && missing.length));
    why = [missing.length && t('缺少的组件：') + gap() + missing.join(enumComma()), ...failed.map((x) => x.title + t('未通过'))].filter(Boolean);
  }
  // the reasons are sentences of their own (中文 。, English ". "), not a comma list that puts a capital letter after a comma
  const name = blocked ? t('组件') + ' · ' + [t('这个目录现在还不能开机'), ...why].join(stop() + gap()) : t('组件');
  chip.classList.toggle('is-alarm', blocked);
  attr(chip, 'aria-label', name);
  attr(chip, 'title', name);
}

// ---- 问题反馈 lights up for what went wrong just now (ModAVD/ModAVD#381, the maintainer on 12-02: no failure box under
// the cards; 「在问题反馈哪里闪红然后点进去提示」「就那种动态类的」). A problem is a task of this manager that failed (any
// kind: 开机, 关机, 新建, 补全组件, 导入, 导出 …; one the user canceled is not), or an instance left 新建失败 with no task
// of this manager behind it (created from the command line). What always holds (软件渲染, disk space) is no problem here.
// Seen: once 问题反馈 lists it in front of the user (the drawer opened, at it). The keys seen are kept in this browser
// profile, per root folder, the last SEEN_MAX of them: a reload does not light the chip up again for the same ones.
const SEEN_MAX = 100;
const rootDir = () => S.info?.root?.root || S.list?.root || '';
const seenStore = (root) => 'modavd.feedback.seen:' + root;
let seen = null; // { root, keys }

// the keys seen on this root; null until the root is known (nothing lights up, nothing is marked before that)
function seenKeys() {
  const root = rootDir();
  if (!root) return null;
  if (seen?.root !== root) {
    let keys = [];
    try { keys = JSON.parse(localStorage.getItem(seenStore(root)) || '[]'); } catch { keys = []; } // storage blocked: nothing seen yet
    seen = { root, keys: new Set(Array.isArray(keys) ? keys.filter((k) => typeof k === 'string') : []) };
  }
  return seen;
}

// the instances that read 新建失败 with no 新建 / 重试初始化 task of this manager behind them (a canceled one counts:
// the user stopped it), by number
function createFailures() {
  const jobs = [...S.jobs.values()];
  return (S.list?.instances || []).filter((inst) => inst.status === 'create_failed'
    && !jobs.some((j) => j.index === inst.index && (j.kind === 'create' || j.kind === 'resume')));
}

const jobName = (j) => {
  if (j.index < 0) return cap(KIND[j.kind] || j.kind);
  const inst = instance(j.index);
  return cap(KIND[j.kind] || j.kind) + gap() + quote(inst ? label(inst) : defaultName(j.index));
};

// The problems, newest task first, then the 新建失败 instances; key: what 「seen」 remembers (a job id with its time: the
// ids start over with the manager; an instance by number, name and its creation error).
export function problems() {
  const out = jobsSorted().filter((j) => j.state === 'failed').map((j) => ({ key: `job:${j.id}@${j.created_at || ''}`, job: j.id, text: jobName(j) }));
  for (const inst of createFailures()) {
    out.push({ key: `create:${inst.index}:${inst.name || ''}:${inst.creation_log || inst.creation_error || ''}`, inst: inst.index, text: quote(label(inst)) });
  }
  return out.slice(0, SEEN_MAX); // what the record can hold: more than that could never all be seen
}

// the problems not seen yet
export function unseenProblems() {
  const s = seenKeys();
  return s ? problems().filter((p) => !s.keys.has(p.key)) : [];
}

// The keys are kept oldest first and the record is cut at its front, so the newest failures are what stays: the ones
// marked now go in at the end, the oldest of them first (problems() is newest first, and at most SEEN_MAX long).
function markSeen(list) {
  const s = seenKeys();
  const fresh = s ? list.filter((p) => !s.keys.has(p.key)) : [];
  if (!fresh.length) return;
  for (const p of [...list].reverse()) {
    s.keys.delete(p.key);
    s.keys.add(p.key);
  }
  const keys = [...s.keys].slice(-SEEN_MAX);
  s.keys = new Set(keys);
  try { localStorage.setItem(seenStore(s.root), JSON.stringify(keys)); } catch { /* storage blocked: seen until a reload */ }
  update();
}

// The 问题反馈 chip: red and glowing like 组件 while a problem has not been seen, its name saying which; plain after.
// No dot and no count on it (nor a dot on 组件): the red of the chip is the whole signal.
export function renderFeedbackChip(chip) {
  const fresh = unseenProblems();
  const tasks = fresh.filter((p) => p.job);
  const creates = fresh.filter((p) => p.inst != null);
  const why = [tasks.length && t('{n} 个任务失败：', { n: tasks.length }) + gap() + tasks.map((p) => p.text).join(enumComma()),
    creates.length && t('{n} 台实例新建失败：', { n: creates.length }) + gap() + creates.map((p) => p.text).join(enumComma())].filter(Boolean);
  const name = why.length ? t('问题反馈') + ' · ' + why.join(stop() + gap()) : t('问题反馈');
  chip.classList.toggle('is-alarm', !!why.length);
  attr(chip, 'aria-label', name);
  attr(chip, 'title', name);
}

// ---- 问题反馈: 导出日志 and 最近任务和消息 (the check moved to 组件)
let feedback = null;

// target: the section (0 导出日志, 1 最近任务和消息); job: a task's row there, inst: a 新建失败 instance's row
function showFeedback(target, { job, inst } = {}) {
  if (!feedback?.ctl.isTop()) {
    const previous = feedback;
    const logs = createExportPanel();
    const activity = activityPanel();
    const panels = [[t('导出日志'), logs], [t('最近任务和消息'), activity]];
    const sections = panels.map(([title, panel]) => h('section', { class: 'manager-section' },
      h('h3', { class: 'sec-title', text: title, tabindex: '-1' }), panel.body));
    const ctl = openDialog({ title: t('问题反馈'), cls: 'dlg-check', light: true, body: h('div', { class: 'dlg-body' }, sections) });
    feedback = { ctl, sections, activity };
    ctl.onClose.push(() => { for (const [, panel] of panels) panel.dispose(); feedback = previous; });
  }
  // the row landed on stays marked while the dialog is open (a mouse click gives it the focus but no focus ring, and the
  // row above may read the same): one mark at a time
  const row = feedback.activity.row(job) || feedback.activity.instRow(inst) || null;
  if (feedback.target && feedback.target !== row) {
    feedback.target.classList.remove('is-target');
    feedback.target.removeAttribute('aria-current');
  }
  feedback.target = row;
  if (row) {
    row.classList.add('is-target');
    row.setAttribute('aria-current', 'true');
  }
  const destination = row || feedback.sections[target].firstElementChild;
  destination.focus({ preventScroll: true });
  destination.scrollIntoView({ block: 'start' });
}

// openFeedback: 问题反馈, at 导出日志; while a problem has not been seen, at the newest one in 最近任务和消息 instead (a
// failed task before a 新建失败 instance). The instances' own export is gone: the logs are exported from here only.
export function openFeedback() {
  const fresh = unseenProblems();
  if (!fresh.length) return showFeedback(0);
  const p = fresh.find((x) => x.job) || fresh[0];
  showFeedback(1, { job: p.job, inst: p.inst });
}

// openActivity: 问题反馈 at 最近任务和消息, at the row of job (a task id) when it is listed, else at the row of inst (an
// instance number: a 新建失败 instance with no task, listed on top), else at the section's top. A card's 开机失败 /
// 新建失败 label and a toast's 查看详情 come here; landing on a row is what a click on the glowing 问题反馈 does, and
// seen is the same too (listed is seen).
export function openActivity(job, inst) { showFeedback(1, { job, inst }); }

// ---- activity
function activityPanel() {
  const list = h('ul', { class: 'jobs' });
  const empty = h('div', { class: 'act-empty' }, icon('pulse'), h('p', { text: t('还没有任务') }),
    h('p', { class: 'muted', text: t('新建、开机、关机、安装 APK 和磁盘操作都会显示在这里。') }));
  const logBox = h('div', { class: 'loglines', role: 'log', 'aria-label': t('最近的消息'), 'data-empty': t('暂无消息') });
  const rows = new Map();
  let shown = 0;
  let first = null;

  const render = () => {
    // 新建失败 instances with no task first (the same row as a task), then the tasks, newest first
    const items = [...createFailures().map((inst) => ({ key: 'create:' + inst.index, inst })), ...jobsSorted().map((job) => ({ key: job.id, job }))];
    empty.hidden = items.length > 0;
    keyed(list, rows, items, (x) => x.key, (x) => (x.inst ? createFailRow(x.inst) : jobRow(x.job)),
      (r, x) => (x.inst ? fillCreateFailRow(r, x.inst) : updateJob(r, x.job)));
    // what is listed here is in front of the user: seen (问题反馈 goes plain again)
    markSeen(problems());
    // messages: append what is new; rebuild when the buffer was trimmed at the front
    const logs = S.logs;
    if (logs[0] !== first || logs.length < shown) { logBox.replaceChildren(); shown = 0; first = logs[0]; }
    if (logs.length !== shown) {
      const atEnd = logBox.scrollHeight - logBox.scrollTop - logBox.clientHeight < 24;
      logBox.append(...logs.slice(Math.max(shown, logs.length - 200)).map(logLine));
      while (logBox.childNodes.length > 200) logBox.firstChild.remove();
      shown = logs.length;
      if (atEnd) logBox.scrollTop = logBox.scrollHeight;
    }
    for (const r of rows.values()) if (r.det) fillJobLog(r);
  };
  const un = subscribe(render);
  render();
  logBox.scrollTop = logBox.scrollHeight;
  return { body: h('div', null, list, empty, h('h4', { class: 'sec-title', text: t('消息') }), logBox),
    row: (id) => (id ? rows.get(id)?.el : null), instRow: (i) => (i == null ? null : rows.get('create:' + i)?.el), dispose: un };
}

// An instance left 新建失败 with no task behind it, in the row of a task: which one, 新建失败, why and what to do.
function createFailRow() {
  const r = {};
  r.title = h('div', { class: 'job-title' });
  r.err = h('div', { class: 'job-err' });
  r.el = h('li', { class: 'job', tabindex: '-1' },
    h('div', { class: 'job-head' }, h('span', { class: 'job-ic' }, icon(KIND_ICON.create)), h('div', { class: 'job-titles' }, r.title),
      h('span', { class: 'pill tone-err', text: cap(t('新建失败')) })),
    r.err);
  return r;
}

function fillCreateFailRow(r, inst) {
  setText(r.title, cap(KIND.create) + gap() + quote(label(inst)));
  attr(r.title, 'title', `${inst.name} · ${t('编号 {index}', { index: inst.index })}`);
  const tip = inst.creation_log ? t('点「重试初始化」再做一次，或在「更多」里删除这台实例；日志 {log}', { log: inst.creation_log })
    : t('点「重试初始化」再做一次，或在「更多」里删除这台实例');
  const sig = (inst.creation_error || '') + tip;
  if (r.sig === sig) return;
  r.sig = sig;
  r.err.replaceChildren(h('strong', { text: inst.creation_error || t('初始化没做完') }), advice(tip));
}

const logLine = (l) => h('span', { class: 'll ' + (l.level === 'error' || l.level === 'warn' ? l.level : '') },
  h('span', { class: 'll-t', text: clock(l.time) }), l.msg);

function jobRow(j) {
  const r = { id: j.id };
  r.title = h('div', { class: 'job-title' });
  r.meta = h('div', { class: 'job-meta' });
  r.why = h('div', { class: 'job-why', hidden: true });
  r.pill = h('span', { class: 'pill' });
  r.msg = h('span');
  r.pctEl = h('span');
  r.fill = h('i');
  r.bar = h('div', { class: 'bar' }, r.fill);
  r.prog = h('div', { class: 'job-prog' }, h('div', { class: 'job-msg' }, r.msg, r.pctEl), r.bar);
  r.err = h('div', { class: 'job-err' });
  r.warn = h('ul', { class: 'job-warn' });
  r.res = h('div', { class: 'job-res' });
  r.cancel = btn('btn btn-secondary btn-sm', t('取消等待'), () => A.cancelJob(j.id));
  r.cancelHint = h('span', { class: 'muted', text: t('只停止等待，模拟器会继续开机。') });
  r.acts = h('div', { class: 'job-acts' }, r.cancel, r.cancelHint);
  r.logs = h('div', { class: 'loglines', 'data-empty': t('暂无消息') });
  r.sum = h('span');
  r.det = fold('job-log', [r.sum], r.logs).el;
  r.det.addEventListener('toggle', () => fillJobLog(r));
  r.el = h('li', { class: 'job', tabindex: '-1' },
    h('div', { class: 'job-head' }, h('span', { class: 'job-ic' }, icon(KIND_ICON[j.kind] || 'pulse')), h('div', { class: 'job-titles' }, r.title, r.meta, r.why), r.pill),
    r.prog, r.err, r.warn, r.res, r.acts, r.det);
  return r;
}

function updateJob(r, j) {
  // components / collect-info belong to the root (index -1): no instance name
  const rootJob = j.index < 0;
  const inst = rootJob ? null : instance(j.index);
  const name = rootJob ? '' : inst ? label(inst) : defaultName(j.index);
  if (r.name !== name) {
    r.name = name;
    r.title.replaceChildren(rootJob ? cap(KIND[j.kind] || j.kind) : cap(KIND[j.kind] || j.kind) + gap() + quote(name));
  }
  // the name the user gave is what is shown; the file name and the number are the hover text, as on the card
  attr(r.title, 'title', inst ? `${inst.name} · ${t('编号 {index}', { index: inst.index })}` : null);
  const running = j.state === 'running';
  const t0 = parseTime(j.created_at);
  const took = t0 && ((parseTime(j.finished_at) || Date.now()) - t0) / 1000;
  const tookText = !took ? '' : running ? t('已进行 {time}', { time: dur(took) }) : t('用时 {time}', { time: dur(took) });
  setText(r.meta, clock(j.created_at) + (tookText ? ' · ' + tookText : ''));
  setText(r.pill, STATE[j.state] || j.state);
  attr(r.pill, 'class', 'pill tone-' + (STATE_TONE[j.state] || 'idle'));

  r.prog.hidden = !running;
  if (running) {
    const p = j.progress;
    // 补全 / 移除 Google Play 商店 report no percentage while they run (done 0 of 1000)
    const n = j.kind === 'playstore-install' || j.kind === 'playstore-uninstall' || j.kind.startsWith('gles32-') ? null : pct(p);
    setText(r.msg, (p && stripInst(p.message)) || (j.kind === 'stop' ? t('正在关机…') : j.kind === 'install' ? t('正在安装…')
      : j.kind === 'disk-compact' ? t('正在整理磁盘…') : j.kind === 'clone' ? t('正在复制实例…')
      : j.kind === 'playstore-install' ? t('正在补全 Google Play 商店…') : j.kind === 'playstore-uninstall' ? t('正在移除 Google Play 商店…')
      : j.kind === 'gles32-on' ? t('正在开启报告 GLES 3.2…') : j.kind === 'gles32-off' ? t('正在关闭报告 GLES 3.2…')
      : j.kind === 'playstore-import' ? t('正在核对文件…') : t('进行中…')));
    setText(r.pctEl, n == null ? '' : Math.round(n) + '%');
    r.bar.classList.toggle('indet', n == null);
    r.fill.style.width = n == null ? '' : n.toFixed(1) + '%';
  }
  const cancelBackend = j.kind === 'import-game' || j.kind === 'components' || j.kind === 'collect-info' || j.kind === 'playstore-import';
  r.acts.hidden = !(running && (j.kind === 'start' || j.kind === 'disk-compact' || j.kind === 'clone' || cancelBackend));
  setText(r.cancel, j.kind === 'disk-compact' ? t('取消整理') : j.kind === 'clone' ? t('取消复制') : cancelBackend ? t('取消') : t('取消等待'));
  r.cancelHint.hidden = j.kind === 'disk-compact' || j.kind === 'clone' || cancelBackend;

  // 已取消: say why (stopped waiting, or a 关机 cut the boot short)
  const why = j.state === 'canceled' && j.error ? j.error.message || '' : '';
  setText(r.why, why);
  r.why.hidden = !why;

  const e = j.state === 'failed' && j.error;
  r.err.hidden = !e;
  // 内存不够 is the one failure a setting fixes: 调小内存 opens the instance's settings at 内存
  const mem = !!e && e.code === 'insufficient_memory' && !!inst;
  const esig = e ? [e.message, e.advice, mem].join('\n') : '';
  if (r.esig !== esig) {
    r.esig = esig;
    r.err.replaceChildren(e ? h('strong', { text: e.message || t('没有成功') }) : '', e && e.advice ? advice(e.advice) : '',
      mem ? h('div', { class: 'job-links' }, btn('link-btn', t('调小内存'), () => openSettings(j.index, 'memory'))) : '');
  }
  const warns = [...new Set([...(j.warnings || []), ...((j.result && j.result.warnings) || [])])];
  r.warn.hidden = !warns.length;
  if (r.wsig !== warns.join()) {
    r.wsig = warns.join();
    r.warn.replaceChildren(...warns.map((w) => h('li', null, icon('alert'), h('span', { text: w }))));
  }
  const res = j.state === 'done' ? resultText(j) : '';
  setText(r.res, res);
  r.res.hidden = !res;

  let n = 0;
  for (const l of S.logs) if (l.job_id === j.id) n++;
  r.det.hidden = !n;
  if (r.n !== n) setText(r.sum, t('过程（{n} 条）', { n: (r.n = n) }));
}

function fillJobLog(r) {
  if (!r.det.open) return;
  const lines = S.logs.filter((l) => l.job_id === r.id);
  if (r.logs.childNodes.length === lines.length) return;
  r.logs.replaceChildren(...lines.map(logLine));
  r.logs.scrollTop = r.logs.scrollHeight;
}

function resultText(j) {
  const r = j.result;
  if (!r) return '';
  if (j.kind === 'stop') return stopMethod(r.method) + (r.seconds ? comma() + dur(r.seconds) : '') + stop();
  if (j.kind === 'install') {
    const name = r.package || r.apk || 'APK';
    return r.output ? t('已装好 {name}（{output}）', { name, output: r.output.trim() }) : t('已装好 {name}', { name });
  }
  if (j.kind === 'disk-compact') return diskCompactText(r);
  if (j.kind === 'clone') return r.instance ? t('已复制成{copy}', { copy: quoted(r.instance, r.instance.index) }) : '';
  if (j.kind === 'components') return t('组件补全完成。');
  if (j.kind === 'collect-info') return r.zip_path ? t('问题包：{path}', { path: r.zip_path }) : t('问题包已生成。');
  if (j.kind.startsWith('playstore-')) return playStoreText(j.kind, r);
  if (j.kind.startsWith('ksu-')) return ksuText(j.kind, r);
  if (j.kind.startsWith('gles32-')) return gles32Text(j.kind, r);
  if (!r.launched) return t('模拟器本来就在运行，只重做了开机后的设置。');
  return [t('安卓开机 {boot}，共 {total}', { boot: dur(r.boot_seconds || 0), total: dur(r.total_seconds || 0) }), r.first_boot && t('完成了首次初始化'),
    r.zygote_restarted && t('挂了客体库补丁（安卓框架重启过一次）')].filter(Boolean).join(comma()) + stop();
}
