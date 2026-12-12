import { api } from './api.js';
import { h, btn, showError } from './dom.js';
import { t } from './i18n.js';
import { instance } from './store.js';
import { quoted } from './format.js';
import { openDialog, toastError } from './ui.js';

function reference(config = {}) {
  const { width, height, orientation } = config;
  const portrait = orientation === 'portrait';
  const naturalPortrait = height > width;
  if (portrait === naturalPortrait) return { width, height, rotation: 0 };
  return { width: height, height: width, rotation: portrait ? 90 : 270 };
}

function copyName(name, profiles) {
  const names = new Set(profiles.map(p => p.name.toLowerCase()));
  for (let n = 2; ; n++) {
    const suffix = ' (' + n + ')';
    const candidate = [...name].slice(0, 128 - suffix.length).join('') + suffix;
    if (!names.has(candidate.toLowerCase())) return candidate;
  }
}

function confirmChange(title, action) {
  return new Promise(resolve => {
    let accepted = false;
    const ok = btn('btn btn-danger', action, () => { accepted = true; dialog.close(); });
    const dialog = openDialog({ title, alert: true, focus: '.btn-ghost', actions: { ok } });
    dialog.onClose.push(() => resolve(accepted));
  });
}

export async function openKeymap(i) {
  const path = '/api/instances/' + i + '/keymap';
  let saved;
  try { saved = await api.get(path); } catch (e) { toastError(e); return; }
  let draft = structuredClone(saved);
  let editingId = draft.activeProfileId;
  let conflict = false;
  const list = h('select', { class: 'input' });
  const active = h('select', { class: 'input' });
  const error = h('div', { class: 'form-error', role: 'alert', hidden: true });
  const status = h('p', { class: 'dlg-sub', role: 'status' });
  const vendorWarning = h('p', { class: 'dlg-sub', role: 'status', hidden: true });
  const file = h('input', { type: 'file', accept: '.modavd-keymap.json,.json', hidden: true });
  const add = btn('btn btn-secondary', t('新建方案…'), () => editProfile('new'));
  const duplicate = btn('btn btn-secondary', t('复制方案…'), () => editProfile('duplicate'));
  const rename = btn('btn btn-secondary', t('重命名方案…'), () => editProfile('rename'));
  const remove = btn('btn btn-danger-ghost', t('删除方案…'), async () => {
    const profile = selected();
    if (!profile || !await confirmChange(t('从草稿中删除方案“{name}”？', { name: profile.name }), t('删除方案'))) return;
    draft.profiles = draft.profiles.filter(p => p.id !== profile.id);
    if (draft.activeProfileId === profile.id) {
      draft.activeProfileId = '';
      draft.enabled = false;
    }
    render();
  });
  const importBtn = btn('btn btn-secondary', t('导入方案'), () => file.click());
  const importVendor = btn('btn btn-secondary', t('导入厂商方案…'), async () => {
    const { openVendorKeymapImport } = await import('./keymap-vendor.js');
    openVendorKeymapImport(path, saved.revision, doc => {
      saved = doc;
      draft = structuredClone(saved);
      conflict = false;
      render(t('已导入方案副本。'));
    });
  });
  const exportBtn = btn('btn btn-secondary', t('导出所选方案'), () => run(async () => {
    const res = await api.get(path + '/export?profile=' + encodeURIComponent(editingId), { raw: true });
    await download(res, 'profile.modavd-keymap.json');
  }));
  const exportDraft = btn('btn btn-secondary', t('导出草稿'), () => run(async () => {
    const res = await api.post('/api/keymap/draft-export', draft, { raw: true });
    await download(res, 'draft.modavd-keymap.json');
    status.textContent = t('已导出草稿。重新加载后可导入为副本。');
  }));
  const save = btn('btn btn-primary', t('保存'), () => run(async () => {
    saved = await api.put(path + '?revision=' + saved.revision, draft);
    draft = structuredClone(saved);
    conflict = false;
    render(t('已保存'));
  }));
  const reload = btn('btn btn-secondary', t('重新加载'), async () => {
    if (!await canDiscard()) return;
    return run(async () => {
      saved = await api.get(path);
      draft = structuredClone(saved);
      conflict = false;
      render();
    });
  });
  const controls = h('fieldset', { class: 'keymap-profiles', 'aria-label': t('方案') },
    h('label', null, t('编辑方案'), list),
    h('div', { class: 'keymap-actions' }, add, duplicate, rename, remove),
    h('label', null, t('启用的方案'), active),
    vendorWarning, file,
    h('div', { class: 'keymap-actions' }, importBtn, importVendor, exportBtn, exportDraft, reload));
  const ctl = openDialog({ title: t('按键映射'), sub: quoted(instance(i), i),
    beforeClose: () => !ctl.busy && canDiscard(),
    body: h('div', { class: 'dlg-body' }, controls, status, error),
    actions: { cancel: false, ok: save } });

  async function download(response, filename) {
    const url = URL.createObjectURL(await response.blob());
    h('a', { href: url, download: filename }).click();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
  }
  function selected() {
    return draft.profiles.find(p => p.id === editingId);
  }
  function dirty() {
    return JSON.stringify(draft) !== JSON.stringify(saved);
  }
  function canDiscard() {
    return !dirty() || confirmChange(t('放弃未保存的方案修改？'), t('放弃修改'));
  }
  async function run(action) {
    if (ctl.busy) return;
    save.disabled = controls.disabled = ctl.busy = true;
    error.hidden = true;
    status.textContent = '';
    try { await action(); } catch (e) {
      if (e.details?.reason === 'revision_conflict') {
        conflict = true;
        updateButtons();
      }
      showError(error, e);
    } finally {
      controls.disabled = ctl.busy = false;
      save.disabled = !dirty();
    }
  }
  function render(message) {
    const options = () => draft.profiles.map(p => h('option', { value: p.id, text: p.name }));
    list.replaceChildren(...options());
    if (!selected()) editingId = draft.activeProfileId || draft.profiles[0]?.id || '';
    list.value = editingId;
    list.disabled = active.disabled = !draft.profiles.length;
    active.replaceChildren(h('option', { value: '', text: t('不启用') }), ...options());
    active.value = draft.enabled ? draft.activeProfileId : '';
    error.hidden = true;
    updateButtons(message);
  }
  function updateButtons(message) {
    const hasSelection = !!editingId;
    const changed = dirty();
    add.disabled = draft.profiles.length >= 128;
    duplicate.disabled = !hasSelection || add.disabled;
    rename.disabled = remove.disabled = !hasSelection;
    importBtn.disabled = importVendor.disabled = changed;
    const profile = selected();
    const omitted = profile?.vendorOrigin?.omitted.length || 0;
    vendorWarning.hidden = !omitted;
    if (omitted) vendorWarning.textContent = t('厂商导入省略了 {count} 项操作。', { count: omitted });
    exportBtn.disabled = !profile || !saved.profiles.some(p => p.id === profile.id && JSON.stringify(p) === JSON.stringify(profile));
    save.disabled = !changed;
    exportDraft.hidden = !conflict || !draft.profiles.length;
    status.textContent = message || (changed ? t('有未保存的方案修改。') : '');
  }
  function editProfile(mode) {
    const original = selected();
    if (mode !== 'new' && !original) return;
    const title = mode === 'new' ? t('新建方案') : mode === 'duplicate' ? t('复制方案') : t('重命名方案');
    const name = h('input', { class: 'input', type: 'text', required: true,
      value: mode === 'new' ? '' : mode === 'rename' ? original.name : copyName(original.name, draft.profiles) });
    const inputError = h('div', { class: 'form-error', role: 'alert', hidden: true });
    const viewport = reference(instance(i)?.config);
    const dimension = value => h('input', { class: 'input', type: 'number', min: 1, max: 16384, required: true,
      value: Number.isInteger(value) ? value : '' });
    const width = dimension(viewport.width);
    const height = dimension(viewport.height);
    const rotation = h('select', { class: 'input' },
      ...[0, 90, 180, 270].map(deg => h('option', { value: deg, text: deg + '°' })));
    rotation.value = String(viewport.rotation);
    const form = openDialog({ title, form: true,
      body: h('div', { class: 'dlg-body keymap-profiles' },
        h('label', null, t('方案名称'), name),
        mode === 'new' && h('div', { class: 'keymap-view' },
          h('label', null, t('参考宽度'), width), h('label', null, t('参考高度'), height),
          h('label', null, t('参考旋转角度'), rotation)),
        inputError),
      actions: { ok: h('button', { class: 'btn btn-primary', type: 'submit', text: t('确定') }) },
      onSubmit() {
        const value = name.value.trim();
        if (!value || [...value].length > 128 || /\p{Cc}/u.test(value)) {
          showError(inputError, { message: t('方案名称需要 1 至 128 个字符，且不能包含控制字符。') });
          name.focus();
          return;
        }
        if (draft.profiles.some(p => (mode !== 'rename' || p.id !== original.id) && p.name.toLowerCase() === value.toLowerCase())) {
          showError(inputError, { message: t('方案名称重复') });
          name.focus();
          return;
        }
        if (mode === 'rename') {
          original.name = value;
        } else {
          if (mode === 'new' && (!width.validity.valid || !height.validity.valid)) {
            showError(inputError, { message: t('参考宽高需要是 1 至 16384 的整数。') });
            (!width.validity.valid ? width : height).focus();
            return;
          }
          const profile = mode === 'new'
            ? { viewport: { displayId: 0, width: +width.value, height: +height.value, rotation: +rotation.value }, bindings: [] }
            : { ...structuredClone(original), bindings: original.bindings.map(b => ({ ...b, id: crypto.randomUUID() })) };
          profile.id = crypto.randomUUID();
          profile.name = value;
          draft.profiles.push(profile);
          editingId = profile.id;
        }
        render();
        form.close();
      } });
  }
  file.onchange = () => {
    const source = file.files[0];
    file.value = '';
    if (source && !dirty()) return run(async () => {
      if (source.size > 8 * 1024 * 1024) throw new Error(t('方案文件超过 8 MiB'));
      saved = await api.post(path + '/import?revision=' + saved.revision, source);
      draft = structuredClone(saved);
      conflict = false;
      render(t('已导入方案副本。'));
    });
  };
  list.onchange = () => {
    editingId = list.value;
    error.hidden = true;
    updateButtons();
  };
  active.onchange = () => {
    draft.enabled = !!active.value;
    if (draft.enabled) draft.activeProfileId = active.value;
    error.hidden = true;
    updateButtons();
  };
  render();
}
