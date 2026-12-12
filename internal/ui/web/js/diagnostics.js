import { t, tNode, comma, stop, gap, colon, paren, cap, enumComma } from './i18n.js';
import { h, icon, btn, keyed, setText, showError, attr } from './dom.js';
import { S, update, subscribe, newestFirst } from './store.js';
import { api } from './api.js';
import { openDialog, toast, toastError, copyText } from './ui.js';
import { fmtBytes, label } from './format.js';
import { fold } from './fold.js';
import * as A from './actions.js';

// before a package exists; afterwards the panel shows the note that came with it (what is inside, what may be shared)
const PRIVACY_BEFORE = t('问题包只保存在这台电脑上，不会自动上传。生成以后，这里会写明包里有什么、哪些可以公开、哪些不要公开。');

const SOURCES = [['auto', t('自动')], ['googledownloads_cn', 'googledownloads_cn'], ['tencent', 'tencent'], ['google', 'google'], ['custom', t('自定义地址')]];

export function loadDiagnostics() {
  return api.get('/api/components').then((v) => { S.components = v; S.componentsError = null; update(); }).catch((e) => {
    S.componentsError = e;
    update();
    throw e;
  });
}

export const activeJob = (kind) => [...S.jobs.values()].filter((j) => j.kind === kind && j.state === 'running').sort(newestFirst)[0] || null;
export const latestJob = (kind) => [...S.jobs.values()].filter((j) => j.kind === kind).sort(newestFirst)[0] || null;

// The progress line of a components / collect-info job: the backend's own line when there is one (a download's
// already has the percentage, the sizes, the speed and the time left), else the step with the numbers.
export function progressText(j) {
  const x = j && j.progress;
  if (!x) return t('正在准备…');
  const m = (x.message || '').trim().replace(/\s{2,}/g, '  ');
  if (m) return m;
  const bits = [x.name || x.step || t('进行中')];
  if (x.total > 0) {
    const percent = Math.max(0, Math.min(100, Math.round((x.done || 0) * 100 / x.total)));
    bits.push(`${percent}%${paren(`${Math.round((x.done || 0) / 1048576)} / ${Math.round(x.total / 1048576)} MB`)}`);
  }
  return bits.join(' · ');
}

// a job just started from this window: its toast comes when it ends (the stream may have been faster than the POST)
function startJob(p) {
  return p.then((j) => {
    const seen = S.jobs.get(j.id);
    if (seen && seen.state !== 'running') A.notifyJob(seen);
    else {
      S.watch.add(j.id);
      A.onJob(j);
    }
    return j;
  });
}

const splitURLs = (v) => v.split(',').map((x) => x.trim()).filter(Boolean);

function licenseURL(source, urls) {
  const q = new URLSearchParams({ source });
  for (const u of urls) q.append('mirror_urls', u);
  return `/api/components/license?${q}`;
}

let licenseCtl = null;

// ---- Google Play 商店服务 (API.md "Google Play 商店"): the root's five files of the optional store, which an instance's
// 「补全 Google Play 商店」 puts in. 补全组件 downloads them when its box is ticked (Google's Play image, only the five
// files are kept); 「使用我自己的文件…」 imports that image's zip or the five files the user already has.
const STORE_FROM = { download: t('从 Google 官方下载'), import: t('用自己的文件导入') };
const MAX_IMPORT = 8; // the server's limit: the five files and the zip, with room for one given twice
let upload = null; // {n, bytes} while an import's files are being handed to the server

export const storeStatus = () => (S.components && S.components.play_store) || null;
export const ksuStatus = () => (S.components && S.components.kernelsu) || null;
const storeArchive = () => (storeStatus() || {}).archive || 'x86_64-34_r14.zip';
const storeDownload = () => `${(((storeStatus() || {}).download_bytes || 1510752654) / 1e9).toFixed(1)} GB`;
const storeInstallNote = () => (storeStatus() || {}).install_supported === false
  ? t('当前平台尚未开放实例内安装与移除。')
  : t('新建的实例不带商店，要用的实例在「更多操作」里补全。');

