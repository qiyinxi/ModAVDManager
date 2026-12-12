// New instance, settings drawer, delete confirmation.

import { t, tNode, gap, semi, cap, enumComma } from './i18n.js';
import { h, icon, btn, ibtn, showError, attr, setText } from './dom.js';
import { api } from './api.js';
import { S, update, subscribe, instance, lastJob } from './store.js';
import { openDialog, toast } from './ui.js';
import { quoted, label, ownTitle, defaultName, uptime, fmtBytes } from './format.js';
import * as A from './actions.js';

const MEM = [3072, 4096, 5120, 6144, 8192];
const CPU = [2, 4, 6];
const FPS = [60, 30, 15];
const RESOLUTION_DPI = new Map([[1080, 280], [720, 240]]);
const DPI = [160, 240, 280, 320, 400, 480];
const ORIENTATION = [['landscape', t('横屏')], ['portrait', t('竖屏')]];
// ModAVD/ModAVD#373: when boots get a sound card; 'window' leaves it out of headless boots (AUTO-MAS, scripts)
const SOUND = [['always', t('一直开启')], ['window', t('只在带窗口时开启')], ['off', t('不开启')]];
const INDEXES = [0, 1, 2, 3, 4, 6, 7, 8, 9];
const MIN12 = t('约 1⁠–⁠2 分钟');
const CREATE_TIME = t('一般要几分钟');
const settingsOpen = new Map();

// the form parts the other dialogs (proxy.js) use too
export const hint = (text, id) => h('p', { class: 'f-hint', text, id });
export const cell = (...kids) => h('div', { class: 'f-ctl' }, kids);
export const inputRow = (text, el, ...more) => [h('label', { class: 'f-label', for: (el.id ? el : el.querySelector('input')).id, text }), cell(el, ...more)];

function selectField(id, name, text, options, current) {
  const el = h('select', { class: 'select', id, name },
    options.map(([value, text]) => h('option', { value: String(value), text })));
  el.value = String(current);
  return { el, field: h('label', null, h('span', { text }), el) };
}

function selectRow(id, text, help, fields) {
  return h('div', { class: 'select-row' },
    h('span', { class: 'f-label', id, text }),
    h('div', { class: 'select-controls', role: 'group', 'aria-labelledby': id, 'aria-describedby': id + '-h' },
      h('div', { class: 'select-grid' }, fields.map(({ field }) => field)),
      typeof help === 'string' ? hint(help, id + '-h') : help));
}

function performanceFields(prefix, { memory_mb = 6144, cpu = 6, fps = 60 } = {}) {
  const controls = [
    select('memory_mb', t('内存'), MEM, memory_mb, n => n % 1024 ? n + ' MB' : n / 1024 + ' GB'),
    select('cpu', 'CPU', CPU, cpu, n => n === 1 ? t('1 核') : t('{n} 核', { n })),
    select('fps', t('帧率'), FPS, fps, n => n + ' Hz'),
  ];
  const help = prefix === 's'
    ? t('下次开机生效。60 是默认；30 给锁 30 帧的游戏，帧间隔最匀；15 只适合纯挂机，整个系统都是 15 帧')
    : t('60 是默认；30 给锁 30 帧的游戏，帧间隔最匀；15 只适合纯挂机，整个系统都是 15 帧');
  return {
    row: selectRow(prefix + '-performance', t('性能'), help, controls),
    values: () => Object.fromEntries(controls.map(({ el }) => [el.name, Number(el.value)])),
    changes: () => Object.fromEntries(controls.filter(({ el, current }) => Number(el.value) !== current)
      .map(({ el }) => [el.name, Number(el.value)])),
  };

  function select(name, text, presets, current, label) {
    const choices = presets.includes(current) ? presets : [...presets, current];
    const options = choices.map(value => [value, value === 0 ? '—' : label(value)]);
    return { ...selectField(prefix + '-' + name, name, text, options, current), current };
  }
}

