(() => {
  const webview = window.chrome && window.chrome.webview;
  if (!webview || typeof webview.postMessage !== 'function') return;

  document.documentElement.classList.add('wails-window');

  const post = (message) => webview.postMessage(message);
  const controls = () => document.getElementById('windowControls');
  const regionFor = (element, kind, scale) => {
    const rect = element.getBoundingClientRect();
    return { kind, left: Math.floor(rect.left * scale), top: Math.floor(rect.top * scale),
      right: Math.ceil(rect.right * scale), bottom: Math.ceil(rect.bottom * scale) };
  };

  // Only the three caption buttons are reported. The rest of the top bar is dragged
  // through app-region: drag / no-drag, so its buttons keep receiving clicks.
  const updateRegions = () => {
    const scale = window.devicePixelRatio || 1;
    const regions = [];
    for (const [id, kind] of [['windowMinimize', 'minimize'], ['windowMaximize', 'maximize'], ['windowClose', 'close']]) {
      const button = document.getElementById(id);
      if (button) regions.push(regionFor(button, kind, scale));
    }
    post(`wails:non-client-region:${JSON.stringify({ version: 1, regions })}`);
  };

  const setMaximized = (maximized) => {
    const button = document.getElementById('windowMaximize');
    if (!button) return;
    const labels = window.modavdWindowLabels || { maximize: 'Maximize', restore: 'Restore' };
    const label = maximized ? labels.restore : labels.maximize;
    button.title = label;
    button.setAttribute('aria-label', label);
    const icon = button.firstElementChild;
    if (icon) icon.textContent = maximized ? '\uE923' : '\uE922';
  };

  window.modavdWindowTheme = (preference) => {
    const dark = preference === 'dark' ||
      (preference === 'system' && window.matchMedia('(prefers-color-scheme: dark)').matches);
    post(`modavd:theme:${dark ? 'dark' : 'light'}`);
  };
  const systemTheme = window.matchMedia('(prefers-color-scheme: dark)');
  systemTheme.addEventListener?.('change', () => {
    if (!document.documentElement.dataset.theme) window.modavdWindowTheme('system');
  });

  addEventListener('modavd-window-maximized', (event) => setMaximized(Boolean(event.detail && event.detail.maximized)));
  addEventListener('resize', updateRegions);
  document.addEventListener('click', (event) => {
    const link = event.target?.closest?.('a[href]');
    if (!link) return;
    const target = new URL(link.href, location.href);
    if (target.origin !== location.origin) {
      event.preventDefault();
      event.stopPropagation();
      post(`modavd:open:${target.href}`);
    }
  }, true);
  addEventListener('DOMContentLoaded', () => {
    for (const [id, message] of [
      ['windowMinimize', 'modavd:window:minimize'],
      ['windowMaximize', 'modavd:window:maximize'],
      ['windowClose', 'modavd:window:close'],
    ]) {
      document.getElementById(id)?.addEventListener('click', (event) => {
        event.preventDefault();
        event.stopPropagation();
        post(message);
      });
    }
    const box = controls();
    if (box && window.ResizeObserver) new ResizeObserver(updateRegions).observe(box);
    updateRegions();
    window.modavdWindowTheme(document.documentElement.dataset.theme || 'system');
    post('modavd:window:state');
  });
})();
