// All actions are ordinary forms. Improve selection feedback when available.
(() => {
  const form = document.querySelector('[data-finder]');
  const count = form?.querySelector('[data-finder-count]');
  if (!count) return;
  const picks = [...form.querySelectorAll('input[name="pick"]')];
  function update() {
    const n = picks.filter(input => input.checked).length;
    count.textContent = n + ' of 6 selected';
    for (const pick of picks) pick.disabled = n >= 6 && !pick.checked;
    // A card's own buttons act on that card, whatever is ticked.
    for (const button of form.querySelectorAll('button:not([name="only"], [name="site"])')) button.disabled = !n || n > 6;
    form.classList.toggle('has-picks', n > 0);
  }
  form.addEventListener('change', update);
  window.addEventListener('pageshow', update);
  update();
})();