function displayFields(prefix, { resolution = 1080, dpi_setting, orientation } = {}) {
  const initial = { resolution, dpi: dpi_setting || RESOLUTION_DPI.get(resolution), orientation: orientation || 'landscape' };
  const resolutionSelect = select('resolution', t('分辨率'), Array.from(RESOLUTION_DPI.keys(), (value) => [value, value + 'p']));
  const dpiSelect = select('dpi', 'DPI', DPI.map((dpi) => [dpi, String(dpi)]));
  const orientationSelect = select('orientation', t('方向'), ORIENTATION);
  resolutionSelect.el.addEventListener('change', () => {
    dpiSelect.el.value = String(RESOLUTION_DPI.get(Number(resolutionSelect.el.value)));
  });
  const values = () => ({ resolution: Number(resolutionSelect.el.value), dpi: Number(dpiSelect.el.value), orientation: orientationSelect.el.value });
  // the title-bar rotate button exists only with a window: not offered on create or while running headless
  const plainHelp = t('下次开机生效。换分辨率时 DPI 会改成对应的默认值。自动化工具里的分辨率也要跟着改。');
  const rotateHelp = t('下次开机生效。要立即转屏，请点模拟器标题栏的旋转按钮。换分辨率时 DPI 会改成对应的默认值，自动化工具的分辨率也要跟着改。');
  const helpEl = hint(prefix === 's' ? rotateHelp : plainHelp, prefix + '-display-h');
  return {
    row: selectRow(prefix + '-display', t('显示'), helpEl, [resolutionSelect, dpiSelect, orientationSelect]),
    values,
    headless(on) {
      if (prefix !== 's') return;
      const text = on ? plainHelp : rotateHelp;
      if (helpEl.textContent !== text) helpEl.textContent = text;
    },
    syncOrientation(saved) {
      if (saved === initial.orientation) return false;
      if (orientationSelect.el.value === initial.orientation) orientationSelect.el.value = saved;
      initial.orientation = saved;
      return true;
    },
    changes() {
      const current = values();
      const out = {};
      const resolutionChanged = current.resolution !== initial.resolution;
      if (resolutionChanged) out.resolution = current.resolution;
      if (resolutionChanged || current.dpi !== initial.dpi) out.dpi = current.dpi;
      if (current.orientation !== initial.orientation) out.orientation = current.orientation;
      return out;
    },
  };

  function select(name, text, options) {
    return selectField(prefix + '-' + name, name, text, options, initial[name]);
  }
}

// Data disk (ModAVD#153): 自动扩盘 (the default: 256 GB from the start, the host only pays for what is written) or a
// size the user sets; the size box shows only for the latter. minGB: the smallest size (16, or the current size in
// the settings: it can only grow). value(quiet) is {auto: true}, {auto: false, gb}, or null after showing the error
// (quiet: no error shown).
const DISK_AUTO_GB = 256;
const DISK_MAX_GB = 512;
function diskField(prefix, mode, gb, minGB) {
  const id = prefix + '-disk';
  const labelId = id + '-l';
  const startAuto = mode !== 'manual';
  const num = h('input', { class: 'input', id, type: 'number', min: String(minGB), max: String(DISK_MAX_GB), step: '1',
    value: String(startAuto ? Math.max(minGB, 64) : gb), inputmode: 'numeric', 'aria-describedby': id + '-h', 'aria-label': t('数据盘大小') });
  const size = h('span', { class: 'with-suffix' }, num, h('span', { class: 'suffix', text: 'GB' }));
  const hintEl = hint('', id + '-h');
  const err = h('p', { class: 'f-err', id: id + '-e', role: 'alert', hidden: true });
  const radios = [['auto', t('自动扩盘')], ['manual', t('指定大小')]].map(([v]) =>
    h('input', { type: 'radio', name: prefix + '-diskmode', value: v, checked: (v === 'auto') === startAuto }));
  const seg = h('div', { class: 'seg', role: 'radiogroup', 'aria-labelledby': labelId },
    radios.map((r, k) => h('label', null, r, h('span', { text: k === 0 ? t('自动扩盘') : t('指定大小') }))));
  const isAuto = () => radios[0].checked;
  const clear = () => {
    if (err.hidden) return;
    err.hidden = true;
    hintEl.hidden = false;
    attr(num, 'aria-invalid', null);
    attr(num, 'aria-describedby', id + '-h');
  };
  const sync = () => {
    size.hidden = isAuto();
    hintEl.textContent = isAuto() ? t('一开始就是 {gb} GB，按实际写入占电脑硬盘，不用管大小', { gb: DISK_AUTO_GB })
      : t('{min}–{max} GB，以后只能改大；快满时会提醒', { min: minGB, max: DISK_MAX_GB });
    clear();
  };
  seg.addEventListener('change', sync);
  num.addEventListener('input', clear);
  sync();
  const value = (quiet) => {
    if (isAuto()) return { auto: true };
    const n = Number(num.value);
    if (num.value.trim() && Number.isInteger(n) && n >= minGB && n <= DISK_MAX_GB) return { auto: false, gb: n };
    if (quiet) return null;
    err.replaceChildren(icon('alert'), h('span', { text: t('要填 {min}–{max} 之间的整数（单位 GB）', { min: minGB, max: DISK_MAX_GB }) }));
    err.hidden = false;
    hintEl.hidden = true;
    attr(num, 'aria-invalid', true);
    attr(num, 'aria-describedby', id + '-e');
    num.focus();
    return null;
  };
  return { rows: [h('span', { class: 'f-label', id: labelId, text: t('数据盘') }), cell(seg, size, hintEl, err)], value };
}

export const errorBox = () => h('div', { class: 'form-error', role: 'alert', hidden: true });

