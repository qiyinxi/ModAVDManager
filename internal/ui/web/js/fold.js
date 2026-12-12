// The one fold of the page's dialogs (ModAVD/ModAVD#381): a row that unfolds in place, the chevron at its right end
// pointing down, up once open. 组件 (其余已通过, 必需组件, each optional component), 问题反馈 (the instance list, a
// task's 过程) all use it, so the arrow looks and sits the same everywhere. A native <details>: the whole row is
// clickable, Enter and Space toggle it, and screen readers say whether it is expanded.
import { h, icon } from './dom.js';

// fold(cls, head, ...body): head is the row's content (an array), before the chevron; a pill in it sits at the right
// end, just left of the chevron. Returns { el: the <details>, sum: its <summary> }.
export function fold(cls, head, ...body) {
  const sum = h('summary', { class: 'row fold-head' }, head, icon('chevron', 'fold-chev'));
  const el = h('details', { class: cls ? 'fold ' + cls : 'fold' }, sum, ...body);
  return { el, sum };
}