function storeReadyText(st) {
  const bits = [STORE_FROM[st.source], st.version && `r${st.version}`].filter(Boolean);
  return bits.length ? t('Google Play 商店服务已就绪（{bits}）', { bits: bits.join(comma()) }) : t('Google Play 商店服务已就绪');
}

const refusal = (message, advice) => Object.assign(new Error(message), { advice });

// importPlayStore hands the picked files to the server (each one a "file" part, like an APK upload) and starts the
// import job; its toast comes when it ends. The size and hash checks are the server's.
export async function importPlayStore(files) {
  files = [...files];
  if (!files.length) return null;
  if (activeJob('components') || activeJob('playstore-import') || activeJob('ksu-import') || upload) throw refusal(t('组件正在补全或导入'), t('等它做完再导入'));
  if (files.length > MAX_IMPORT) throw refusal(t('一次最多选 {max} 个文件', { max: MAX_IMPORT }), t('只要 Google Play 版镜像的压缩包 {file}，或者商店的五个文件', { file: storeArchive() }));
  const empty = files.find((f) => !f.size);
  if (empty) throw refusal(t('{name} 是空文件', { name: empty.name }), t('换成 Google Play 版镜像的压缩包，或者商店的五个文件'));
  const fd = new FormData();
  for (const f of files) fd.append('file', f, f.name);
  upload = { n: files.length, bytes: files.reduce((n, f) => n + f.size, 0) };
  update();
  try {
    return await startJob(api.post('/api/components/import-playstore', fd));
  } finally {
    upload = null;
    update();
  }
}

export async function importKernelSU(files) {
  files = [...files];
  if (!files.length) return null;
  if (activeJob('components') || activeJob('playstore-import') || activeJob('ksu-import') || upload) throw refusal(t('组件正在补全或导入'), t('等它做完再导入'));
  if (files.length > MAX_IMPORT) throw refusal(t('一次最多选 {max} 个文件', { max: MAX_IMPORT }), t('只要 KernelSU 的五个组件文件（kernelsu.ko、ksuinit、ksud、KernelSU.apk、meta-overlayfs.zip）'));
  const empty = files.find((f) => !f.size);
  if (empty) throw refusal(t('{name} 是空文件', { name: empty.name }), t('请重新选择有效的 KernelSU 组件文件'));
  const fd = new FormData();
  for (const f of files) fd.append('file', f, f.name);
  upload = { n: files.length, bytes: files.reduce((n, f) => n + f.size, 0) };
  update();
  try {
    return await startJob(api.post('/api/components/import-ksu', fd));
  } finally {
    upload = null;
    update();
  }
}

// What enabling KernelSU risks, said where it is offered (this block under 组件 and the question before 启用,
// kernelsu.js): games may notice the root, and the way back when the instance no longer boots (the instance's
// 移除 KernelSU, or `modavd ksu <i> uninstall`: back to the stock ramdisk, apps and data kept).
export const KSU_RISK = t('游戏和应用可能检测到 root，有的游戏会因此拒绝运行或处罚账号；导入的模块在客体内以 root 运行。启用后开不了机时，先关机，再在实例的「更多操作」里点「移除 KernelSU…」，或运行 modavd ksu <编号> uninstall，恢复原版启动。');
// The known issue said with it (ModAVD/ModAVD#311: its syscall hooks make every system call slower).
export const KSU_KNOWN_PERF = t('已知问题：启用 KernelSU 后系统调用会变慢，这台实例的性能会比不启用时低一些，见 {issue}。');
const KSU_PERF_ISSUE = 'https://github.com/ModAVD/ModAVD/issues/311';

const issueLink = (href, text) => h('a', { href, target: '_blank', rel: 'noopener noreferrer', text });

// The warning box with both, for this block and the question before 启用.
export function ksuRiskNote() {
  return h('div', { class: 'note-box tone-warn' }, icon('alert'),
    h('span', {}, KSU_RISK,
      h('br'), tNode(KSU_KNOWN_PERF, { issue: issueLink(KSU_PERF_ISSUE, 'ModAVD/ModAVD#311') })));
}

// unfold(b, busy): an optional component's row unfolds by itself when its own download or import starts, so its progress
// is in sight; folded by hand afterwards, it stays so
function unfold(b, busy) {
  if (busy && !b.wasBusy) b.el.open = true;
  b.wasBusy = busy;
}

