import { api } from './api.js';
import { h, btn, showError } from './dom.js';
import { enumComma, t } from './i18n.js';
import { openDialog } from './ui.js';

export function openVendorKeymapImport(path, revision, onImport) {
  const vendor = h('select', { class: 'input' },
    h('option', { value: 'ldplayer', text: t('雷电') }),
    h('option', { value: 'mumu', text: t('MuMu（仅预览）') }));
  const mode = h('select', { class: 'input' },
    h('option', { value: 'file', text: t('方案文件') }),
    h('option', { value: 'installed', text: t('本机模拟器') }));
  const file = h('input', { type: 'file', hidden: true, accept: '.json,.cfg,.kmp' });
  const fileName = h('span', { role: 'status' });
  const fileField = h('div', { class: 'keymap-actions' }, file,
    btn('btn btn-secondary', t('选择方案文件…'), () => file.click()), fileName);
  file.addEventListener('change', () => { fileName.textContent = file.files[0]?.name || ''; });
  const install = h('select', { class: 'input' });
  const instance = h('select', { class: 'input' });
  const scheme = h('select', { class: 'input' });
  const installedFields = h('div', { hidden: true },
    h('div', { class: 'keymap-view' },
      h('label', null, t('安装目录'), install),
      h('label', null, t('源实例'), instance),
      h('label', null, t('方案'), scheme)));
  const dimension = () => h('input', { class: 'input', type: 'number', min: 1, max: 16384, required: true });
  const width = dimension();
  const height = dimension();
  const widthField = h('label', null, t('参考宽度'), width);
  const heightField = h('label', null, t('参考高度'), height);
  const qwerty = h('input', { type: 'checkbox' });
  const keyboardLayout = h('label', null, qwerty, ' ', t('源和目标的字母、数字使用美式 QWERTY 键位'));
  const rotation = h('select', { class: 'input', required: true });
  const error = h('div', { role: 'alert', class: 'form-error', hidden: true });
  const status = h('p', { role: 'status', class: 'dlg-sub' });
  const consent = h('input', { type: 'checkbox' });
  const partial = h('label', { hidden: true }, consent, ' ', t('仅导入可转换的操作'));
  const rows = h('tbody');
  const report = h('div', { class: 'vendor-keymap-report', hidden: true },
    h('table', null,
      h('thead', null, h('tr', null, ...[t('操作编号'), t('原操作'), t('按键'), t('转换结果')].map(text => h('th', { scope: 'col', text })))),
      rows));
  const sourceDisplay = h('p', { class: 'dlg-sub' });
  let reviewed;

  const preview = btn('btn btn-secondary', t('预览转换'), () => run(async () => {
    invalidate();
    const fromInstall = mode.value === 'installed';
    const selectedFile = fromInstall ? null : file.files[0];
    const sourceHasSize = vendor.value === 'ldplayer';
    if (fromInstall ? !scheme.value : !selectedFile) throw new Error(t('请选择源方案。'));
    if (!sourceHasSize && (!rotation.value || !width.validity.valid || !height.validity.valid)) {
      throw new Error(t('填写原方案使用的画面尺寸和方向。'));
    }
    let source;
    const params = new URLSearchParams({ vendor: vendor.value, rotation: rotation.value });
    if (fromInstall) {
      params.set('sourceInstall', install.value);
      params.set('sourceIndex', instance.value);
      params.set('sourceFile', scheme.value);
    } else {
      if (selectedFile.size > 8 * 1024 * 1024) throw new Error(t('方案文件超过 8 MiB'));
      source = new Blob([await selectedFile.arrayBuffer()]);
    }
    if (!sourceHasSize) {
      params.set('width', width.value);
      params.set('height', height.value);
    } else if (qwerty.checked) {
      params.set('keyboardLayout', 'us-qwerty');
    }
    const result = await api.post('/api/keymap/vendor-preview?' + params, source);
    reviewed = { source, params, result };
    if (result.viewport) sourceDisplay.textContent = t('源画面 {width} × {height}，旋转 {rotation}°', result.viewport);
    rows.replaceChildren(...result.rows.map(previewRow));
    partial.hidden = !result.candidate || !result.partial;
    report.hidden = false;
    if (result.candidate) {
      status.textContent = t('导入会创建副本，当前启用的方案保持不变。');
    } else {
      status.textContent = vendor.value === 'mumu' ? t('此 MuMu 方案仅可预览。') : t('没有可导入的操作。');
    }
  }));
  const apply = btn('btn btn-primary', t('导入方案'), () => run(async () => {
    if (!reviewed?.result.candidate || (reviewed.result.partial && !consent.checked)) return;
    const params = new URLSearchParams(reviewed.params);
    params.set('revision', revision);
    if (consent.checked) params.set('allowPartial', '1');
    if (reviewed.result.sourceHash) params.set('sourceHash', reviewed.result.sourceHash);
    const doc = await api.post(path + '/import?' + params, reviewed.source);
    onImport(doc);
    closeAfterImport = true;
  }));
  const fields = h('fieldset', { class: 'keymap-profiles' },
    h('div', { class: 'keymap-view' }, h('label', null, t('厂商方案来源'), vendor), h('label', null, t('读取方式'), mode)),
    fileField, installedFields,
    h('div', { class: 'keymap-view' }, widthField, heightField, h('label', null, t('参考旋转角度'), rotation)),
    keyboardLayout, sourceDisplay, report, partial);
  const ctl = openDialog({ title: t('导入厂商方案'), beforeClose: () => !ctl.busy,
    body: h('div', { class: 'dlg-body' }, fields, status, error),
    actions: { left: preview, ok: apply } });
  let closeAfterImport = false;

  for (const input of [vendor, mode, file, install, instance, scheme, width, height, rotation, qwerty]) {
    input.addEventListener('input', invalidate);
    input.addEventListener('change', invalidate);
  }
  for (const source of [vendor, mode, file, install, instance, scheme]) {
    source.addEventListener('change', () => { qwerty.checked = false; });
  }
  for (const source of [vendor, mode]) {
    source.addEventListener('change', () => {
      fileField.hidden = mode.value === 'installed';
      installedFields.hidden = !fileField.hidden;
      if (!installedFields.hidden) return loadInstalls();
    });
  }
  install.addEventListener('change', () => {
    setOptions(instance, t('选择实例'));
    setOptions(scheme, t('选择方案'));
    if (install.value) return run(async () => {
      const result = await list({ sourceInstall: install.value });
      setOptions(instance, t('选择实例'), result.map(row => [row.index, row.name ? `${row.index} · ${row.name}` : row.index]));
      if (!result.length) noSources();
    });
  });
  instance.addEventListener('change', () => {
    setOptions(scheme, t('选择方案'));
    if (instance.value) return run(async () => {
      const result = await list({ sourceInstall: install.value, sourceIndex: instance.value });
      setOptions(scheme, t('选择方案'), result.map(row => [row.id, row.name]));
      if (!result.length) noSources();
    });
  });
  consent.addEventListener('change', updateApply);
  vendor.addEventListener('change', updateVendorFields);
  updateVendorFields();
  invalidate();

  function updateVendorFields() {
    const ldplayer = vendor.value === 'ldplayer';
    widthField.hidden = heightField.hidden = ldplayer;
    keyboardLayout.hidden = !ldplayer;
    updateApply();
    const angles = ldplayer ? [0] : [0, 90, 180, 270];
    const options = angles.map(deg => h('option', { value: deg, text: deg + '°' }));
    if (!ldplayer) options.unshift(h('option', { value: '', text: t('选择方向') }));
    rotation.replaceChildren(...options);
    rotation.value = ldplayer ? '0' : '';
  }

  function setOptions(select, placeholder, choices = []) {
    select.replaceChildren(h('option', { value: '', text: placeholder }),
      ...choices.map(([value, text]) => h('option', { value, text })));
    select.value = '';
    select.disabled = !choices.length;
  }

  function loadInstalls() {
    setOptions(install, t('选择安装'));
    setOptions(instance, t('选择实例'));
    setOptions(scheme, t('选择方案'));
    return run(async () => {
      const result = await list();
      setOptions(install, t('选择安装'), result.map(row => [row.id, row.path]));
      if (!result.length) noSources();
    });
  }

  function list(selection = {}) {
    return api.get('/api/keymap/vendor-sources?' + new URLSearchParams({ vendor: vendor.value, ...selection }));
  }

  function noSources() {
    status.textContent = t('没有找到可选项。可以切换到方案文件手动导入。');
  }

  function invalidate() {
    reviewed = undefined;
    consent.checked = false;
    sourceDisplay.textContent = '';
    status.textContent = '';
    error.hidden = true;
    report.hidden = partial.hidden = true;
    updateApply();
  }

  function updateApply() {
    const result = reviewed?.result;
    apply.hidden = vendor.value === 'mumu' && !result?.candidate;
    apply.disabled = ctl.busy || !result?.candidate || (!!result.partial && !consent.checked);
  }

  async function run(action) {
    if (ctl.busy) return;
    ctl.busy = fields.disabled = preview.disabled = apply.disabled = true;
    error.hidden = true;
    status.textContent = '';
    try {
      await action();
    } catch (e) {
      showError(error, e);
    } finally {
      ctl.busy = fields.disabled = preview.disabled = false;
      updateApply();
      if (closeAfterImport) ctl.close();
    }
  }
}

