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
