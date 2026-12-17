// SPDX-License-Identifier: AGPL-3.0-or-later
// Tooltips for the Your reading charts, on hover and keyboard focus. The
// charts are drawn on the server and every value is also printed or listed
// in a table, so this only makes them quicker to read.
(() => {
  const scroller = document.querySelector('[data-calendar-scroll]');
  // Start the heatmap at today when it is wider than the screen.
  if (scroller) scroller.scrollLeft = scroller.scrollWidth;
  const marks = document.querySelectorAll('[data-chart-tip]');
  if (!marks.length) return;
  const tip = document.createElement('div');
  tip.className = 'chart-tooltip';
  tip.setAttribute('role', 'tooltip');
  tip.hidden = true;
  const value = document.createElement('strong');
  const label = document.createElement('span');
  tip.append(value, label);
  document.body.append(tip);
  let active = null;
  // The tooltip is fixed to the screen, so it moves when the page scrolls.
  function place(mark) {
    const box = mark.getBoundingClientRect();
    const size = tip.getBoundingClientRect();
    const left = Math.max(8, Math.min(box.left + box.width / 2 - size.width / 2, innerWidth - size.width - 8));
    const top = box.top - size.height - 8 >= 8 ? box.top - size.height - 8 : box.bottom + 8;
    tip.style.left = left + 'px';
    tip.style.top = top + 'px';
  }
  function show(mark) {
    if (active) active.classList.remove('is-active');
    active = mark;
    mark.classList.add('is-active');
    value.textContent = mark.dataset.chartTip;
    label.textContent = mark.dataset.chartLabel || '';
    tip.hidden = false;
    place(mark);
  }
  function hide(mark) {
    if (mark !== active) return;
    mark.classList.remove('is-active');
    active = null;
    tip.hidden = true;
  }
  for (const mark of marks) {
    mark.addEventListener('pointerenter', () => show(mark));
    mark.addEventListener('pointerleave', () => hide(mark));
    mark.addEventListener('focus', () => show(mark));
    mark.addEventListener('blur', () => hide(mark));
  }
  addEventListener('scroll', () => { if (active) place(active); }, {passive: true});
  addEventListener('keydown', event => { if (event.key === 'Escape' && active) hide(active); });
})();
