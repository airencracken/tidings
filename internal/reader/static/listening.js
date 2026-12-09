// SPDX-License-Identifier: AGPL-3.0-or-later
// Remember where this member is in an episode and how fast they listen.
// The player itself is the browser's own <audio> element and works without
// this script; only resuming and saving the position need it.
(() => {
  const audio = document.querySelector('[data-listening]');
  if (!audio) return;
  const endpoint = audio.dataset.listening;
  const csrf = audio.dataset.csrf;
  const speedForm = document.querySelector('[data-listening-speed]');
  let resume = Number(audio.dataset.position) || 0;
  let lastSaved = -1;
  let lastSent = 0;

  const send = (url, fields) => {
    const body = new URLSearchParams(Object.assign({csrf}, fields));
    return fetch(url, {method: 'POST', body, credentials: 'same-origin', keepalive: true}).catch(() => {});
  };
  const save = () => {
    if (!Number.isFinite(audio.currentTime) || audio.currentTime < 1) return;
    const position = Math.floor(audio.currentTime);
    if (position === lastSaved) return;
    lastSaved = position;
    lastSent = Date.now();
    const fields = {position: String(position)};
    if (Number.isFinite(audio.duration)) fields.duration = String(Math.floor(audio.duration));
    send(endpoint, fields);
  };
  const applySpeed = () => {
    const rate = Number(audio.dataset.speed) / 100;
    if (Number.isFinite(rate) && rate >= 0.5 && rate <= 2) audio.playbackRate = rate;
  };

  applySpeed();
  audio.addEventListener('loadedmetadata', () => {
    applySpeed();
    if (resume > 0 && (!Number.isFinite(audio.duration) || resume < audio.duration - 5)) audio.currentTime = resume;
    resume = 0;
  });
  audio.addEventListener('play', applySpeed);
  audio.addEventListener('timeupdate', () => {
    if (!audio.paused && Date.now() - lastSent >= 15000) save();
  });
  audio.addEventListener('pause', save);
  audio.addEventListener('seeked', () => { if (audio.paused) save(); });
  audio.addEventListener('ended', () => {
    lastSaved = -1;
    const fields = {position: String(Math.floor(audio.duration || audio.currentTime || 0))};
    if (Number.isFinite(audio.duration)) fields.duration = String(Math.floor(audio.duration));
    send(endpoint, fields);
  });
  addEventListener('pagehide', save);
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden') save(); });

  if (speedForm) {
    const select = speedForm.querySelector('select[name="speed"]');
    const button = speedForm.querySelector('button');
    if (button) button.hidden = true;
    select.addEventListener('change', () => {
      audio.dataset.speed = String(Math.round(Number(select.value) * 100));
      applySpeed();
      send(speedForm.action, {speed: select.value});
    });
  }
})();
