/* Keep native values, constraints and form events behind the Sakuga picker. */
(() => {
  'use strict';
  const tr = window.AWGI18n?.tr ?? (ru => ru);

  function bindChoice(select) {
    const host = document.createElement('sakuga-accordion');
    const label = select.labels[0];
    const name = select.getAttribute('aria-label') || label?.textContent.trim() || select.name;
    host.setAttribute('heading', select.selectedOptions[0].label);
    select.after(host);
    const {shadowRoot, hdr, body, frameSvg} = host;
    const title = shadowRoot.querySelector('.hdr-txt');
    const list = shadowRoot.querySelector('.rows');

    // The vendor draws a 256px SVG with 34px gutters and a fixed demo body.
    // Stretch the frame with the field and measure our real rows on expansion.
    frameSvg.setAttribute('preserveAspectRatio', 'none');
    for (const part of ['frame','hdr-fill','hdr-txt','chev-wrap','chev','spin-arc','rows','bg','out','fold','sh']) {
      shadowRoot.querySelector('.' + part).part.add(part);
    }
    // No accordion effect uses the back canvas. Detach it so the shared clock
    // cannot retain the entire form when a dialog or DNS page is replaced.
    const canvas = shadowRoot.querySelector('canvas.back');
    canvas.remove();
    canvas.width = canvas.height = 0;

    hdr.setAttribute('aria-haspopup', 'listbox');
    hdr.setAttribute('aria-controls', 'options');
    hdr.disabled = select.disabled;
    list.id = 'options';
    list.setAttribute('role', 'listbox');
    list.setAttribute('aria-label', name);
    body.inert = true;
    const rows = [...select.options].filter(option => !option.disabled).map(option => {
      const row = document.createElement('button');
      row.type = 'button';
      row.className = 'row';
      row.part.add('option');
      row.value = option.value;
      row.textContent = option.label;
      row.setAttribute('role', 'option');
      row.addEventListener('click', () => {
        close();
        if (select.value === row.value) return;
        select.value = row.value;
        select.dispatchEvent(new Event('input', {bubbles:true}));
        select.dispatchEvent(new Event('change', {bubbles:true}));
      });
      return row;
    });
    list.replaceChildren(...rows);
    host.rows = rows;
    select.hidden = true;
    label?.addEventListener('click', event => {
      event.preventDefault();
      hdr.focus();
    });

    if (select.required) {
      list.setAttribute('aria-required', 'true');
      const error = document.createElement('small');
      error.className = 'choice-error';
      error.setAttribute('role', 'alert');
      host.after(error);
      const help = document.getElementById(select.getAttribute('aria-describedby'));
      hdr.ariaDescribedByElements = [help, error].filter(Boolean);
      select.addEventListener('invalid', event => {
        // A hidden select cannot anchor the browser's validation bubble.
        event.preventDefault();
        error.textContent = select.validity.valueMissing ? title.textContent : select.validationMessage;
        hdr.setAttribute('aria-invalid', 'true');
        window.AWGMotion?.result(host, true);
        if (select.form.querySelector(':invalid') === select) queueMicrotask(() => hdr.focus());
      });
      select.addEventListener('change', clearError);
      select.form.addEventListener('reset', clearError);
      function clearError() {
        error.textContent = '';
        hdr.removeAttribute('aria-invalid');
      }
    }

    function sync() {
      const value = select.selectedOptions[0]?.label || '';
      host.setAttribute('heading', value);
      title.textContent = value;
      hdr.setAttribute('aria-label', [name, value, select.required && tr('Обязательное поле','Required field')].filter(Boolean).join('. '));
      for (const row of rows) {
        row.part.toggle('selected', row.value === select.value);
        row.setAttribute('aria-selected', String(row.value === select.value));
      }
    }
    select.addEventListener('change', sync);
    select.form?.addEventListener('reset', () => queueMicrotask(sync));
    sync();

    function focusRow(row) {
      for (const item of rows) item.tabIndex = item === row ? 0 : -1;
      row.focus();
    }
    function close() {
      hdr.focus({preventScroll:true});
      host.close();
    }
    host.addEventListener('toggle', () => {
      body.inert = !host.isOpen;
      host.toggleAttribute('data-open', host.isOpen);
      if (!host.isOpen) return;
      host.fullBodyH = list.offsetHeight;
      focusRow(rows.find(row => row.value === select.value) || rows[0]);
    });
    host.addEventListener('focusout', () => host.close());
    shadowRoot.addEventListener('keydown', event => {
      const {key} = event;
      if (key === 'Escape' && host.isOpen) {
        event.preventDefault();
        event.stopPropagation();
        close();
        return;
      }
      // Enter and Space activate the focused button natively. Navigation
      // alone never commits a value, including the first administrator role.
      if (event.repeat && (key === 'Enter' || key === ' ')) event.preventDefault();
      const forward = key === 'ArrowDown' || key === 'ArrowRight';
      const backward = key === 'ArrowUp' || key === 'ArrowLeft';
      if (key !== 'Home' && key !== 'End' && !forward && !backward) return;
      event.preventDefault();
      const current = rows.indexOf(event.target);
      host.open();
      if (key === 'Home') focusRow(rows[0]);
      else if (key === 'End' || (current < 0 && backward)) focusRow(rows.at(-1));
      else if (current >= 0) focusRow(rows[current + (forward ? 1 : -1)] || rows[current]);
    });
  }

  function bind(root) {
    for (const select of root.querySelectorAll('select:not([hidden])')) bindChoice(select);
  }
  window.AWGChoices = {bind};
})();
