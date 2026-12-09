// SPDX-License-Identifier: AGPL-3.0-or-later
// Fill the highlight form from a selection in the reading copy. The form
// also works without this script: a reader can paste the exact words.
(() => {
  const root = document.querySelector('[data-highlight-root]');
  const form = document.querySelector('[data-highlight-form]');
  const bar = document.querySelector('[data-highlight-bar]');
  if (!root || !form || !bar) return;
  const quote = form.querySelector('[data-highlight-quote]');
  const prefix = form.querySelector('[data-highlight-prefix]');
  const suffix = form.querySelector('[data-highlight-suffix]');
  const note = form.querySelector('textarea[name="note"]');
  const button = bar.querySelector('[data-highlight-selection]');
  const squash = text => text.replace(/\s+/g, ' ');
  const tail = (text, n) => Array.from(text).slice(-n).join('');
  const head = (text, n) => Array.from(text).slice(0, n).join('');
  let pending = null;
  let hide = 0;

  const capture = () => {
    const selection = document.getSelection();
    if (!selection || selection.rangeCount === 0 || selection.isCollapsed) return null;
    const range = selection.getRangeAt(0);
    if (!root.contains(range.startContainer) || !root.contains(range.endContainer)) return null;
    const text = squash(range.toString()).trim();
    if (!text || Array.from(text).length > 1000) return null;
    const before = document.createRange();
    before.selectNodeContents(root);
    before.setEnd(range.startContainer, range.startOffset);
    const after = document.createRange();
    after.selectNodeContents(root);
    after.setStart(range.endContainer, range.endOffset);
    return { text, prefix: tail(squash(before.toString()), 32), suffix: head(squash(after.toString()), 32) };
  };

  // A tap on the button can collapse the selection first, so the last
  // usable selection is kept briefly instead of being dropped at once.
  document.addEventListener('selectionchange', () => {
    const found = capture();
    clearTimeout(hide);
    if (found) {
      pending = found;
      bar.hidden = false;
    } else {
      hide = setTimeout(() => { bar.hidden = true; pending = null; }, 800);
    }
  });
  button.addEventListener('pointerdown', event => event.preventDefault());
  button.addEventListener('click', () => {
    if (!pending) return;
    quote.value = pending.text;
    prefix.value = pending.prefix;
    suffix.value = pending.suffix;
    form.open = true;
    bar.hidden = true;
    pending = null;
    note.focus();
    form.scrollIntoView({ block: 'nearest' });
  });
  // Typing a passage by hand drops context taken from an earlier selection.
  quote.addEventListener('input', () => { prefix.value = ''; suffix.value = ''; });
})();