export function setBusy(b, busy, text) {
  if (!b.idle) b.idle = [...b.childNodes];
  attr(b, 'aria-busy', busy || null);
  attr(b, 'aria-disabled', busy || null);
  b.replaceChildren(...(busy ? [h('span', { class: 'spin' }), h('span', { text })] : b.idle));
}

// Runs one submit: busy button, the API call, then close + toast, or the error inside the dialog.
export async function submit(ctl, b, text, box, work, onFail) {
  if (ctl.busy || b.getAttribute('aria-disabled') === 'true') return;
  ctl.busy = true;
  box.hidden = true;
  setBusy(b, true, text);
  try {
    const msg = await work();
    update();
    ctl.busy = false;
    ctl.close();
    toast(msg);
  } catch (e) {
    ctl.busy = false;
    setBusy(b, false);
    if (onFail) onFail();
    showError(box, e);
  }
}

// ---- create
export function openCreate() {
  if (!S.list) return;
  const used = new Set(S.list.instances.map((x) => x.index));
  const free = INDEXES.filter((i) => !used.has(i));
  if (!free.length) {
    toast({ tone: 'info', title: t('已经有 9 台实例了'), text: t('最多 9 台（编号 0–9，5 除外）。删掉不用的实例再新建。') });
    return;
  }
  const title = h('input', { class: 'input', id: 'c-title', maxlength: '40', autocomplete: 'off', placeholder: t('明日方舟 · 主号') });
  // the number is always picked by the server (the first free one); the dialog no longer offers a choice
  const titleHint = hint(t('不填就显示「{name}」，以后可以随时改', { name: defaultName(free[0]) }));
  // 数量 (ModAVD#240): several are made one after another on the smallest free numbers, the name numbered
  const countHintText = t('1–{n} 台；几台时按编号一台建好再建下一台，名称后面加序号', { n: free.length });
  const count = h('input', { class: 'input', id: 'c-count', type: 'number', min: '1', max: String(free.length), step: '1', value: '1', inputmode: 'numeric', 'aria-describedby': 'c-count-h' });
  const countHint = hint(countHintText, 'c-count-h');
  count.addEventListener('input', () => { attr(count, 'aria-invalid', null); countHint.textContent = countHintText; });
  const disk = diskField('c', 'auto', 64, 16);
  const performance = performanceFields('c');
  const display = displayFields('c');
  // language and time zone: none here, the server sets both once from Windows (ModAVD/ModAVD#372)
  const box = errorBox();
  const ok = h('button', { class: 'btn btn-primary', type: 'submit' }, icon('plus'), h('span', { text: t('新建') }));
  const ctl = openDialog({
    title: t('新建实例'), sub: t('每台实例是一台独立的安卓模拟器，可以各登录一个游戏账号。'), cls: 'dlg-create', form: true, focus: '#c-title',
    body: h('div', { class: 'dlg-body' }, h('div', { class: 'fields' },
      inputRow(t('名称'), title, titleHint),
      free.length > 1 && inputRow(t('数量'), count, countHint),
      performance.row,
      display.row,
      disk.rows), box),
    actions: { ok },
    onSubmit() {
      const d = disk.value();
      if (d === null) return;
      const n = free.length > 1 ? Number(count.value) : 1;
      if (!Number.isInteger(n) || n < 1 || n > free.length) {
        attr(count, 'aria-invalid', true);
        countHint.textContent = t('要填 1–{n} 之间的整数', { n: free.length });
        count.focus();
        return;
      }
      submit(ctl, ok, t('正在新建…'), box, async () => {
        const { resolution, dpi, orientation } = display.values();
        // a job: the setup boots the instance headless for a few minutes; its card shows the progress
        const res = await api.post('/api/instances', {
          ...performance.values(),
          title: title.value.trim() || undefined,
          // no size: 自动扩盘
          resolution, dpi,
          orientation: orientation === 'portrait' ? 'portrait' : undefined, data_partition_gb: d.auto ? undefined : d.gb,
          count: n > 1 ? n : undefined,
        });
        // several: a job each, run one after another by the server (the later ones wait in 问题反馈's 最近任务)
        for (const job of res.jobs || [res]) {
          A.onJob(job);
          S.watch.add(job.id);
        }
        if (res.jobs) return { title: t('正在依次新建 {n} 台实例', { n: res.jobs.length }), text: t('按编号一台做完再建下一台，每台{time}；进度在「问题反馈」的最近任务里，关掉窗口也会在后台做完。', { time: CREATE_TIME }) };
        return { title: t('正在新建实例 {index}', { index: res.index }), text: t('后台无头开机做完初始化后关机，{time}；关掉窗口也会在后台做完。', { time: CREATE_TIME }) };
      });
    },
  });
}

