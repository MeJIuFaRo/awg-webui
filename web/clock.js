// Timestamps and history cursors stay in server epoch milliseconds. Apply
// the panel's NTP correction once, at the display boundary.
(() => {
  'use strict';
  const tr = window.AWGI18n?.tr ?? (ru => ru);
  const locale = () => window.AWGI18n?.locale() ?? 'ru-RU';
  let zone, defaultZone, offset, base, started;
  const formats = new Map();

  function reset() {
    zone = defaultZone = 'UTC';
    base = Date.now();
    started = performance.now();
    offset = 0;
    formats.clear();
  }

  function apply(status) {
    if (!status || !Number.isFinite(status.nowMs) || !Number.isFinite(status.offsetMs)) return;
    if (status.timeZone !== zone) {
      try { new Intl.DateTimeFormat(locale(), {timeZone:status.timeZone}); }
      catch { return; }
      zone = status.timeZone;
      formats.clear();
    }
    defaultZone = status.defaultTimeZone || zone;
    offset = status.offsetMs;
    base = status.nowMs - offset;
    started = performance.now();
  }

  function format(date, options) {
    const ms = Number(date);
    if (!Number.isFinite(ms)) return tr('Нет данных','No data');
    const language = locale();
    const key = JSON.stringify([language,options]);
    if (!formats.has(key)) formats.set(key,new Intl.DateTimeFormat(language,{hourCycle:'h23',...options,timeZone:zone}));
    return formats.get(key).format(ms+offset);
  }

  reset();
  window.AWGClock = {
    apply, reset, format,
    now:() => base + performance.now() - started,
    label:() => zone,
    defaultZone:() => defaultZone
  };
})();
