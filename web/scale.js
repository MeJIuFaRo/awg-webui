(() => {
  'use strict';
  const frame = document.querySelector('.ui-frame');
  const slider = document.querySelector('#scale-slider');
  const range = slider.shadowRoot.querySelector('input');
  const bubble = slider.shadowRoot.querySelector('.val');
  bubble.style.fontFamily = 'var(--font-body)';

  // Each half has ten stops. The left spans 50–100%, the right 100–200%.
  function preview() {
    const position = slider.valueAsNumber;
    const percent = position < 100 ? 50 + position / 2 : position;
    bubble.textContent = percent + '%';
    range.setAttribute('aria-valuetext', bubble.textContent);
    return percent;
  }

  function apply(save) {
    const percent = preview();
    frame.style.setProperty('--ui-scale', String(percent / 100));
    if (save) {
      try { localStorage.setItem('awg-scale', String(percent)); } catch {}
    }
  }

  let saved;
  try { saved = Number(localStorage.getItem('awg-scale')); } catch {}
  if (saved >= 50 && saved <= 200 && saved % (saved < 100 ? 5 : 10) === 0) {
    slider.value = saved < 100 ? (saved - 50) * 2 : saved;
  }
  apply(false);

  // Keep the track still under the pointer until the native range commits.
  range.addEventListener('input', preview);
  slider.addEventListener('change', () => apply(true));
  document.querySelector('#scale-reset').addEventListener('click', () => {
    slider.value = 100;
    apply(true);
  });
})();