// ---- settings
// field: 'memory' focuses the memory choice (「调小内存」 on a 内存不够 failure in 问题反馈)
export function openSettings(i, field) {
  const inst0 = instance(i);
  if (!inst0 || settingsOpen.has(i)) return;
  const cfg = inst0.config || {};
  const initTitle = ownTitle(inst0);
  const initDiagnostics = inst0.diagnostics === true;
  const title = h('input', { class: 'input', id: 's-title', maxlength: '40', autocomplete: 'off', value: initTitle, placeholder: defaultName(i) });
  const diagnostics = h('input', { type: 'checkbox', id: 's-diagnostics', checked: initDiagnostics, 'aria-describedby': 's-diagnostics-h' });
  const initKeepalive = cfg.app_keepalive === true;
  const keepalive = h('input', { type: 'checkbox', id: 's-keepalive', checked: initKeepalive, 'aria-describedby': 's-keepalive-h' });
  const initSound = SOUND.some(([v]) => v === cfg.sound) ? cfg.sound : 'off';
  const sound = h('select', { class: 'select', id: 's-sound', name: 'sound', 'aria-describedby': 's-sound-h' },
    SOUND.map(([value, text]) => h('option', { value, text })));
  sound.value = initSound;
  const boss = bossKeyField(inst0.boss_key || '', () => dirty());
  const runNote = h('div', { class: 'note-box tone-warn', role: 'status' }, icon('info'), h('span', { text: t('实例运行中，内存、CPU、帧率、分辨率、DPI、数据盘和声音在下次开机生效。诊断设置立即生效。') }));
  const kv = h('dl', { class: 'kv' });
  const diskAuto0 = cfg.data_disk_mode !== 'manual';
  const diskGB0 = cfg.data_partition_gb || 16;
  // the size can only grow
  const disk = diskField('s', cfg.data_disk_mode, diskGB0, Math.max(16, diskGB0));
  const performance = performanceFields('s', cfg);
  const display = displayFields('s', cfg);
  // language and time zone are Android's own after the first boot: no fields here (ModAVD/ModAVD#372)
  const box = errorBox();
  const save = h('button', { class: 'btn btn-primary', type: 'submit', 'aria-disabled': 'true' }, h('span', { text: t('保存') }));
  const del = btn('btn btn-danger-ghost left', [icon('trash'), t('删除…')], () => { if (!instance(i).running) openDelete(i); });
  let confirmation = null;
  const ctl = openDialog({
    title: t('设置'), sub: label(inst0), cls: 'drawer', form: true,
    focus: field === 'memory' ? '#s-memory_mb' : '#s-title',
    body: h('div', { class: 'dlg-body' }, runNote,
      h('h3', { class: 'sec-title', text: t('可以修改') }),
      h('div', { class: 'fields' },
        inputRow(t('名称'), title, hint(t('不填就显示「{name}」', { name: defaultName(i) }))),
        performance.row,
        display.row,
        disk.rows,
        inputRow(t('声音'), sound,
          hint(t('一直开启：带窗口和无头开机都有声音；只在带窗口时开启：无头开机（AUTO-MAS、脚本）不带声卡，省 CPU；不开启：都没有声音。下次开机生效，有声卡时会多占一些 CPU。'), 's-sound-h')),
        inputRow(t('应用保活'), h('span', { class: 'checkbox p-switch' }, keepalive),
          hint(t('下次开机生效。关闭时，第三方应用退到后台满 60 秒后结束，切回前台会取消计时。'), 's-keepalive-h')),
        inputRow(t('诊断模式'), h('span', { class: 'checkbox p-switch' }, diagnostics),
          hint(t('立即生效。历史日志上限 4 GiB、客体内存最多增加 48 MiB；日志可能包含账号信息，仅保存在本机。'), 's-diagnostics-h')),
        boss.row),
      box,
      h('h3', { class: 'sec-title', text: t('实例信息') }), kv),
    actions: { left: del, ok: save },
    onSubmit: saveSettings,
  });
  settingsOpen.set(i, ctl);

  function changes() {
    const out = {};
    if (title.value.trim() !== initTitle) out.title = title.value.trim();
    if (diagnostics.checked !== initDiagnostics) out.diagnostics = diagnostics.checked;
    if (keepalive.checked !== initKeepalive) out.app_keepalive = keepalive.checked;
    if (sound.value !== initSound) out.sound = sound.value;
    if (boss.changed()) out.boss_key = boss.value();
    Object.assign(out, performance.changes(), display.changes());
    // 自动扩盘 or a size; an invalid size is no change yet (saving shows the error)
    const d = disk.value(true);
    if (d && d.auto && !diskAuto0) out.data_disk_auto = true;
    else if (d && !d.auto && (diskAuto0 || d.gb !== diskGB0)) out.data_partition_gb = d.gb;
    return out;
  }
  function dirty() {
    if (!ctl.busy) attr(save, 'aria-disabled', Object.keys(changes()).length ? null : true);
  }
  ctl.form.addEventListener('input', dirty);
  ctl.form.addEventListener('change', dirty);
  // a broken saved section still stops the instance's launch: say so, though there are no fields for it
  if (inst0.regional && inst0.regional.error) showError(box, { message: t('语言/时区配置无效：{error}', { error: inst0.regional.error }), advice: t('修正 mas-avd.json 的 regional 设置后重试。') });

  async function saveSettings() {
    if (ctl.busy || save.getAttribute('aria-disabled') === 'true') return;
    if (disk.value() === null) return;
    const pending = changes();
    if (pending.diagnostics === false) {
      ctl.busy = true;
      diagnostics.disabled = true;
      box.hidden = true;
      setBusy(save, true, t('正在读取清理范围…'));
      try {
        const preview = await api.get(`/api/instances/${i}/diagnostics/preview`);
        if (ctl.closed) return;
        if (!preview || preview.index !== i || !Number.isSafeInteger(preview.files) || preview.files < 0 || !Number.isSafeInteger(preview.bytes) || preview.bytes < 0) {
          throw new Error(t('读不到诊断日志清理范围，请稍后重试'));
        }
        if (!await confirmDisable(preview)) return;
      } catch (e) {
        showError(box, e);
        return;
      } finally {
        ctl.busy = false;
        diagnostics.disabled = false;
        setBusy(save, false);
        dirty();
      }
      if (ctl.closed) return;
    }
    return submit(ctl, save, t('正在保存…'), box, async () => {
      const r = await api.patch(`/api/instances/${i}`, pending);
      const k = S.list.instances.findIndex((x) => x.index === i);
      if (k >= 0 && r.instance) S.list.instances[k] = r.instance;
      if (r.boss_key_taken) {
        // saved, but another program has the key: say so (the settings page marks it too)
        return { tone: 'warn', title: t('已保存，但老板键用不了'), text: t('{boss_key} 被别的程序占了，在设置里换一个。', { boss_key: r.instance.boss_key }) };
      }
      if ('diagnostics' in pending) {
        let text = t('诊断模式已开启，立即生效。');
        if (!pending.diagnostics) {
          const cleanup = r.diagnostics_cleanup;
          text = cleanup ? t('诊断模式已关闭，已清理 {files} 个文件（{bytes}）。', { files: cleanup.files, bytes: fmtBytes(cleanup.bytes) }) : t('诊断模式已关闭。');
        }
        if (r.applies_next_boot && Object.keys(pending).some((k) => k !== 'diagnostics')) text += t('其他设置在下次开机生效。');
        if (r.warnings && r.warnings.length) text += gap() + r.warnings.join(semi());
        return { title: t('已保存'), text };
      }
      return r.applies_next_boot ? { title: t('已保存，下次开机生效'), text: t('实例正在运行，这次开机还是原来的设置。') } : { title: t('已保存') };
    }, dirty);
  }

  function confirmDisable(preview) {
    return new Promise((resolve) => {
      let accepted = false;
      const desc = 's-diagnostics-off-' + i;
      const ok = h('button', { class: 'btn btn-danger', type: 'submit' }, h('span', { text: t('关闭并清理日志') }));
      const confirm = openDialog({
        title: t('关闭诊断模式？'), form: true, alert: true, desc,
        body: h('div', { class: 'dlg-body' }, h('p', { id: desc, text: t('预计清理 {files} 个日志文件（{bytes}）。', { files: preview.files, bytes: fmtBytes(preview.bytes) }) })),
        actions: { ok },
        onSubmit() { accepted = true; confirm.close(); },
      });
      confirmation = confirm;
      confirm.onClose.push(() => { confirmation = null; resolve(accepted); });
    });
  }

  let sig = '';
  const render = () => {
    const inst = instance(i);
    if (!inst) { ctl.close(); return; }
    if (display.syncOrientation(inst.config?.orientation || 'landscape')) dirty();
    display.headless(inst.running && inst.window === false);
    runNote.hidden = !inst.running;
    attr(del, 'aria-disabled', inst.running || null);
    del.title = inst.running ? t('先关机才能删除') : '';
    const rows = infoRows(inst);
    const s = JSON.stringify(rows.map((r) => r.slice(0, 3)));
    if (s === sig) return;
    sig = s;
    kv.replaceChildren(...rows.flatMap(([k, v, extra, act]) => [h('dt', { text: cap(k) }),
      h('dd', null, h('span', { class: extra === 'mono' ? 'v mono' : 'v' }, v, extra && extra !== 'mono' && h('span', { class: 'dim', text: extra })), act)]));
  };
  const un = subscribe(render);
  render();
  ctl.onClose.push(() => { if (confirmation) confirmation.close(); un(); settingsOpen.delete(i); });
}

