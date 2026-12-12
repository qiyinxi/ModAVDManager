import { t, localeView, setPreference } from './i18n.js';
import { h, icon, btn, setText, showError } from './dom.js';
import { fmtBytes, label } from './format.js';
import { S, subscribe, instance } from './store.js';
import { openDialog } from './ui.js';
import { api } from './api.js';
import { createUpdatePanel } from './update.js';

function languageSelect(error) {
  const locale = localeView();
  const languages = locale.languages || [];
  const system = languages.find((language) => language.code === locale.system);
  const select = h('select', { class: 'select', id: 'upd-lang' },
    h('option', { value: 'auto', text: t('跟随系统（{language}）', { language: system?.name || locale.system }) }),
    languages.map((language) => h('option', { value: language.code, text: language.name })));
  select.value = locale.preference || 'auto';
  select.addEventListener('change', async () => {
    select.disabled = true;
    error.hidden = true;
    try {
      await setPreference(select.value);
      location.reload();
    } catch (e) {
      select.disabled = false;
      select.value = locale.preference || 'auto';
      showError(error, e);
    }
  });
  return select;
}

function section(id, title, ...children) {
  return h('section', { class: 'manager-section', 'aria-labelledby': id },
    h('h3', { class: 'sec-title', id, text: title, tabindex: '-1' }), ...children);
}

function storageRows(data) {
  const row = (name, bytes) => h('div', { class: 'usage-row' }, name, h('span', { text: fmtBytes(bytes) }));
  const instances = data.instances.map(i => h('details', null,
    h('summary', null, label(instance(i.index) || i), h('span', { text: fmtBytes(i.total_bytes) })),
    row(t('数据盘'), i.data_bytes), row(t('系统和 vendor 覆盖层'), i.overlay_bytes), row(t('其他'), i.other_bytes)));
  return [
    row(t('根目录总占用'), data.total_bytes), row(t('磁盘剩余空间'), data.free_bytes),
    row(t('全部实例'), data.instances_bytes), ...instances,
    row(t('程序和组件'), data.components_bytes), row(t('下载、更新和缓存'), data.cache_bytes),
    row(t('日志和问题包'), data.logs_bytes), row(t('其他'), data.other_bytes),
    data.unreadable > 0 && h('div', { class: 'usage-warning', text: t('有 {n} 项无法读取，合计仅含可读取的部分。', { n: data.unreadable }) }),
    data.skipped_links > 0 && h('div', { text: t('已跳过 {n} 个链接或重解析点。', { n: data.skipped_links }) }),
  ].filter(Boolean);
}

let current = null;

// target 'update' focuses the update section when opening Settings from a deep link.
export function openManagerSettings(target) {
  if (current) {
    current.go(target);
    return;
  }
  const update = createUpdatePanel();
  const updates = section('manager-update', t('更新'), update.body);
  const sources = section('manager-update-source', t('更新源'), update.source);
  const path = h('span', { class: 'diag-path' });
  const error = h('div', { class: 'form-error', role: 'alert', hidden: true });
  const folder = btn('btn btn-secondary btn-sm', [icon('folder'), t('打开目录')], async () => {
    error.hidden = true;
    try { await api.post('/api/open', { what: 'root' }); }
    catch (e) { showError(error, e); }
  });
  const usage = h('div', { class: 'usage', role: 'status' });
  const usageError = h('div', { class: 'form-error', role: 'alert', hidden: true });
  let scan;
  const measure = btn('btn btn-secondary btn-sm', t('查看用量'), async () => {
    if (measure.disabled) return;
    measure.disabled = true;
    setText(measure, t('正在统计…'));
    usageError.hidden = true;
    usage.replaceChildren();
    scan = new AbortController();
    try {
      const data = await api.get('/api/usage', { signal: scan.signal });
      if (scan.signal.aborted) return;
      usage.replaceChildren(...storageRows(data));
      measure.scrollIntoView({ block: 'start' });
    } catch (e) {
      if (!scan.signal.aborted) showError(usageError, e);
    } finally {
      measure.disabled = false;
      setText(measure, t('重新统计'));
    }
  });
  const general = section('manager-general', t('通用'), h('div', { class: 'fields' },
    h('label', { class: 'f-label', for: 'upd-lang', text: t('语言') }), languageSelect(error),
    h('span', { class: 'f-label', text: t('根目录') }), h('div', { class: 'f-ctl upd-inline upd-root' }, path, folder),
    h('span', { class: 'f-label', text: t('存储') }), h('div', { class: 'f-ctl' }, measure)), error, usageError, usage);
  const ctl = openDialog({ title: t('设置'), cls: 'dlg-check dlg-manager-settings', light: true,
    body: h('div', { class: 'dlg-body' }, updates, sources, general) });

  function go(target) {
    if (target !== 'update') return;
    const element = updates.firstElementChild;
    element.scrollIntoView({ block: 'nearest' });
    element.focus({ preventScroll: true });
  }

  current = { go };
  const render = () => {
    const root = S.info?.root?.root || S.list?.root || '';
    setText(path, root);
    folder.disabled = !root;
  };
  const unsubscribe = subscribe(render);
  ctl.onClose.push(() => { scan?.abort(); unsubscribe(); update.dispose(); current = null; });
  render();
  go(target);
  update.check();
}