// ksuBox: KernelSU in 组件's 可选组件 (ModAVD/ModAVD#368), a row of that list: its name and its pill; unfolded, the
// files still missing, what it needs, the risks, the same two buttons as the store's row (下载… first, 使用我自己的文件…
// after, disabled the same way, hidden once ready) and the file list. One fold: the former 详情 is this one.
export function ksuBox() {
  const b = { sig: null, mine: false };
  b.input = h('input', { type: 'file', multiple: true, accept: '.ko,.apk,.zip,*/*', hidden: true, tabindex: '-1', 'aria-hidden': 'true' });
  b.input.addEventListener('change', () => {
    const files = [...b.input.files];
    b.input.value = '';
    b.local = null;
    b.mine = true;
    importKernelSU(files).catch((e) => { b.local = e; b.sig = null; }).finally(() => { b.mine = false; fillKSUBox(b); });
    fillKSUBox(b);
  });
  b.download = btn('btn btn-secondary btn-sm', [icon('download'), t('下载…')], () => {
    if (b.download.getAttribute('aria-disabled') === 'true') return;
    startJob(api.post('/api/components/fetch-ksu', {})).catch(toastError);
  });
  b.own = btn('btn btn-ghost btn-sm', [icon('folder'), t('使用我自己的文件…')], () => { if (b.own.getAttribute('aria-disabled') !== 'true') b.input.click(); });
  b.pill = h('span', { class: 'pill tone-idle', text: t('没有') });
  b.state = h('p', { class: 'store-state tone-ok', hidden: true });
  b.missing = h('p', { class: 'store-note', hidden: true });
  b.text = h('span');
  b.cancel = btn('btn btn-ghost btn-sm', t('取消'), () => b.id && A.cancelJob(b.id));
  b.running = h('div', { class: 'diag-running', role: 'status', hidden: true }, h('span', { class: 'spin' }), b.text, b.cancel);
  b.err = h('div', { class: 'form-error', role: 'alert', hidden: true });
  b.choose = h('div', { class: 'diag-actions' }, b.download, b.own);
  b.note = h('p', { class: 'store-note' });
  b.risk = ksuRiskNote();
  b.links = h('ul', { class: 'ksu-files' });
  ({ el: b.el, sum: b.sum } = fold('opt-row', [h('span', { class: 'row-title', text: t('KernelSU 组件（实验）') }), b.pill],
    h('div', { class: 'fold-body' }, b.state, b.missing, b.note, b.risk, b.running, b.err, b.choose, b.links), b.input));
  fillKSUBox(b);
  return b;
}

