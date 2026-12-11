// Filter the reader's existing subscriptions locally, even when suggestions are off.
(() => {
  const tools = document.querySelector('[data-source-tools]');
  if (!tools) return;
  const query = tools.querySelector('[data-source-query]');
  const errors = tools.querySelector('[data-source-errors]');
  const normalize = value => value.normalize('NFD').replace(/\p{Mn}/gu, '').toLowerCase();
  const rows = Array.from(document.querySelectorAll('#your-sources .source-row'), row => ({
    row, failed: !!row.querySelector('.feed-error, .source-move'),
    text: normalize(Array.from(row.querySelectorAll('h2, .feed-url, .feed-tags span'), el => el.textContent).join(' '))
  }));
  const update = () => {
    const terms = normalize(query.value).trim().split(/\s+/);
    let count = 0;
    for (const {row, failed, text} of rows) {
      row.hidden = (errors.checked && !failed) || !terms.every(term => text.includes(term));
      if (!row.hidden) count++;
    }
    tools.querySelector('[data-source-count]').textContent = count + ' of ' + rows.length;
  };
  query.addEventListener('input', update);
  errors.addEventListener('change', update);
  tools.querySelector('[data-source-clear]').addEventListener('click', () => {
    query.value = '';
    errors.checked = false;
    update();
    query.focus();
  });
  window.addEventListener('pageshow', update);
  update();
  tools.hidden = false;
})();

(() => {
  const form = document.querySelector('[data-catalog-filter]');
  const input = form?.elements.catalog_q;
  const results = document.querySelector('[data-catalog-results]');
  const error = document.querySelector('[data-catalog-error]');
  const status = document.querySelector('[data-catalog-status]');
  if (!input || !results) return;

  let timer;
  let pending;
  async function filterSources() {
    const request = new AbortController();
    pending = request;
    const url = new URL(form.action);
    for (const [key, value] of new FormData(form)) {
      if (value !== '') url.searchParams.set(key, value);
    }
    try {
      const response = await fetch(url, { signal: request.signal });
      if (!response.ok) throw new Error('Catalog request failed');
      const html = new DOMParser().parseFromString(await response.text(), 'text/html');
      const next = html.querySelector('[data-catalog-results]');
      if (request.signal.aborted) return;
      if (!next) throw new Error('Catalog response is missing results');
      results.replaceChildren(...next.childNodes);
      const summary = results.querySelector('.catalog-count') || results.querySelector('p');
      status.textContent = summary?.textContent ?? 'Source catalog updated.';
      form.querySelector('[data-catalog-clear]').hidden = html.querySelector('[data-catalog-clear]').hidden;
      history.replaceState(history.state, '', url);
    } catch {
      if (!request.signal.aborted) error.hidden = false;
    } finally {
      if (pending === request) results.removeAttribute('aria-busy');
    }
  }
  const schedule = () => {
    clearTimeout(timer);
    pending?.abort();
    error.hidden = true;
    results.setAttribute('aria-busy', 'true');
    timer = setTimeout(filterSources, 150);
  };
  input.addEventListener('input', event => {
    if (!event.isComposing) schedule();
  });
  input.addEventListener('compositionend', schedule);
})();