// ---- boss key (ModAVD/ModAVD#101)
// The key a KeyboardEvent.code stands for, as the manager writes it ("1", "A", "F5", "Num0", "PageUp"); '' when a boss
// key cannot use it. The code is the key's place, not its character: Ctrl+Alt+Shift+1 stays "1" on any layout.
const NAMED_KEYS = { Space: 'Space', PageUp: 'PageUp', PageDown: 'PageDown', End: 'End', Home: 'Home', Insert: 'Insert',
  Delete: 'Delete', ArrowLeft: 'Left', ArrowUp: 'Up', ArrowRight: 'Right', ArrowDown: 'Down' };
export function bossKeyName(code) {
  let m;
  if ((m = /^Digit([0-9])$/.exec(code))) return m[1];
  if ((m = /^Key([A-Z])$/.exec(code))) return m[1];
  if ((m = /^F([1-9]|1[0-9]|2[0-4])$/.exec(code))) return 'F' + m[1];
  if ((m = /^Numpad([0-9])$/.exec(code))) return 'Num' + m[1];
  return NAMED_KEYS[code] || '';
}

// bossKeyOf is the key combination of a keydown: { key } ("Ctrl+Alt+Shift+1"), { partial } while only modifiers are
// held, { error } for one a boss key cannot be, or null for keys the field lets through (Tab moves on).
export function bossKeyOf(e) {
  const mods = [e.ctrlKey && 'Ctrl', e.altKey && 'Alt', e.shiftKey && 'Shift'].filter(Boolean);
  if (e.metaKey || e.key === 'Meta' || e.key === 'OS') return { error: t('Win 的组合 Windows 自己留着用，换一个') };
  if (['Control', 'Alt', 'Shift', 'AltGraph'].includes(e.key)) return { partial: mods.join('+') };
  if (e.key === 'Tab' && !e.ctrlKey && !e.altKey) return null;
  const name = bossKeyName(e.code);
  if (!name) return { error: t('这个键不能用：要数字、字母、F1–F24、小键盘数字或 Home / End 这类键') };
  if (!mods.length) return { error: t('至少要带 Ctrl、Alt、Shift 中的一个') };
  return { key: [...mods, name].join('+') };
}

