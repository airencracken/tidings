// SPDX-License-Identifier: AGPL-3.0-or-later
// Bring in the full story after a story opens, when the reader has asked for
// that. The feed's copy is there to read from the start, and nothing moves
// under somebody who is already reading.
(() => {
  const form = document.querySelector('[data-auto-fetch]');
  const status = document.querySelector('[data-auto-fetch-status]');
  const article = document.querySelector('[data-story]');
  const body = article?.querySelector('.reader-body');
  if (!form || !status || !body) return;

  // Whoever waits for the final text, such as the read mark, starts now.
  const settled = () => {
    form.remove();
    document.dispatchEvent(new Event('tidings:story-settled'));
  };
  const failed = () => {
    status.textContent = 'The full story could not load. This is the feed’s copy.';
    settled();
  };
  const reading = () => {
    const selection = window.getSelection();
    return body.getBoundingClientRect().top < -80 ||
      Boolean(selection && !selection.isCollapsed && body.contains(selection.anchorNode)) ||
      article.contains(document.activeElement) && document.activeElement.matches('input,textarea,select');
  };

  const show = fresh => {
    body.replaceChildren(...document.importNode(fresh.querySelector('.reader-body'), true).childNodes);
    if (!fresh.querySelector('.story-hero')) article.querySelector('.story-hero')?.remove();
    article.querySelector('.story-partial')?.remove();
    const partial = fresh.querySelector('.story-partial');
    if (partial) body.after(document.importNode(partial, true));
    article.querySelector('[data-get-full]')?.remove();
    const more = fresh.querySelector('.story-more');
    if (more) {
      const old = article.querySelector('.story-more');
      if (old) old.replaceWith(document.importNode(more, true));
      else article.querySelector('.story-actions').append(document.importNode(more, true));
    }
    if (!fresh.querySelector('.share-summary-only')) article.querySelector('.share-summary-only')?.remove();
    status.textContent = 'Full story loaded.';
    settled();
  };

  status.textContent = 'Getting the full story…';
  fetch(form.action, {
    method: 'POST', body: new URLSearchParams(new FormData(form)), credentials: 'same-origin',
  }).then(async response => {
    const fresh = new DOMParser().parseFromString(await response.text(), 'text/html');
    if (!response.ok || !fresh.querySelector('[data-story] .reader-body')) return failed();
    if (!fresh.querySelector('[data-full-story]')) {
      if (new URL(response.url).searchParams.has('notice')) return failed();
      // The feed's copy was already the fuller one.
      status.textContent = '';
      return settled();
    }
    if (!reading()) return show(fresh);
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'button secondary story-ready';
    button.textContent = 'Show the full story';
    button.addEventListener('click', () => {
      button.remove();
      show(fresh);
      body.tabIndex = -1;
      body.focus({ preventScroll: true });
      body.scrollIntoView();
    });
    status.textContent = '';
    // After the feed's copy, where somebody reading it will arrive. Its end
    // is not the story's end, so nothing is marked read until they choose.
    body.after(button);
  }).catch(failed);
})();
