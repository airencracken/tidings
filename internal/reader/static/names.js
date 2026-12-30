// SPDX-License-Identifier: AGPL-3.0-or-later
// Fill in a missed name from the words selected in the story. The form also
// works without this script.
(() => {
  const body = document.querySelector('.reader-body');
  const fixes = document.querySelector('[data-name-fixes]');
  const name = fixes && fixes.querySelector('[data-missed-name]');
  if (!body || !name) return;
  let chosen = '';
  document.addEventListener('selectionchange', () => {
    const selection = document.getSelection();
    if (!selection || selection.isCollapsed || !body.contains(selection.anchorNode) || !body.contains(selection.focusNode)) return;
    const text = selection.toString().replace(/\s+/g, ' ').trim();
    if (text && Array.from(text).length <= 100) chosen = text;
  });
  fixes.addEventListener('toggle', () => {
    if (fixes.open && chosen && !name.value) {
      name.value = chosen;
      name.focus();
    }
  });
})();