// bossKeyField is the 老板键 row of the settings drawer: click the field and press the combination; the × clears it.
// A key is tried at once (POST /api/boss-keys/check) and marked when another program has it. Hidden when this
// manager has no boss keys (not Windows).
function bossKeyField(initial, onChange) {
  let value = initial;
  const input = h('input', { class: 'input', id: 's-bosskey', readonly: true, autocomplete: 'off', value: initial,
    placeholder: t('无'), 'aria-describedby': 's-bosskey-h' });
  const warn = h('span', { class: 'bk-warn', role: 'img', title: t('这个键被别的程序占了，换一个'), 'aria-label': t('这个键被别的程序占了，换一个'), hidden: true }, icon('alert'));
  const clear = ibtn('x', t('清空老板键（这台不要老板键）'), () => set(''));
  const err = h('p', { class: 'f-err', role: 'alert', hidden: true });
  const help = hint(t('点一下输入框，再按想用的组合，至少带 Ctrl、Alt、Shift 中的一个。按一下藏起这台的窗口，再按一下叫回来；几台用同一个键就一起藏、一起显示。立即生效；关掉管理器窗口后留在托盘，照样能用。'), 's-bosskey-h');
  const label = h('label', { class: 'f-label', for: 's-bosskey', text: t('老板键') });
  const ctl = cell(h('span', { class: 'bosskey' }, input, clear, warn), err, help);
  label.hidden = ctl.hidden = true;
  let seq = 0;
  const check = async (key) => {
    const n = ++seq;
    if (!key) { warn.hidden = true; return; }
    try {
      const r = await api.post('/api/boss-keys/check', { key });
      if (n === seq) warn.hidden = !r.taken;
    } catch { if (n === seq) warn.hidden = true; }
  };
  function set(key) {
    err.hidden = true;
    value = key;
    input.value = key;
    onChange();
    check(key);
  }
  input.addEventListener('keydown', (e) => {
    const k = bossKeyOf(e);
    if (!k) return;
    e.preventDefault();
    e.stopPropagation();
    if (k.partial !== undefined) { input.value = k.partial ? k.partial + '+…' : value; return; }
    if (k.error) {
      input.value = value;
      err.replaceChildren(icon('alert'), h('span', { text: k.error }));
      err.hidden = false;
      return;
    }
    set(k.key);
  });
  // letting go of the modifiers without a key puts the value back
  input.addEventListener('keyup', (e) => { if (!e.ctrlKey && !e.altKey && !e.shiftKey) input.value = value; });
  input.addEventListener('blur', () => { input.value = value; });
  api.get('/api/boss-keys').then((r) => {
    if (!r || !r.supported) return;
    label.hidden = ctl.hidden = false;
    warn.hidden = !initial || !(r.taken || []).includes(initial);
  }).catch(() => {});
  return { row: [label, ctl], value: () => value, changed: () => value !== initial };
}