export function fillKSUBox(b) {
  const st = ksuStatus();
  const ready = !!(st && st.ready);
  const imp = activeJob('ksu-import');
  const last = imp ? null : latestJob('ksu-import');
  const failed = b.local || (last && last.state === 'failed' ? last.error || {} : null);
  // the same as the store's block: both buttons wait while anything puts component files in place
  const busy = !!(imp || upload || activeJob('components') || activeJob('playstore-import'));
  const own = !!(imp || b.mine);
  setText(b.pill, cap(own ? t('进行中') : ready ? t('已就绪') : st ? t('没有') : t('未知')));
  b.pill.className = 'pill tone-' + (own ? 'warn' : ready ? 'ok' : 'idle');
  unfold(b, own);
  setText(b.note, t('导入 kernelsu.ko（需匹配当前内核 {ver}）、ksuinit、ksud、KernelSU.apk 与 meta-overlayfs.zip；就绪后可在实例的「更多操作」里启用 KernelSU 并导入模块。', { ver: (st && st.kernel_version) || '—' }));
  b.choose.hidden = ready;
  attr(b.download, 'aria-disabled', busy || !st?.download_available ? true : null);
  b.download.title = !st?.download_available ? t('正式模块尚未发布') : '';
  attr(b.own, 'aria-disabled', busy ? true : null);
  const missing = ready ? [] : (st?.files || []).filter((f) => !f.present).map((f) => f.name);
  b.missing.hidden = !missing.length;
  if (missing.length) setText(b.missing, t('缺 {files}', { files: missing.join(comma()) }));
  b.links.replaceChildren(...(st?.files || []).filter(f => f.download_url).map(f =>
    h('li', {}, h('a', { href: f.download_url, target: '_blank', rel: 'noopener noreferrer', text: f.name }))));
  b.state.hidden = !ready;
  if (ready) {
    const bits = [t('KernelSU {ver} 组件已就绪，可在实例的「更多操作」里启用并导入模块。', { ver: st.version || '3.3.1' })];
    if (st.lkm_verification === 'official') bits.push(t('内核模块匹配正式发布的校验值。'));
    if (st.lkm_verification === 'trusted') bits.push(t('内核模块仅按本地记录的校验值核对。'));
    if (st.source === 'download') bits.push(t('内核模块通过下载取得。'));
    else if (st.source === 'import') bits.push(t('内核模块通过导入取得。'));
    else bits.push(t('内核模块来源未知。'));
    setText(b.state, bits.join(' '));
  }
  b.running.hidden = !(imp || upload);
  b.cancel.hidden = !imp;
  if (imp) {
    b.id = imp.id;
    setText(b.text, t('正在准备 KernelSU 组件：{progress}', { progress: progressText(imp) }));
  } else if (upload) setText(b.text, t('正在把 {n} 个文件交给后台（共 {bytes}）…', { n: upload.n, bytes: fmtBytes(upload.bytes) }));
  const sig = failed && !ready && !imp && !upload ? `${failed.message}|${failed.advice}` : '';
  if (b.sig !== sig) {
    b.sig = sig;
    if (sig) showError(b.err, { message: t('没有导入：{reason}', { reason: failed.message || t('原因未知') }), advice: failed.advice });
    b.err.hidden = !sig;
  }
}

// storeBox: the store's part of 补全组件 (mode 'fetch': a box to tick, checked to start with when asked) and of
// 组件's 可选组件 (mode 'check': its own row with 下载…). Both offer 「使用我自己的文件…」 and show an import that runs or
// failed. fillStoreBox updates it from S; b.wanted() says whether the fetch should take the store along.
export function storeBox(mode, checked) {
  const b = { mode, sig: null };
  // the picker lives inside the dialog: the rest of the page is inert while a dialog is open
  b.input = h('input', { type: 'file', multiple: true, accept: '.zip,.apk,.der', hidden: true, tabindex: '-1', 'aria-hidden': 'true' });
  b.input.addEventListener('change', () => {
    const files = [...b.input.files];
    b.input.value = '';
    b.local = null;
    b.mine = true;
    importPlayStore(files).catch((e) => { b.local = e; b.sig = null; }).finally(() => { b.mine = false; fillStoreBox(b); });
    fillStoreBox(b);
  });
  b.own = btn('btn btn-ghost btn-sm', [icon('folder'), t('使用我自己的文件…')], () => { if (b.own.getAttribute('aria-disabled') !== 'true') b.input.click(); });
  b.state = h('p', { class: 'store-state tone-ok', hidden: true });
  b.text = h('span');
  b.cancel = btn('btn btn-ghost btn-sm', t('取消'), () => b.id && A.cancelJob(b.id));
  b.running = h('div', { class: 'diag-running', role: 'status', hidden: true }, h('span', { class: 'spin' }), b.text, b.cancel);
  b.err = h('div', { class: 'form-error', role: 'alert', hidden: true });
  if (mode === 'fetch') {
    b.box = h('input', { type: 'checkbox', id: 'lic-store', checked: !!checked, 'aria-describedby': 'lic-store-h' });
    b.choose = h('div', { class: 'store-choose' },
      h('label', { class: 'checkbox' }, b.box, b.label = h('span')),
      b.note = h('p', { class: 'f-hint', id: 'lic-store-h' }),
      h('div', { class: 'store-own' }, b.own));
    b.el = h('div', { class: 'store-opt' }, b.choose, b.state, b.running, b.err, b.input);
  } else {
    // 组件's 可选组件: a row of that list, its name and its pill; unfolded, what it is and its two buttons
    b.pill = h('span', { class: 'pill tone-idle', text: t('没有') });
    b.get = btn('btn btn-secondary btn-sm', [icon('download'), t('下载…')], () => { if (b.get.getAttribute('aria-disabled') !== 'true') openComponentFetch({ playStore: true }); });
    b.choose = h('div', { class: 'diag-actions' }, b.get, b.own);
    b.note = h('p', { class: 'store-note' });
    ({ el: b.el, sum: b.sum } = fold('opt-row', [h('span', { class: 'row-title', text: t('Google Play 商店服务') }), b.pill],
      h('div', { class: 'fold-body' }, b.note, b.state, b.running, b.err, b.choose), b.input));
  }
  b.wanted = () => mode === 'fetch' && !!b.box.checked && !b.box.disabled && !(storeStatus() || {}).ready;
  fillStoreBox(b);
  return b;
}

