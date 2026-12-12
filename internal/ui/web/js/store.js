// The one state object and a render scheduler: update() batches every change into one frame.

export const S = {
  info: null, // GET /api/info
  list: null, // ListResult; null until the first load
  loadError: null, // ApiError when the first load failed
  jobs: new Map(), // id -> Job
  watch: new Set(), // job ids started from this window (toast when they finish)
  logs: [], // {time, level, msg, job_id}
  check: null, // CheckResult
  checking: false,
  checkError: null,
  checkedAt: 0,
  update: null, // GET /api/update and the "update" event
  components: null, // GET /api/components
  componentsError: null,
  conn: 'connecting', // connecting | open | lost | auth
  lostAt: 0, // when the event stream went down (0 while it is up)
  pending: {}, // index -> kind while the POST is in flight
  proxyMarks: {}, // index -> {index, tone, text}: the split-arrow mark of a running instance (the proxy event)
};

const subs = new Set();
let queued = false;

export function update() {
  if (queued) return;
  queued = true;
  requestAnimationFrame(() => {
    queued = false;
    for (const f of [...subs]) {
      try { f(S); } catch (e) { console.error(e); }
    }
  });
}

export function subscribe(f) {
  subs.add(f);
  return () => subs.delete(f);
}

export function instance(i) {
  return (S.list && S.list.instances.find((x) => x.index === i)) || null;
}

const jobNum = (j) => parseInt(String(j.id).replace(/\D/g, ''), 10) || 0;

export function newestFirst(a, b) {
  return (Date.parse(b.created_at) || 0) - (Date.parse(a.created_at) || 0) || jobNum(b) - jobNum(a);
}

export function jobsSorted() {
  return [...S.jobs.values()].sort(newestFirst);
}

export function lastJob(i, running) {
  let best = null;
  for (const j of S.jobs.values()) {
    if (j.index !== i || (running && j.state !== 'running')) continue;
    if (!best || newestFirst(j, best) < 0) best = j;
  }
  return best;
}

// A blocking check failed: no instance can boot from this root (the check is the same for every instance).
export function rootBlocked() {
  return !!S.check && S.check.ready === false;
}

// KernelSU (实验) is offered on this root: the root has its files (ready), or the official module can be downloaded
// (download_available), as GET /api/components kernelsu says. While neither holds (the official module not yet
// published and nothing imported from the command line) the page shows no way in: not its block under 组件, not
// 「启用 KernelSU」 in an instance's menu. Unknown (the components not read yet) counts as not offered.
export function ksuOffered() {
  const k = S.components && S.components.kernelsu;
  return !!(k && k.install_supported && (k.ready || k.download_available));
}