function infoRows(inst) {
  const p = inst.ports || {};
  const cfg = inst.config || {};
  const shm = inst.screencap || {};
  const port = S.list && S.list.adb_server_port;
  return [
    [t('编号'), String(inst.index)],
    [t('状态'), inst.status === 'online' ? t('运行中 · PID {pid} · {uptime}', { pid: inst.pid, uptime: uptime(inst.started_at) }) : inst.status === 'starting' ? t('开机中 · PID {pid}', { pid: inst.pid }) : t('已关机')],
    [t('adb 地址'), inst.adb_address, 'mono', ibtn('copy', t('复制 adb 地址'), () => A.copy(inst.adb_address))],
    [t('序列号'), inst.serial, port ? t('私有 adb server {port} 上', { port }) : ''],
    [t('端口'), t('控制台 {console} · adb {adb} · gRPC {grpc}', { console: p.console, adb: p.adb, grpc: p.grpc })],
    [t('数据盘'), cfg.data_disk_mode === 'manual' ? t('{gb} GB（指定大小）', { gb: cfg.data_partition_gb }) : t('自动扩盘（{gb} GB）', { gb: cfg.data_partition_gb }),
      inst.data_space && inst.data_space.host_bytes >= 0 ? t('电脑上实际占 {size}', { size: fmtBytes(inst.data_space.host_bytes) }) : ''],
    [t('显示'), cfg.width ? `${cfg.width}×${cfg.height} · ${cfg.dpi} dpi` : '—'],
    [t('渲染器'), inst.renderer || cap(inst.initialized ? t('未知') : t('首次开机后才知道')), inst.software_renderer ? t('软件渲染（没有可用的显卡驱动）') : ''],
    [t('截图共享内存'), shm.shm || '—', shm.shm ? (shm.shm_ready ? t('已就绪') : t('未就绪')) : ''],
    [t('首次初始化'), inst.initialized ? t('已完成') : t('还没做（首次开机时做，{time}）', { time: MIN12 })],
    // the record in mas-avd.json (InstanceInfo.play_store, play_store_partial); the card's 「更多操作」 menu adds or removes it
    inst.play_store_partial ? [t('Google Play 商店'), t('只装了一部分'), t('上次补全中途失败，没能全部撤回：在「更多操作」里移除，或者再补全一次')]
      : [t('Google Play 商店'), inst.play_store ? t('已补全') : t('没有'), inst.play_store ? '' : t('要用的话在实例的「更多操作」菜单里补全')],
    [t('报告 GLES 3.2'), cap(inst.gles32 ? t('开（实验）') : t('关')), inst.gles32 ? t('只改报的版本，实际渲染仍是 3.1；在「更多操作」里关闭') : t('实验功能，要用的话在实例的「更多操作」菜单里开启')],
    [t('路径'), inst.path, 'mono', ibtn('folder', t('打开实例目录'), () => A.openFolder('instance', inst.index))],
  ];
}

// ---- delete
export function openDelete(i) {
  const inst = instance(i);
  if (!inst) return;
  const who = quoted(inst);
  const descId = 'd-desc-' + i;
  const chk = h('input', { type: 'checkbox', id: 'd-ok' });
  // running: say so and offer the 关机 right here (the note hides by itself once the instance is off)
  const stopBtn = h('button', { class: 'btn btn-secondary btn-sm', type: 'button' });
  stopBtn.addEventListener('click', () => { if (stopBtn.getAttribute('aria-disabled') !== 'true') A.stop(i); });
  const runNote = h('div', { class: 'note-box tone-warn has-act', role: 'status' }, icon('alert'),
    h('span', { class: 'nb-text', text: t('实例正在运行，先关机才能删除。') }), stopBtn);
  const box = errorBox();
  const del = h('button', { class: 'btn btn-danger', type: 'submit', 'aria-disabled': 'true' }, icon('trash'), h('span', { text: t('永久删除') }));
  const ctl = openDialog({
    title: t('删除实例？'), cls: 'dlg-delete', form: true, focus: '#d-ok', alert: true, desc: descId,
    lead: h('span', { class: 'dlg-lead tone-err' }, icon('trash')),
    body: h('div', { class: 'dlg-body' },
      h('p', { class: 'danger-text', id: descId }, ...tNode(t('{who}会连同里面装的游戏、登录状态和所有数据一起永久删除，不能恢复。'), { who: h('strong', { text: who }) })),
      h('div', { class: 'path-box', text: inst.path }), runNote,
      h('label', { class: 'checkbox danger' }, chk, h('span', { text: t('我明白，所有数据都会删除') })), box),
    actions: { ok: del },
    onSubmit() {
      if (!chk.checked) chk.focus();
      submit(ctl, del, t('正在删除…'), box, async () => {
        await api.del(`/api/instances/${i}?confirm=1`);
        S.list.instances = S.list.instances.filter((x) => x.index !== i);
        const s = settingsOpen.get(i);
        if (s) s.close();
        return { title: t('已删除{who}', { who }) };
      }, sync);
    },
  });
  let stopSig = '';
  function sync() {
    const cur = instance(i);
    if (!cur) return;
    runNote.hidden = !cur.running;
    const job = lastJob(i, true);
    const stopping = S.pending[i] === 'stop' || cur.busy === 'stopping' || (job && job.kind === 'stop');
    if (stopSig !== String(stopping)) {
      stopSig = String(stopping);
      stopBtn.replaceChildren(...(stopping ? [h('span', { class: 'spin' }), h('span', { text: t('正在关机…') })] : [icon('power'), h('span', { text: t('关机') })]));
      attr(stopBtn, 'aria-busy', stopping || null);
      attr(stopBtn, 'aria-disabled', stopping || null);
    }
    if (!ctl.busy) attr(del, 'aria-disabled', chk.checked && !cur.running ? null : true);
  }
  chk.addEventListener('change', sync);
  ctl.onClose.push(subscribe(sync));
  sync();
}