export function fillStoreBox(b) {
  const st = storeStatus();
  const ready = !!(st && st.ready);
  const imp = activeJob('playstore-import');
  // 可选组件 has no other place that shows a fetch outside a failed 组件 item: say it here too
  const run = imp || (b.mode === 'check' ? activeJob('components') : null);
  const last = imp ? null : latestJob('playstore-import');
  const failed = b.local || (last && last.state === 'failed' ? last.error || {} : null);
  b.choose.hidden = ready;
  if (b.label) setText(b.label, t('同时补全 Google Play 商店服务（约 {size}，可选）', { size: storeDownload() }));
  setText(b.note, t('从 Google 官方下载 Google Play 版系统镜像（约 {size}），同样受许可协议约束，只保留商店的五个文件；也可导入 {file} 或五个文件。{note}', { size: storeDownload(), file: storeArchive(), note: storeInstallNote() }));
  if (b.mode === 'check') {
    const own = !!(imp || b.mine);
    setText(b.pill, cap(own ? t('进行中') : ready ? t('已就绪') : st ? t('没有') : t('未知')));
    b.pill.className = 'pill tone-' + (own ? 'warn' : ready ? 'ok' : 'idle');
    unfold(b, own);
    for (const x of [b.get, b.own]) attr(x, 'aria-disabled', run || upload ? true : null);
  } else {
    b.box.disabled = !!(imp || upload);
    attr(b.own, 'aria-disabled', run || upload ? true : null);
  }
  // ready: only the status line, which already says where to add the store; the download / import note is for the
  // box that has nothing yet
  b.note.hidden = ready;
  b.state.hidden = !ready;
  if (ready) setText(b.state, storeReadyText(st) + stop() + gap() + storeInstallNote());
  b.running.hidden = !(run || upload);
  b.cancel.hidden = !run;
  if (run) {
    b.id = run.id;
    setText(b.text, run.kind === 'components' ? t('正在补全组件：{progress}', { progress: progressText(run) }) : t('正在导入：{progress}', { progress: progressText(run) }));
  } else if (upload) setText(b.text, t('正在把 {n} 个文件交给后台（共 {bytes}）…', { n: upload.n, bytes: fmtBytes(upload.bytes) }));
  const sig = failed && !ready && !run && !upload ? `${failed.message}|${failed.advice}` : '';
  if (b.sig !== sig) {
    b.sig = sig;
    if (sig) showError(b.err, { message: t('没有导入：{reason}', { reason: failed.message || t('原因未知') }), advice: A.importAdvice(failed) });
    b.err.hidden = !sig;
  }
}

