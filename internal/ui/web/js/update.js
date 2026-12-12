// Settings and the whole-package update workflow (internal/ui/API.md).
import { t, lang } from './i18n.js';
import { h, icon, btn, attr, setText, showError } from './dom.js';
import { S, update, subscribe } from './store.js';
import { api } from './api.js';
import { openDialog } from './ui.js';
import { activeJob, latestJob, progressText } from './diagnostics.js';
import { onJob, notifyJob } from './actions.js';
import { quoted } from './format.js';

const ver = (v) => v ? v.replace(/^v/, '') : '';
let pending = null;
let handoffResult = null;

export function loadUpdate() {
  return api.get('/api/update').then(onUpdate).catch(() => {});
}

export function onUpdate(v) {
  S.update = v;
  claimHandoff(v.handoff);
  update();
}

// Keep the restart result on this page after the server broadcasts that it has been claimed.
const handoffClaims = new Set();
async function claimHandoff(x) {
  if (!x?.id || handoffClaims.has(x.id)) return;
  handoffClaims.add(x.id);
  try {
    const claimed = await api.post('/api/update/handoff/take', { id: x.id });
    if (claimed) {
      handoffResult = claimed;
      update();
    }
  } catch {
    handoffClaims.delete(x.id);
  }
}

const installable = (v) => !!(v?.can_install && v.updatable && (v.update_available || v.prepared_update)
  && !pending && !v.checking && !activeJob('update'));

function confirmInstall(apply) {
  const running = (S.list?.instances || []).filter(x => x.running);
  const confirmed = running.map(x => x.index);
  if (!running.length) {
    apply(confirmed);
    return;
  }
  const names = running.map(x => quoted(x, x.index)).join(lang() === 'en' ? ', ' : '');
  const go = btn('btn btn-primary', [icon('stop'), t('关机并更新')], () => {
    dlg.close();
    apply(confirmed);
  });
  const dlg = openDialog({
    title: t('要关掉 {n} 台实例', { n: running.length }), light: true,
    body: h('div', { class: 'dlg-body' },
      h('p', { text: t('下载并核对新版后会正常关掉{names}，然后更新。', { names }) })),
    actions: { ok: go },
  });
}

export function renderUpdateChip(chip, badge) {
  const v = S.update;
  const fresh = !!v?.update_available;
  badge.hidden = !fresh;
  chip.title = fresh ? t('有新版本 ModAVD {version}', { version: ver(v.latest_version) }) : t('设置');
  chip.setAttribute('aria-label', fresh ? t('设置，有新版本 ModAVD {version}', { version: ver(v.latest_version) }) : chip.title);
}