// ---- delete several (ModAVD#240): tick the instances (running ones cannot be ticked), the names to be deleted are
// listed, one confirmation; then they are deleted one after another and the toast says which were and which not
export function openDeleteMany() {
  if (!S.list) return;
  const picks = new Map();
  const listEl = h('div', { class: 'pick-list' });
  for (const inst of S.list.instances) {
    const c = h('input', { type: 'checkbox' });
    const note = h('span', { class: 'muted' });
    picks.set(inst.index, { c, note });
    listEl.append(h('label', { class: 'checkbox' }, c, h('span', { text: quoted(inst, inst.index) }), note));
  }
  const descId = 'dm-desc';
  const desc = h('p', { class: 'danger-text', id: descId });
  const chk = h('input', { type: 'checkbox', id: 'dm-ok' });
  const box = errorBox();
  const del = h('button', { class: 'btn btn-danger', type: 'submit', 'aria-disabled': 'true' }, icon('trash'), h('span', { text: t('永久删除') }));
  const selected = () => [...picks].filter(([, p]) => p.c.checked && !p.c.disabled).map(([i]) => i);
  const ctl = openDialog({
    title: t('批量删除实例'), cls: 'dlg-delete', form: true, alert: true, desc: descId,
    lead: h('span', { class: 'dlg-lead tone-err' }, icon('trash')),
    body: h('div', { class: 'dlg-body' }, hint(t('勾上要删除的实例；在运行的要先关机。')), listEl, desc,
      h('label', { class: 'checkbox danger' }, chk, h('span', { text: t('我明白，勾上的实例所有数据都会删除') })), box),
    actions: { ok: del },
    onSubmit() {
      const sel = selected();
      if (!sel.length || !chk.checked) { chk.focus(); return; }
      submit(ctl, del, t('正在删除…'), box, async () => {
        const done = [];
        const failed = [];
        for (const i of sel) {
          const who = quoted(instance(i), i);
          try {
            await api.del(`/api/instances/${i}?confirm=1`);
            done.push(who);
            S.list.instances = S.list.instances.filter((x) => x.index !== i);
            const s = settingsOpen.get(i);
            if (s) s.close();
          } catch (e) {
            failed.push(t('{who}没删：{reason}', { who, reason: e.message || String(e) }));
          }
        }
        const deleted = done.length ? t('已删除{names}', { names: done.join(enumComma()) }) : '';
        if (!failed.length) return { title: t('已删除 {n} 台实例', { n: done.length }), text: deleted };
        return { tone: 'err', title: t('{n} 台实例没删', { n: failed.length }), text: [...failed, deleted].filter(Boolean).join(semi()) };
      }, sync);
    },
  });
  function sync() {
    for (const [i, p] of picks) {
      const cur = instance(i);
      p.c.disabled = !cur || cur.running;
      if (p.c.disabled) p.c.checked = false;
      setText(p.note, !cur ? t('已删除') : cur.running ? t('运行中，先关机') : '');
    }
    const sel = selected();
    desc.replaceChildren(...(sel.length
      ? tNode(t('{who}会连同里面装的游戏、登录状态和所有数据一起永久删除，不能恢复。'), { who: h('strong', { text: sel.map((i) => quoted(instance(i), i)).join(enumComma()) }) })
      : [t('勾上要删除的实例。')]));
    if (!ctl.busy) attr(del, 'aria-disabled', sel.length && chk.checked ? null : true);
  }
  listEl.addEventListener('change', sync);
  chk.addEventListener('change', sync);
  ctl.onClose.push(subscribe(sync));
  sync();
}
