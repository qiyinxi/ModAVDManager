// KernelSU management and one-click module import (ReZygisk, LSPosed/Vector, etc.) on one instance.

import { t, tNode } from './i18n.js';
import { h, icon, btn, setText } from './dom.js';
import { api } from './api.js';
import { S, instance } from './store.js';
import { openDialog, toast, toastError } from './ui.js';
import { quoted } from './format.js';
import { loadDiagnostics, ksuRiskNote } from './diagnostics.js';
import { openComponents } from './panels.js';
import * as A from './actions.js';

const asking = new Set();

// action: 'install' | 'uninstall'
export async function openKernelSU(i, action) {
  if (!instance(i) || asking.has(i)) return;
  const install = action === 'install';
  if (install) {
    asking.add(i);
    await loadDiagnostics().catch(() => {});
    asking.delete(i);
    const st = S.components && S.components.kernelsu;
    if (st && !st.ready) {
      needKSUFiles();
      return;
    }
  }
  const inst = instance(i);
  if (!inst) return;
  const who = quoted(inst, i);
  const desc = 'ksu-desc-' + i;
  const how = inst.running
    ? t('它正开着：会先关机，做完按原来的方式开回来。')
    : t('它现在关着：会在后台开机，做完再关上。');
  const purgeBox = !install ? h('input', { type: 'checkbox', id: 'ksu-purge-' + i }) : null;
  const ok = h('button', { class: install ? 'btn btn-primary' : 'btn btn-danger', type: 'submit' },
    icon(install ? 'plus' : 'x'),
    h('span', { text: install ? t('启用') : t('移除') }));
  asking.add(i);
  const body = h('div', { class: 'dlg-body' },
    h('p', { id: desc, class: 'store-q' }, install
      ? tNode(t('为{who}单独生成带 KernelSU 的 ramdisk（不改全局系统镜像），装入 ksud、KernelSU Manager 和 meta-overlayfs 模块系统。'), { who: h('strong', { text: who }) })
      : tNode(t('移除{who}的 KernelSU ramdisk，恢复原版镜像启动。'), { who: h('strong', { text: who }) })),
    !install && h('label', { class: 'checkbox' }, purgeBox, h('span', { text: t('同时清理管理器安装的 KernelSU 数据和应用（保留共享模块目录）') })),
    install && ksuRiskNote(),
    h('div', { class: 'note-box tone-info' }, icon('info'), h('span', {
      text: install
        ? t('实验功能。首次启用可能先用原版镜像检查客体数据，再冷启动两次以激活 meta-overlayfs。{how}', { how })
        : t('恢复原版启动。未勾选清理时，客体内的应用和数据会保留。{how}', { how }),
    })));
  const ctl = openDialog({
    title: install ? t('启用 KernelSU？') : t('移除 KernelSU？'), cls: 'dlg-store', form: true, desc,
    // 启用: the issue link in the warning is the body's first focusable; start on 取消 instead (Enter does not enable)
    focus: install ? '.dlg-foot .btn-ghost' : undefined,
    body,
    actions: { ok },
    onSubmit() {
      const purge = !!(purgeBox && purgeBox.checked);
      ctl.close();
      if (install) A.ksuInstall(i, ksuInstallRefused);
      else A.ksuUninstall(i, purge);
    },
  });
  ctl.onClose.push(() => asking.delete(i));
}

function ksuInstallRefused(e) {
  if (e && e.details && e.details.reason === 'kernelsu_files_missing') {
    loadDiagnostics().catch(() => {});
    needKSUFiles();
    return;
  }
  toastError(e);
}

function needKSUFiles() {
  openComponents('ksu');
  toast({
    tone: 'info',
    title: t('先导入 KernelSU 组件文件'),
    text: t('这个目录还没有齐全的 KernelSU 五个文件：在下面下载或导入后，再给实例启用。'),
    timeout: 8000,
  });
}

// One-click KernelSU module import & management dialog (supports selecting multiple .zip archives at once, e.g. ReZygisk + Vector/LSPosed).
export async function openKernelSUModules(i) {
  const inst = instance(i);
  if (!inst || asking.has(i)) return;
  const who = quoted(inst, i);
  const input = h('input', { type: 'file', multiple: true, accept: '.zip', hidden: true, tabindex: '-1', 'aria-hidden': 'true' });
  const listEl = h('div', { class: 'ksu-mod-list' });
  const statusNote = h('p', { class: 'f-hint' });

  const renderMods = (mods) => {
    if (!mods || !mods.length) {
      listEl.replaceChildren(h('p', { class: 'f-hint', text: t('暂无已安装的 KernelSU 模块。') }));
      return;
    }
    listEl.replaceChildren(...mods.map((m) => {
      const title = m.name ? `${m.name} (${m.id})` : m.id;
      const meta = [m.version, m.author].filter(Boolean).join(' · ');
      const rmBtn = btn('btn btn-ghost btn-sm', [icon('trash'), t('移除')], () => {
        ctl.close();
        A.ksuModuleRemove(i, m.id);
      });
      return h('div', { class: 'comp-row' },
        h('span', { text: title }),
        h('span', { class: 'v', text: meta }),
        rmBtn);
    }));
  };

  if (inst.status === 'online') {
    setText(statusNote, t('正在读取已安装的模块…'));
    api.get(`/api/instances/${i}/ksu-modules`)
      .then((res) => {
        setText(statusNote, t('可一次选择多个模块 .zip（如 ReZygisk 与 Vector / LSPosed），自动按依赖顺序刷入并冷启动一次生效。'));
        renderMods(res.modules || []);
      })
      .catch((e) => {
        setText(statusNote, t('读取模块列表失败：{reason}', { reason: (e && e.message) || t('原因未知') }));
      });
  } else {
    setText(statusNote, t('实例当前关机：可以直接导入模块 .zip（会在后台自动开机刷入并冷启动生效），查看已安装列表需要开机。'));
  }

  const pickBtn = btn('btn btn-primary', [icon('download'), t('导入模块 (.zip)…')], () => input.click());
  asking.add(i);
  const ctl = openDialog({
    title: t('KernelSU 模块'),
    sub: t('{who}的 KernelSU 模块管理与一键导入', { who }),
    cls: 'dlg-store',
    light: true,
    body: h('div', { class: 'dlg-body' },
      h('p', { class: 'f-hint', text: t('模块会以 root 运行。仅导入你信任的第三方代码。') }),
      statusNote, listEl, input),
    actions: { cancel: btn('btn btn-ghost', t('关闭'), () => ctl.close()), ok: pickBtn },
  });
  input.addEventListener('change', () => {
    const files = [...input.files];
    input.value = '';
    if (!files.length) return;
    ctl.close();
    A.ksuModuleInstall(i, files);
  });
  ctl.onClose.push(() => asking.delete(i));
  return ctl;
}