// 补全组件: pick the source, read the license that source serves, agree, the job starts. The dialog opens at once
// with the saved source, so a source that cannot be reached shows its error here and another one can be picked.
// opts.playStore ticks 「同时补全 Google Play 商店服务」 to start with (电脑检查's 下载…). Called as a click handler
// too (opts is the event then).
export function openComponentFetch(opts) {
  if (licenseCtl) return;
  const running = activeJob('components') || activeJob('playstore-import');
  if (running) {
    toast({ tone: 'info', title: running.kind === 'components' ? t('组件正在补全') : t('正在导入 Google Play 商店的文件'), text: progressText(running) });
    return;
  }
  const select = h('select', { class: 'select', id: 'lic-src', 'aria-describedby': 'lic-src-note', disabled: true },
    ...SOURCES.map(([value, text]) => h('option', { value, text })));
  const custom = h('input', { class: 'input', id: 'lic-urls', placeholder: 'https://example/AndroidSDK/', spellcheck: 'false', autocomplete: 'off', disabled: true });
  const customLabel = h('label', { class: 'f-label', for: 'lic-urls', text: t('自定义地址'), hidden: true });
  const customCtl = h('div', { class: 'f-ctl', hidden: true }, custom,
    h('p', { class: 'f-hint', text: t('一个或几个 HTTP(S) 目录地址，用逗号分开，按顺序试。不管从哪里下载，文件都按管理器里写好的校验值核对。') }));
  const fields = h('div', { class: 'fields' },
    h('label', { class: 'f-label', for: 'lic-src', text: t('下载源') }),
    h('div', { class: 'f-ctl' }, select,
      h('p', { class: 'f-hint', id: 'lic-src-note', text: t('同意并下载时会记住所选下载源，modavd components fetch 也用它。') })),
    customLabel, customCtl);
  const status = h('div', { class: 'form-error', role: 'alert', hidden: true });
  const note = h('p', { class: 'f-hint diag-license-from' });
  const text = h('pre', { class: 'loglines diag-license', tabindex: '0', 'data-empty': t('暂无消息') });

  let shown = null; // {sig, sha}: the text on screen, read from that source
  let seq = 0;
  const pick = () => {
    const source = select.value;
    const urls = source === 'custom' ? splitURLs(custom.value) : [];
    return { source, urls, sig: `${source}|${urls.join(',')}` };
  };
  const fail = (e) => {
    showError(status, e);
    status.append(btn('btn btn-ghost btn-sm', [icon('refresh'), t('重新获取')], () => { shown = null; load(); }));
  };
  const load = async () => {
    const p = pick();
    customLabel.hidden = customCtl.hidden = p.source !== 'custom';
    if (shown && shown.sig === p.sig) return;
    const n = ++seq;
    shown = null;
    agree.disabled = true;
    status.hidden = true;
    text.hidden = true;
    if (p.source === 'custom' && !p.urls.length) {
      setText(note, t('填好自定义地址后，这里显示从它取到的许可协议全文。'));
      return;
    }
    setText(note, t('正在从这个下载源取许可协议…'));
    try {
      const v = await api.get(licenseURL(p.source, p.urls));
      if (n !== seq) return; // another choice was made meanwhile
      if (!v.license || !v.license_sha256) throw new Error(t('后台没有返回许可协议全文'));
      setText(text, v.license);
      text.hidden = false;
      text.scrollTop = 0;
      setText(note, t('下面是从 {source} 取到的全文。同意后从同一个下载源下载；到时取到的协议和这份不一样，就什么也不下。', { source: v.license_source || t('这个下载源') }));
      shown = { sig: p.sig, sha: v.license_sha256 };
      agree.disabled = false;
    } catch (e) {
      if (n !== seq) return;
      setText(note, t('没有取到这个下载源的许可协议，可以换一个下载源。'));
      fail(e);
    }
  };
  const agree = btn('btn btn-primary', t('同意并下载'), async () => {
    const p = pick();
    if (!shown || shown.sig !== p.sig) { load(); return; } // the choice changed after the text was read
    status.hidden = true;
    // an import of the store's files holds the same lock: the server would answer busy
    if (activeJob('playstore-import') || upload) {
      showError(status, { message: t('正在导入 Google Play 商店的文件'), advice: t('等它做完再下载') });
      return;
    }
    agree.disabled = select.disabled = custom.disabled = true;
    const body = { source: p.source, mirror_urls: p.urls };
    const fetchBody = { accept_license: true, ...body, license_sha256: shown.sha };
    try {
      await api.put('/api/components/source', body);
      if (store.wanted()) fetchBody.play_store = true;
      await startJob(api.post('/api/components/fetch', fetchBody));
      d.close();
    } catch (e) {
      agree.disabled = select.disabled = custom.disabled = false;
      fail(e);
    }
  });
  select.addEventListener('change', load);
  custom.addEventListener('change', load);
  custom.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); load(); } });

  // the optional Google Play Store, under the license it is fetched under too
  const store = storeBox('fetch', opts && opts.playStore === true);
  const d = openDialog({
    title: t('Android 软件开发套件许可协议'), sub: t('组件由 Google 提供。先选下载源，读完从它取到的许可协议再决定。'), cls: 'dlg-update', light: true,
    body: h('div', { class: 'dlg-body diag-license-body' }, fields, status, note, text, store.el),
    actions: { left: btn('btn btn-ghost', t('不同意'), () => d.close()), cancel: false, ok: agree },
  });
  licenseCtl = d;
  const un = subscribe(() => fillStoreBox(store));
  d.onClose.push(() => {
    licenseCtl = null;
    seq++;
    un();
  });
  loadDiagnostics().catch(() => {});
  agree.disabled = true;
  api.get('/api/components/source').catch(() => ({})).then((saved) => {
    if (licenseCtl !== d) return; // closed meanwhile
    select.value = SOURCES.some(([v]) => v === saved.source) ? saved.source : 'auto';
    custom.value = (saved.mirror_urls || []).join(',');
    select.disabled = custom.disabled = false;
    load();
  });
}

