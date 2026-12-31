// SPDX-License-Identifier: AGPL-3.0-or-later
// Saves each answer as it is chosen, and adds keys for answering quickly.
const cards = [...document.querySelectorAll('.answer')];
const total = document.querySelector('[data-answered]');
let here = 0;

const count = () => {
  const done = cards.filter(c => c.querySelector('[name=about]:checked') && c.querySelector('[name=want]:checked')).length;
  total.textContent = `${done} of ${cards.length} answered`;
};
// One save at a time for each story, so an older one can't land last.
const waiting = new WeakMap();
const save = card => {
  const status = card.querySelector('[data-saved]');
  const body = new URLSearchParams(new FormData(card));
  const next = (waiting.get(card) || Promise.resolve()).then(async () => {
    try {
      const answer = await fetch('/answers', { method: 'POST', body, headers: { Accept: 'application/json' } });
      if (!answer.ok) throw new Error(String(answer.status));
      status.textContent = 'Saved';
    } catch {
      status.textContent = 'Not saved. Is the preview still running? Press Save to try again.';
    }
  });
  waiting.set(card, next);
  count();
};
const go = to => {
  here = Math.max(0, Math.min(cards.length - 1, to));
  cards[here].focus({ preventScroll: true });
  cards[here].scrollIntoView({ block: 'start' });
};
cards.forEach((card, i) => {
  card.querySelector('button').hidden = false;
  card.addEventListener('focusin', () => { here = i; });
  card.addEventListener('change', () => save(card));
  card.addEventListener('submit', event => { event.preventDefault(); save(card); });
});
document.addEventListener('keydown', event => {
  if (event.ctrlKey || event.metaKey || event.altKey || !cards.length) return;
  const typing = event.target.matches('input:not([type=radio]), textarea');
  if (typing) {
    if (event.key === 'Escape') cards[here].focus();
    return;
  }
  const n = '123456'.indexOf(event.key);
  if (event.key.length === 1 && n >= 0) {
    const choice = cards[here].querySelectorAll('input[type=radio]')[n];
    choice.checked = true;
    save(cards[here]);
  } else if (event.key === 'j') go(here + 1);
  else if (event.key === 'k') go(here - 1);
  else if (event.key === 'n') cards[here].querySelector('[name=note]').focus();
  else return;
  event.preventDefault();
});