function previewRow(row) {
  const kind = controlName(row.kind);
  const references = (row.references || []).map(({ key, row: target }) => Number.isInteger(target) && target > 0
    ? t('{key}（第 {row} 项）', { key: keyName(key), row: target })
    : keyName(key));
  const features = [...new Set((row.features || [])
    .filter(feature => feature !== 'key_reference' || references.length === 0)
    .map(featureName).filter(label => label && label !== kind))];
  const keys = [...new Set([row.key, row.secondKey, ...(row.keys || [])].filter(Boolean))];
  return h('tr', null,
    h('th', { scope: 'row', text: row.row }),
    h('td', null, kind,
      features.length > 0 && h('div', { text: features.join(enumComma()) }),
      references.length > 0 && h('div', { text: t('引用 {keys}', { keys: references.join(enumComma()) }) })),
    h('td', { text: keys.map(keyName).join(enumComma()) }),
    h('td', { text: rowDecision(row) }));
}

function controlName(kind) {
  switch (kind) {
    case 'ClassKeyboardPoint': return t('固定点');
    case 'ClassKeyboardCurve': return t('普通按键');
    case 'ClassKeyboardDisc': return t('方向盘');
    case 'ClassKeyboardDirection': return t('方向键');
    case 'ClassMouseDrag': return t('鼠标拖动');
    case 'ClassMouseDisc': return t('鼠标方向盘');
    case 'ClassKeyboardMacros':
    case 'Macro': return t('宏');
    case 'Click': return t('点击');
    case 'Joystick': return t('摇杆');
    case 'Aim': return t('瞄准');
    case 'Combo': return t('组合键');
    case 'Repeat': return t('连击');
    case 'Swipe': return t('滑动');
    default: return t('未知操作');
  }
}

