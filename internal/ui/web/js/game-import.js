// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
import { t } from './i18n.js';
import { api, request } from './api.js';
import { h, showError } from './dom.js';
import { openDialog, toastError } from './ui.js';
import { instance } from './store.js';
import { quoted } from './format.js';
import { importGames } from './actions.js';

function hasSelectedAncestor(path, selected) {
  for (const parent of selected) {
    if (path.startsWith(parent + '/')) return true;
  }
  return false;
}

// Load one level at a time. Expanding a folder never selects it for import.
function fileTree(source, pkg, rel, selected, signal, checks = new Map()) {
  const summary = h('summary', { text: rel ? rel.split('/').pop() : t('选择 Android/data 资源…') });
  const tree = h('details', { class: 'game-resource-tree' }, summary);
  const syncCheck = (path, input) => {
    const inherited = hasSelectedAncestor(path, selected);
    input.checked = inherited || selected.has(path);
    input.disabled = inherited;
  };
  let loaded = false;
  tree.ontoggle = async () => {
    if (!tree.open || loaded) return;
    loaded = true;
    try {
      const rows = await request('POST', '/api/game-sources/browse', { ...source, package: pkg, path: rel }, { signal });
      if (signal.aborted) return;
      for (const item of rows) {
        const path = rel ? rel + '/' + item.name : item.name;
        const input = h('input', { type: 'checkbox', 'aria-label': path });
        const branch = item.directory ? fileTree(source, pkg, path, selected, signal, checks) : null;
        checks.set(path, input);
        syncCheck(path, input);
        input.onchange = () => {
          if (input.checked) selected.add(path); else selected.delete(path);
          if (branch) {
            for (const [child, check] of checks) {
              if (child.startsWith(path + '/')) syncCheck(child, check);
            }
          }
        };
        tree.append(branch ? h('div', { class: 'game-resource-folder' }, input, branch)
          : h('div', null, h('label', null, input, ' ', item.name)));
      }
      if (!rows.length) tree.append(t('目录为空'));
    } catch (e) {
      if (!signal.aborted) toastError(e);
      tree.open = false; loaded = false;
    }
  };
  return tree;
}

export async function openGameImport(i) {
  let players;
  try { players = await api.get('/api/game-sources'); } catch (e) { toastError(e); return; }
  const source = h('select', { class: 'select', 'aria-label': t('源模拟器实例') },
    h('option', { value: '', text: t('选择源模拟器实例') }),
    players.map((p, i) => {
      const label = p.edition || (p.kind === 'mumu' ? 'MuMu' : t('雷电'));
      return h('option', { value: String(i), disabled: !!p.error_code, text: p.index < 0 ? label + ' · ' + p.error : label + ' ' + p.index + ' · ' + p.name });
    }));
  const origin = () => {
    const { kind, index, installation } = players[Number(source.value)];
    return { player: kind, source: index, installation };
  };
  const overwrite = h('input', { type: 'checkbox' });
  const list = h('div');
  const error = h('div', { class: 'form-error', hidden: true });
  const ok = h('button', { class: 'btn btn-primary', type: 'submit', disabled: true, text: t('导入') });
  let controller, games = [];
  const ctl = openDialog({
    title: t('导入游戏到{who}', { who: quoted(instance(i), i) }), form: true,
    body: h('div', { class: 'dlg-body game-import-body' }, source, h('p', { class: 'f-hint', text: t('选择源实例会按需启动它。勾选游戏会复制安装包和 OBB；Android/data 里勾选的文件夹会原样复制（游戏资源一般在 files 里，有的游戏存档也在这里）。登录状态和存在应用内部的存档、设置搬不过去，导入后要重新登录。导入期间请退出两边的游戏。') }),
      h('label', null, overwrite, ' ', t('覆盖导入（更新已安装的游戏并替换同名资源）')), list, error),
    actions: { ok },
    onSubmit() {
      const selected = games.filter(g => g.input.checked).map(g => {
        const paths = [...g.paths].sort();
        return { package: g.pkg, overwrite: overwrite.checked, data: paths.filter(p => !hasSelectedAncestor(p, paths)) };
      });
      if (!selected.length) return;
      const selectedSource = origin();
      ctl.close(); importGames(i, selectedSource, selected);
    },
  });
  ctl.onClose.push(() => controller?.abort());
  if (!players.length) list.textContent = t('没有找到 MuMu 或雷电实例');
  source.onchange = async () => {
    controller?.abort();
    controller = new AbortController();
    const signal = controller.signal;
    games = []; ok.disabled = true; error.hidden = true; list.replaceChildren();
    if (!source.value) return;
    list.textContent = t('正在读取源实例的应用…');
    const selectedSource = origin();
    try {
      const packages = await request('POST', '/api/game-sources/browse', selectedSource, { signal });
      if (signal.aborted) return;
      list.replaceChildren();
      if (!packages.length) list.textContent = t('没有第三方应用');
      for (const pkg of packages) {
        const input = h('input', { type: 'checkbox' }), paths = new Set();
        const tree = fileTree(selectedSource, pkg, '', paths, signal);
        tree.hidden = true;
        input.onchange = () => { tree.hidden = !input.checked; ok.disabled = !games.some(g => g.input.checked); };
        games.push({ pkg, input, paths });
        list.append(h('div', null, h('label', null, input, ' ', pkg), tree));
      }
    } catch (e) { if (!signal.aborted) { list.replaceChildren(); showError(error, e); } }
  };
}