// GITHUB_ATTACH: GitHub's limit for a file attached to an issue (ModAVD/ModAVD#316)
const GITHUB_ATTACH = 25 * 2 ** 20;

// instanceSummary: the folded line over the instance list: which instances the package will have. names are the ticked
// instances' names (as the cards show them), total how many there are.
export function instanceSummary(names, total) {
  if (!names.length) return t('不含实例');
  if (names.length >= total) return t('全部 {n} 台', { n: total });
  if (names.length <= 3) return names.join(enumComma());
  return names.slice(0, 3).join(enumComma()) + ' ' + t('等 {n} 台', { n: names.length });
}

export function createExportPanel() {
  const rows = new Map();
  const choices = h('div', { class: 'pick-list export-instances', role: 'group', 'aria-label': t('选择实例') });
  const pickText = h('span', { class: 'export-sum' });
  // folded to start with: the line says what is ticked; opening or closing it never changes the ticks. The fold of 组件
  // (fold.js), in a list of its own.
  const { el: pickFold, sum: pickHead } = fold('export-fold', [pickText], choices);
  attr(pickHead, 'aria-expanded', 'false');
  pickFold.addEventListener('toggle', () => attr(pickHead, 'aria-expanded', pickFold.open ? 'true' : 'false'));
  const pick = h('div', { class: 'group export-pick', hidden: true }, pickFold);
  let recent = null;
  let posting = false;
  const collectBtn = btn('btn btn-secondary', [icon('file'), t('导出日志')], async () => {
    if (posting || activeJob('collect-info')) return;
    posting = true;
    render();
    const instances = [...rows].filter(([, row]) => row.check.checked).map(([id]) => id);
    try {
      await startJob(api.post('/api/diag/collect', { instances }));
    } catch (e) { toastError(e); }
    finally { posting = false; render(); }
  });
  const configBtn = btn('btn btn-ghost', [icon('copy'), t('复制配置信息')], async () => {
    try {
      const v = await api.get('/api/diag/report-config');
      const text = v.text || '';
      openConfig(text, await copyText(text));
    } catch (e) { toastError(e); }
  });
  const buttons = h('div', { class: 'diag-actions' }, collectBtn, configBtn);
  let collectID = '';
  const collectText = h('span');
  const collectRunning = h('p', { class: 'diag-running', hidden: true }, h('span', { class: 'spin' }), collectText,
    btn('btn btn-ghost btn-sm', t('取消'), () => collectID && A.cancelJob(collectID)));
  const collectResult = h('div', { class: 'diag-result' });
  let collectSig = null;
  const privacy = h('p', { class: 'f-hint diag-privacy', text: PRIVACY_BEFORE });

  const scope = h('p', { class: 'f-hint', hidden: true });
  const body = h('div', null, buttons, scope, pick, collectRunning, collectResult, privacy);
  const render = () => {
    const failed = !S.list && S.loadError;
    setText(scope, failed ? t('实例列表读取失败，只导出电脑和组件信息。') : '');
    scope.hidden = !failed;
    const insts = recent && S.list ? S.list.instances : [];
    keyed(choices, rows, insts, inst => inst.index, inst => {
      const check = h('input', { type: 'checkbox', checked: inst.running || recent.has(inst.index) });
      check.addEventListener('change', render);
      const name = h('span');
      return { el: h('label', { class: 'checkbox' }, check, name), check, name };
    }, (row, inst) => {
      // the name the card shows; the file name and the number are the hover text, as on the card
      setText(row.name, label(inst));
      attr(row.el, 'title', `${inst.name} · ${t('编号 {index}', { index: inst.index })}`);
    });
    const ticked = insts.filter(inst => rows.get(inst.index)?.check.checked);
    pick.hidden = !insts.length;
    setText(pickText, instanceSummary(ticked.map(label), insts.length));
    const cj = activeJob('collect-info');
    collectBtn.disabled = posting || !!cj || (!S.list && !S.loadError) || !recent;
    collectRunning.hidden = !cj;
    if (cj) {
      collectID = cj.id;
      setText(collectText, t('导出日志：{progress}', { progress: progressText(cj) }));
    }
    const done = cj ? null : latestJob('collect-info');
    const rsig = done ? `${done.id}:${done.state}` : '';
    if (rsig !== collectSig) {
      collectSig = rsig;
      collectResult.replaceChildren(...collectRows(done));
      setText(privacy, done?.state === 'done' && done.result?.privacy_note ? done.result.privacy_note : PRIVACY_BEFORE);
    }
  };
  // Preselect recently booted instances along with running ones.
  api.get('/api/diag/recent-instances').then((result) => {
    recent = new Set(result.instances);
  }).catch(() => { recent = new Set(); }).finally(render);
  render();
  return { body, dispose: subscribe(render) };
}

