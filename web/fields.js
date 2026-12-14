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
  window.AWGFields = {bind};
})();