export function createUpdatePanel() {
  const current = h('span', { class: 'upd-version' });
  const latest = h('span', { class: 'upd-version' });
  const bar = h('progress', { max: '100', 'aria-label': t('更新进度') });
  const status = h('span', { role: 'status' });
  const error = h('div', { class: 'form-error', role: 'alert', hidden: true });
  const progress = h('div', { class: 'upd-progress', hidden: true }, bar, status, error);
  const radios = ['github', 'mirrorchyan'].map(value => h('input', { type: 'radio', name: 'upd-src', value }));
  const seg = h('div', { class: 'seg', role: 'radiogroup', 'aria-labelledby': 'manager-update-source' },
    h('label', null, radios[0], h('span', { text: 'GitHub' })), h('label', null, radios[1], h('span', { text: t('Mirror 酱') })));
  const secretLabel = h('label', { class: 'f-label', for: 'upd-credential' });
  const secret = h('input', { type: 'password', id: 'upd-credential', class: 'input', autocomplete: 'off', spellcheck: 'false', maxlength: '256' });
  const save = btn('btn btn-secondary', t('保存'), () => saveCredential(secret.value.trim()));
  const clear = btn('btn btn-ghost', t('清除'), () => saveCredential(''));
  const source = h('div', { class: 'fields' },
    h('div', { class: 'f-ctl upd-source-choice' }, seg),
    secretLabel, h('div', { class: 'f-ctl upd-inline' }, secret, save, clear));
  const checkBtn = btn('btn btn-secondary', [icon('refresh'), t('检查更新')], () => check());
  const installBtn = btn('btn btn-primary', [icon('download'), t('更新')], () => {
    if (installable(S.update)) confirmInstall(apply);
  }, { disabled: true });

  let requestError = null;
  let credentialSource;
  function run(request, action) {
    if (pending || S.update?.checking || activeJob('update')) return;
    pending = request;
    requestError = null;
    render();
    update();
    return Promise.resolve().then(action).catch(e => { requestError = e; }).finally(() => {
      pending = null;
      render();
      update();
    });
  }

  function check() {
    return run({ kind: 'check' }, () => api.post('/api/update/check').then(onUpdate));
  }

  function apply(confirmed) {
    return run({ kind: 'install' }, async () => {
      const j = await api.post('/api/update/apply', { confirmed });
      const seen = S.jobs.get(j.id);
      if (seen && seen.state !== 'running') notifyJob(seen);
      else {
        S.watch.add(j.id);
        if (!seen) onJob(j);
      }
    });
  }

  function saveCredential(value) {
    const key = credentialSource === 'mirrorchyan' ? 'cdk' : 'github_token';
    return run({ kind: 'settings' }, async () => {
      onUpdate(await api.post('/api/update/settings', { [key]: value }));
      secret.value = '';
    });
  }

  for (const r of radios) r.addEventListener('change', () => {
    if (r.checked) run({ kind: 'settings', source: r.value }, () => api.post('/api/update/settings', { source: r.value }).then(onUpdate));
  });
  secret.addEventListener('input', () => { save.disabled = secret.disabled || !secret.value.trim(); });
  secret.addEventListener('keydown', e => {
    if (e.key === 'Enter' && !save.disabled) {
      e.preventDefault();
      saveCredential(secret.value.trim());
    }
  });

  const render = () => {
    const v = S.update;
    const job = activeJob('update');
    const lastJob = latestJob('update');
    const checking = v?.checking || pending?.kind === 'check';
    const installing = !!job || pending?.kind === 'install' || !!lastJob?.result?.handoff;
    const blocked = !!pending || checking || installing;
    const chosen = pending?.source || v?.source || 'github';
    if (credentialSource !== chosen) {
      credentialSource = chosen;
      secret.value = '';
    }
    for (const r of radios) {
      r.disabled = !v || blocked;
      r.checked = r.value === chosen;
    }
    const mirror = chosen === 'mirrorchyan';
    const stored = mirror ? v?.cdk_set : v?.github_token_set;
    setText(secretLabel, mirror ? t('Mirror 酱 CDK') : t('GitHub token'));
    secret.placeholder = stored ? t('已填，输入新的会替换') : '';
    secret.disabled = clear.disabled = !v || blocked;
    save.disabled = secret.disabled || !secret.value.trim();
    clear.hidden = !stored;

    setText(current, ver(v?.current_version) || '—');
    setText(latest, ver(v?.latest_version || (v?.prepared_update && v.prepared_version)) || '—');
    checkBtn.disabled = blocked;
    installBtn.disabled = installing || !installable(v);
    attr(checkBtn, 'aria-busy', checking || null);
    attr(installBtn, 'aria-busy', installing || null);
    attr(installBtn, 'title', !v?.can_install ? t('这个管理器不能自己更新') : v?.not_updatable_reason || null);

    const failedHandoff = handoffResult && !handoffResult.ok ? handoffResult.error || handoffResult : v?.last_update_failure;
    const failure = !checking && !installing && (requestError || v?.error || lastJob?.error || failedHandoff);
    const activity = job ? progressText(job) : checking ? t('正在检查…') : installing ? lastJob?.result?.message || t('正在更新…')
      : lastJob?.result?.message || (handoffResult?.ok ? handoffResult.message : '');
    const warning = !checking && !requestError && (job || lastJob)?.warnings?.at(-1);
    const idle = !checking && !installing;
    const unavailable = idle && v && !v.can_install && t('这个管理器不能自己更新');
    const reason = idle && v?.not_updatable_reason;
    const prepared = idle && !failure && v?.prepared_update && v.message;
    const message = [...new Set([failure ? '' : activity, unavailable, reason, prepared, warning].filter(Boolean))].join('\n');
    const step = job?.progress;
    attr(bar, 'value', step?.total > 0 ? 100 * step.done / step.total : null);
    bar.hidden = !checking && !installing;
    setText(status, message);
    status.hidden = !message;
    if (failure) showError(error, failure);
    else error.hidden = true;
    progress.hidden = !failure && !message;
  };
  render();
  return {
    body: h('div', { class: 'upd-panel' },
      h('div', { class: 'fields upd-versions' },
        h('span', { class: 'f-label', text: t('当前版本') }), current,
        h('span', { class: 'f-label', text: t('最新版本') }), latest),
      h('div', { class: 'upd-actions' }, checkBtn, installBtn), progress),
    source, check, dispose: subscribe(render),
  };
}
