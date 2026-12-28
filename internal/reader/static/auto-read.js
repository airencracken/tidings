// SPDX-License-Identifier: AGPL-3.0-or-later
// Mark a story read once the reader has reached its end and the page has
// been on screen for a few seconds, and let them undo that without leaving
// the story. Without this script the story page's own Mark read and
// Mark unread buttons do the same work.
(() => {
  const status = document.querySelector('[data-read-status]');
  const markRead = document.querySelector('[data-mark-read]');
  const markUnread = document.querySelector('[data-mark-unread]');
  if (!status || !markRead || !markUnread) return;
  const story = document.querySelector('[data-auto-read]');
  const end = document.querySelector('[data-auto-read-end]');
  let automatic = Boolean(story && end && 'IntersectionObserver' in window);
  let observer = null;
  let timer = 0;
  let undone = false;
  let retry = 0;

  // The state endpoint answers a form with a redirect; seeing the redirect is
  // enough to know the change was saved, without loading the next page.
  const post = form => fetch(form.action, {
    method: 'POST', body: new URLSearchParams(new FormData(form)), credentials: 'same-origin', redirect: 'manual',
  }).then(response => response.type === 'opaqueredirect' || response.ok);
  const show = read => {
    markRead.hidden = read;
    markUnread.hidden = !read;
  };
  const stop = () => {
    automatic = false;
    clearTimeout(timer);
    if (observer) observer.disconnect();
  };

  markUnread.addEventListener('submit', event => {
    event.preventDefault();
    // The reader chose unread: never mark it read again on this visit.
    undone = true;
    stop();
    post(markUnread).then(saved => {
      if (!saved) {
        markUnread.submit();
        return;
      }
      show(false);
      status.textContent = 'Marked unread.';
    }).catch(() => markUnread.submit());
  });

  if (!automatic) return;
  const dwell = (Number(story.dataset.autoRead) || 8) * 1000;
  let shown = 0;
  let since = document.visibilityState === 'visible' ? performance.now() : null;
  let reached = false;
  const visibleFor = () => shown + (since === null ? 0 : performance.now() - since);
  const check = () => {
    clearTimeout(timer);
    if (!automatic || !reached || since === null) return;
    const left = dwell - visibleFor();
    if (left > 0) {
      timer = setTimeout(check, left);
      return;
    }
    stop();
    save();
  };
  // A lost connection keeps the mark and saves it once there is one again.
  const save = () => {
    clearTimeout(retry);
    window.removeEventListener('online', save);
    if (undone) return;
    post(markRead).then(saved => {
      if (!saved || undone) return;
      show(true);
      status.textContent = 'Marked read.';
    }).catch(() => {
      if (undone) return;
      status.textContent = 'No connection. This will be marked read when you are back online.';
      // Some networks drop without the browser noticing, so try again anyway.
      window.addEventListener('online', save);
      retry = setTimeout(save, 15000);
    });
  };

  observer = new IntersectionObserver(entries => {
    if (!entries.some(entry => entry.isIntersecting)) return;
    reached = true;
    observer.disconnect();
    check();
  });
  // A summary's end is not the story's end while the full story is coming.
  if (document.querySelector('[data-auto-fetch]')) {
    document.addEventListener('tidings:story-settled', () => { if (automatic) observer.observe(end); }, { once: true });
  } else {
    observer.observe(end);
  }
  // Only time the page spends on screen counts: a story left open in a
  // background tab is not being read.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      if (since === null) since = performance.now();
      check();
    } else if (since !== null) {
      shown += performance.now() - since;
      since = null;
      clearTimeout(timer);
    }
  });
})();
