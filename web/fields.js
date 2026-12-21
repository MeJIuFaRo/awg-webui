/* Bridge native constraints, labels and form submission to the Sakuga fields. */
(() => {
  'use strict';
  function bind(root) {
    AWGChoices.bind(root);
    for (const host of root.querySelectorAll('sakuga-input, sakuga-checkbox')) {
      const checkbox = host.localName === 'sakuga-checkbox';
      const multiline = host.hasAttribute('multiline');
      const form = host.internals.form;
      let control = host.inp;
      if (checkbox) host.shadowRoot.querySelector('svg').part.add('tick');

      // Preserve line breaks in DNS lists and resolver addresses. The stock
      // single-line input strips them even when its value is set by script.
      if (multiline) {
        const area = document.createElement('textarea');
        area.setAttribute('part', 'input multiline');
        area.placeholder = host.getAttribute('placeholder') || '';
        area.value = host.textContent;
        host.replaceChildren();
        control.replaceWith(area);
        host.inp = control = area;
      }
      const password = control.type === 'password';
      if (password) {
        control.spellcheck = false;
        control.autocapitalize = 'none';
        control.setAttribute('autocorrect','off');
      }
      for (const attr of ['required','maxlength','minlength','name','spellcheck','autocapitalize','inputmode']) {
        if (host.hasAttribute(attr)) control.setAttribute(attr,host.getAttribute(attr));
      }
      const label = host.getAttribute('aria-label') || host.internals.labels?.[0]?.textContent.trim();
      if (label) control.setAttribute('aria-label',label);
      if (host.hasAttribute('aria-describedby')) {
        const ids = host.getAttribute('aria-describedby').split(/\s+/);
        control.ariaDescribedByElements = ids.map(id=>document.getElementById(id)).filter(Boolean);
      }

      function sync() {
        // Never offer password values to the browser as form restoration state.
        if (password || multiline) host.internals.setFormValue(control.value, null);
        const valid = control.validity.valid;
        host.internals.setValidity(valid ? {} : control.validity, valid ? '' : control.validationMessage, control);
      }
      sync();
      control.addEventListener('input',sync);
      control.addEventListener('change',sync);
      if (checkbox || multiline || !form) continue;
      // Enter in a shadow tree has no implicit outer form submission.
      control.addEventListener('keydown',event=>{
        if (event.key !== 'Enter' || event.isComposing || event.defaultPrevented) return;
        event.preventDefault();
        const submit = form.querySelector('[type=submit]');
        if (submit && !submit.disabled) form.requestSubmit();
      });
    }
  }

  // Keep the selected File in this dialog only. The vendor emits a name,
  // then clears the native input before FormData can read it.
  function bindFile(drop, name, enabled = () => true) {
    const {tr} = window.AWGI18n;
    const form = drop.closest('form');
    const dialog = form.closest('dialog');
    const error = form.querySelector('.form-error');
    const root = drop.shadowRoot;
    const zone = root.querySelector('.zone');
    const input = root.querySelector('input[type=file]');
    const reset = root.querySelector('.reset');
    const heading = drop.parentElement.querySelector('.field-label')?.textContent;
    const prefix = heading ? heading + '. ' : '';
    const label = drop.getAttribute('label');
    zone.setAttribute('aria-label', prefix + label);
    zone.ariaDescribedByElements = [...drop.parentElement.querySelectorAll('small'), error];
    root.querySelector('.demo-pill').remove();
    root.querySelector('.fname').textContent = '';
    root.querySelector('.impact-doc span').textContent = '';
    root.querySelector('.sub').textContent = tr('или перетащите его сюда','or drag it here');
    reset.textContent = tr('Убрать файл','Remove file');
    if (prefix) reset.setAttribute('aria-label', prefix + reset.textContent);
    for (const part of ['lbl','sub','fname','reset','impact-doc','uploaded','idle-copy','chk']) {
      root.querySelector('.' + part).part.add(part);
    }
    input.tabIndex = -1;
    input.setAttribute('aria-hidden', 'true');
    // The vendor opens the picker for any Enter/Space inside the zone.
    reset.addEventListener('keydown', event => {
      if (event.key === 'Enter' || event.key === ' ') event.stopPropagation();
    });

    let file;
    function selectFile(next) {
      file = next;
      error.textContent = '';
      drop.toggleAttribute('data-selected', !!file);
      zone.setAttribute('aria-label', prefix + (file
        ? tr(`Выбран файл ${file.name}. Выбрать другой файл`,`Selected file ${file.name}. Choose a different file`)
        : label));
    }
    input.addEventListener('change', () => {
      if (input.files.length) selectFile(input.files[0]);
    }, true);
    zone.addEventListener('drop', event => {
      const files = event.dataTransfer?.files;
      if (files?.length === 1) return selectFile(files[0]);
      // Suppress Sakuga's demo filename for links, text and empty drops.
      event.preventDefault();
      event.stopImmediatePropagation();
      drop.setHover(false);
      drop.reset();
      selectFile(null);
      error.textContent = tr('Перетащите один текстовый файл.','Drop one text file.');
      window.AWGMotion.result(error, true);
    }, true);
    reset.addEventListener('click', () => {
      selectFile(null);
      zone.focus();
    });
    form.addEventListener('formdata', event => {
      if (file && enabled()) event.formData.set(name, file);
    });
    dialog.addEventListener('close', () => {
      file = null;
      // The shared Sakuga clock retains registered back canvases.
      const canvas = root.querySelector('canvas.back');
      canvas.remove();
      canvas.width = canvas.height = 0;
    }, {once: true});
  }

  window.AWGFields = {bind, bindFile};
})();
