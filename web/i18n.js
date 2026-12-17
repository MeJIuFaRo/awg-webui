// The server supplies the installation default in <html lang>. A language
// chosen before authentication belongs to the sign-in screen only.
(() => {
  'use strict';
  const root = document.documentElement;
  const defaultLanguage = root.lang === 'ru' ? 'RU' : 'EN';
  const valid = value => value === 'EN' || value === 'RU';
  let current = defaultLanguage;
  root.lang = current.toLowerCase();

  window.AWGI18n = {
    defaultLanguage,
    get language() { return current; },
    tr: (ru, en) => current === 'RU' ? ru : en,
    locale: () => current === 'RU' ? 'ru-RU' : 'en-US',
    error: message => message,
    select(value) {
      if (value === '') value = defaultLanguage;
      if (!valid(value) || current === value) return false;
      current = value;
      root.lang = current.toLowerCase();
      return true;
    },
    // Serialize writes per session. Rapid changes only need the latest choice.
    preference(initial, save, render, report) {
      let saved = valid(initial) ? initial : '';
      let selected = saved, saving = false;
      return {
        get value() { return selected; },
        get saving() { return saving; },
        async change(value) {
          if (value === selected || (value !== '' && !valid(value))) return;
          selected = value;
          render(selected);
          if (saving) return;
          saving = true;
          try {
            while (saved !== selected) {
              const next = selected;
              try {
                await save(next);
                saved = next;
              } catch (error) {
                if (error.name === 'AbortError') return;
                if (next !== selected) continue;
                selected = saved;
                render(saved);
                report(error);
              }
            }
          } finally {
            saving = false;
          }
        }
      };
    }
  };
})();