function collectRows(j) {
  if (!j) return [];
  if (j.state === 'failed') return [h('p', { class: 'tone-err', text: j.error?.message || t('导出日志没有成功。') })];
  if (j.state === 'canceled') return [h('p', { class: 'tone-idle', text: t('已取消导出日志。') })];
  const r = j.result;
  if (j.state !== 'done' || !r) return [];
  const rows = [h('p', { class: 'diag-path', text: r.zip_size ? t('问题包：{path}（{size}）', { path: r.zip_path || t('已生成'), size: r.zip_size }) : t('问题包：{path}', { path: r.zip_path || t('已生成') }) })];
  if (r.zip_bytes > GITHUB_ATTACH) rows.push(h('p', { class: 'f-hint tone-warn export-too-big', text: t('超过 GitHub Issue 附件上限 25 MB：可以少选几台实例再导出，或者删掉包里的 mas、crash 文件夹再上传。') }));
  rows.push(h('div', { class: 'diag-actions' }, btn('btn btn-ghost', [icon('folder'), t('在资源管理器里显示')],
    () => api.post('/api/open', { what: 'collect-info', job: j.id }).catch(toastError))));
  if (r.sections?.length) rows.push(h('ul', { class: 'diag-sections' }, ...r.sections.map((x) => h('li', { class: x.error ? 'tone-err' : 'tone-ok', text: x.name + colon() + (x.error || t('完成')) }))));
  else if (r.problems?.length) rows.push(h('p', { class: 'f-hint', text: t('有 {problems} 节没收集成功，原因写在包里的 summary.txt，照样提交就行。', { problems: r.problems.length }) }));
  if (r.mas_found === false) rows.push(h('p', { class: 'f-hint', text: t('没找到 AUTO-MAS 安装目录。用 AUTO-MAS 的，反馈时请另附上它 debug 文件夹里的日志；不用 AUTO-MAS 的不用管。') }));
  return rows;
}

function openConfig(text, copied) {
  const pre = h('pre', { class: 'loglines diag-config', text, 'data-empty': t('暂无消息') });
  const status = h('p', { class: copied ? 'tone-ok' : 'tone-err', text: copied ? t('已复制到剪贴板。') : t('没能自动复制，请点击“复制”按钮或手动选中。') });
  const copy = btn('btn btn-primary', t('复制'), async () => {
    if (await copyText(text)) toast({ title: t('已复制') });
    else toast({ tone: 'err', title: t('没能复制'), text: t('请手动选中配置信息复制。') });
  });
  openDialog({ title: t('配置信息'), sub: t('复制前请检查内容中是否包含不适合公开的信息'), cls: 'dlg-update', body: h('div', { class: 'dlg-body' }, status, pre), actions: { ok: copy }, light: true });
}