function featureName(feature) {
  switch (feature) {
    case 'fixed_point': return t('固定点');
    case 'tap_sequence': return t('顺序点击');
    case 'key_reference': return t('按键引用');
    case 'key_release': return t('松键步骤');
    case 'multi_touch': return t('多指触控');
    case 'mouse_input': return t('鼠标输入');
    default: return '';
  }
}

function keyName(code) {
  switch (code) {
    case 'Space': return t('空格');
    case 'BracketLeft': return '[';
    case 'BracketRight': return ']';
    case 'MouseLeft': return t('鼠标左键');
    case 'MouseRight': return t('鼠标右键');
    case 'MouseMiddle': return t('鼠标中键');
    case 'MouseBack': return t('鼠标后退键');
    case 'MouseForward': return t('鼠标前进键');
    default: return code.replace(/^(Key|Digit)/, '');
  }
}

function rowDecision(row) {
  if (row.supported) return t('可转换');
  switch (row.reason) {
    case 'unsupported_trigger': return t('按键格式不受支持');
    case 'unsupported_options': return t('附加设置不受支持');
    case 'trigger_conflict': return t('与其他厂商操作共用同一按键');
    case 'invalid_geometry': return row.kind === 'ClassKeyboardDisc'
      ? t('摇杆中心或半径无效，整个摇杆必须在画面内')
      : t('点击位置必须在源画面内');
    case 'keyboard_layout_required': return t('需确认美式 QWERTY 键盘布局');
    case 'unverified_behavior': return t('该操作的行为尚未验证');
    case 'incompatible_retrigger': return t('运行时重按行为不兼容');
    default: return row.kind === 'ClassKeyboardDisc' ? t('此雷电方向盘模式不受支持') : t('操作类型不受支持');
  }
}
