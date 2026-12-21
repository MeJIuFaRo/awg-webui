/* Read-only journal, personal time zone and administrator settings. */
(() => {
  'use strict';
  const tr = window.AWGI18n?.tr ?? (ru => ru);
  const levels = {ERROR:'Error', WARNING:'Warning', INFO:'Info', DEBUG:'Debug'};
  const pages = new WeakMap();
  const servers = ['time.cloudflare.com', 'time.google.com', 'pool.ntp.org'];
  const stamp = {day:'2-digit', month:'2-digit', year:'numeric', hour:'2-digit', minute:'2-digit', second:'2-digit'};

  // Journal records retain stable service tags, including entries written before
  // the UI started showing Docker names. Only two services set container_name.
  function containerName(service, project) {
    switch (service) {
      case 'awg': return 'amnezia-awg2';
      case 'unbound': return 'amnezia-dns';
      case 'web': case 'events': case 'edge': case 'warp': case 'updater':
        return `${project || 'awg-webui'}-${service}-1`;
      default: return service;
    }
  }

  async function request(ctx, path, method='GET', body, signal=ctx.signal) {
    const active = AbortSignal.any([signal, AbortSignal.timeout(15000)]);
    try {
      const result = await ctx.api(path, method, body, active);
      active.throwIfAborted();
      return result;
    } catch (error) {
      if (active.reason?.name === 'TimeoutError') {
        throw new Error(tr('Сервер не ответил за 15 секунд. Повторите попытку.', 'The server did not respond within 15 seconds. Try again.'));
      }
      throw error;
    }
  }

  function options(esc, values, selected) {
    return values.map(([value, label]) =>
      `<option value="${esc(value)}"${value === selected ? ' selected' : ''}>${esc(label)}</option>`).join('');
  }

  function render(ctx) {
    const {view, head, icon, esc} = ctx;
    const autoEnabled = view.querySelector('#event-auto')?.checked ?? true;
    pages.get(view)?.abort();
    const page = new AbortController();
    pages.set(view, page);
    const signal = AbortSignal.any([ctx.signal, page.signal]);
    view.innerHTML = head(tr('ДИАГНОСТИКА','DIAGNOSTICS'), tr('События','Events'),
      tr('Журнал всех контейнеров приложения. Новые записи внизу.','Logs from all application containers. New entries appear at the bottom.')) + `
      <section class="card events" aria-label="${tr('Журнал событий','Event log')}">
        <div class="event-tools">
          <span>${icon('clock')}<span id="event-zone"></span></span>
          <span id="event-count" role="status"></span>
          <sakuga-checkbox class="checkbox-label" id="event-auto" aria-label="${tr('Автообновление','Auto-refresh')}" ${autoEnabled ? 'checked' : ''}><span>${tr('Автообновление','Auto-refresh')}</span></sakuga-checkbox>
          <sakuga-button type="button" variant="secondary" id="event-refresh">${icon('refresh')}<span>${tr('Обновить','Refresh')}</span></sakuga-button>
        </div>
        <div id="event-error" class="form-error" role="alert"></div>
        <div id="event-feed" role="region" aria-label="${tr('Записи журнала','Log entries')}" tabindex="0">
          <div class="event-history" hidden>
            <sakuga-button id="event-more" type="button" variant="secondary">${icon('arrow-up')}${tr('Показать более ранние','Show earlier entries')}</sakuga-button>
          </div>
          <div class="empty" id="event-empty" role="status">${tr('Загружаем события…','Loading events…')}</div>
          <ol id="event-list"></ol>
        </div>
      </section>`;
    const root = view.querySelector('.events');
    AWGFields.bind(root);
    const find = id => root.querySelector('#' + id);
    const feed = find('event-feed'), list = find('event-list');
    const empty = find('event-empty'), error = find('event-error'), count = find('event-count');
    const more = find('event-more'), auto = find('event-auto'), refresh = find('event-refresh');
    const zone = find('event-zone');
    let timer, pending, reading = false;

    function row({id, time, level, service, message}) {
      const label = Object.hasOwn(levels,level) ? levels[level] : level;
      return `<li data-id="${esc(id)}" tabindex="-1">
        <time datetime="${esc(new Date(time).toISOString())}">${esc(AWGClock.format(time,stamp))}</time>
        <strong>${esc(containerName(service, ctx.composeProject))}</strong>
        <span class="event-level" data-level="${esc(level)}" lang="en" translate="no">${esc(label)}</span>
        <span class="event-message">${esc(message)}</span>
      </li>`;
    }

    // Account for fractional scroll positions at non-default panel zoom.
    function aboveBottom() {
      return feed.scrollHeight - feed.clientHeight - feed.scrollTop > 2;
    }
    function paused() {
      const selection = document.getSelection();
      return aboveBottom() || (selection && !selection.isCollapsed && selection.containsNode(list,true));
    }
    function schedule() {
      clearTimeout(timer);
      if (!signal.aborted && auto.checked && !document.hidden && !reading && !pending) {
        timer = setTimeout(() => paused() ? schedule() : load('poll'), 5000);
      }
    }
    function updateAuto() {
      const paused = reading && auto.checked;
      auto.querySelector('span').textContent = paused ? tr('Авто · пауза','Auto-refresh paused') : tr('Автообновление','Auto-refresh');
      auto.title = paused
        ? tr('Прокрутите журнал вниз, чтобы возобновить обновление','Scroll to the bottom to resume auto-refresh')
        : tr('Обновлять каждые 5 секунд','Refresh every 5 seconds');
      refresh.querySelector('span').textContent = reading ? tr('К последним','Go to latest') : tr('Обновить','Refresh');
      schedule();
    }

    async function load(action) {
      clearTimeout(timer);
      if (signal.aborted) return;
      const older = action === 'older', poll = action === 'poll';
      if (pending && (older || poll)) return;
      pending?.abort();
      const task = pending = new AbortController();
      const active = AbortSignal.any([signal, task.signal]);
      const params = new URLSearchParams();
      if (older) params.set('before', list.firstElementChild.dataset.id);
      params.set('limit', '100');
      more.disabled = true;
      if (!poll) feed.setAttribute('aria-busy','true');
      try {
        const data = await request(ctx, '/events?' + params, 'GET', undefined, active);
        if (active.aborted || (poll && (!auto.checked || paused()))) return;
        if (!Array.isArray(data.events)) throw new Error(tr('Сервер вернул некорректный журнал.','The server returned an invalid log.'));
        const label = AWGClock.label();
        error.textContent = '';
        // The API pages backwards. Keep the DOM in reading order, oldest first.
        const rows = data.events.slice().reverse();
        if (older) {
          const first = list.firstElementChild;
          const history = rows.filter(entry => entry.id < Number(first.dataset.id));
          // Measure at response time, including the history button disappearing
          // on the final page. The previously visible text stays in place.
          const distance = feed.scrollHeight - feed.scrollTop;
          list.insertAdjacentHTML('afterbegin',history.map(row).join(''));
          more.parentElement.hidden = !data.more || !history.length;
          feed.scrollTop = feed.scrollHeight - distance;
          first.previousElementSibling?.focus({preventScroll:true});
        } else {
          const last = list.lastElementChild;
          const overlap = rows.findIndex(entry => String(entry.id) === last?.dataset.id);
          if (overlap >= 0 && zone.textContent === label &&
              AWGClock.format(rows[overlap].time,stamp) === last.querySelector('time').textContent &&
              (data.more || overlap + 1 === list.childElementCount)) {
            // Bound growth from unattended polling, keeping manually loaded pages.
            const capacity = Math.max(500,list.childElementCount);
            const fresh = rows.slice(overlap + 1);
            if (!fresh.length && poll) return;
            list.insertAdjacentHTML('beforeend',fresh.map(row).join(''));
            while (list.childElementCount > capacity) {
              list.firstElementChild.remove();
              more.parentElement.hidden = false;
            }
          } else {
            // A full page of new records may have arrived. Avoid a gap in history.
            list.innerHTML = rows.map(row).join('');
            more.parentElement.hidden = !data.more || !rows.length;
          }
          zone.textContent = label;
        }
        const shown = list.childElementCount.toLocaleString(window.AWGI18n?.locale() ?? 'ru-RU');
        count.textContent = list.childElementCount ? tr(`Показано ${shown}`,`Showing ${shown}`) : '';
        empty.hidden = !!list.childElementCount;
        if (!empty.hidden) empty.innerHTML = `<strong>${tr('Событий пока нет','No events yet')}</strong>${tr('Здесь появятся новые записи журналов контейнеров.','New container log entries will appear here.')}`;
        if (!older) feed.scrollTop = feed.scrollHeight;
        reading = aboveBottom();
        updateAuto();
      } catch (ex) {
        if (active.aborted) return;
        error.textContent = ex.message;
        if (!list.childElementCount) empty.textContent = tr('Не удалось загрузить журнал. Нажмите «Обновить».','Could not load the log. Select Refresh to try again.');
      } finally {
        if (pending === task) {
          pending = null;
          feed.removeAttribute('aria-busy');
          more.disabled = false;
          schedule();
        }
      }
    }

    feed.addEventListener('scroll', () => {
      if (reading === aboveBottom()) return;
      reading = aboveBottom();
      updateAuto();
    }, {passive:true});
    auto.addEventListener('change', updateAuto);
    refresh.addEventListener('click', () => { feed.scrollTop = feed.scrollHeight; load('refresh'); });
    more.addEventListener('click', () => load('older'));
    document.addEventListener('visibilitychange', schedule, {signal});
    signal.addEventListener('abort', () => clearTimeout(timer), {once:true});
    zone.textContent = AWGClock.label();
    updateAuto();
    load('initial');
    return () => page.abort();
  }

  function logging(ctx, saved) {
    const {esc} = ctx;
    ctx.showModal(tr('Логирование','Logging'),
      tr('Уровни применяются ко всем контейнерам без перезапуска. Уровень Debug включает диагностические сводки.','Levels apply to all containers without a restart. Debug enables diagnostic summaries.'), `
      <fieldset class="log-levels"><legend class="field-label">${tr('Уровни событий','Log levels')}</legend>
        ${Object.entries(levels).map(([level,label]) => `<sakuga-checkbox name="levels" value="${level}" class="checkbox-label" lang="en" translate="no" ${saved.levels.includes(level) ? 'checked' : ''}>${label}</sakuga-checkbox>`).join('')}
      </fieldset>
      <div class="field"><label for="log-rotation">${tr('Ротация журнала','Log rotation')}</label>
        <sakuga-select id="log-rotation" name="rotation" placeholder="${tr('Выберите значение','Choose a value')}">${options(esc,[['size',tr('По размеру','By size')],['time',tr('По времени','By time')]],saved.rotation)}</sakuga-select>
      </div>
      <div class="field"><label for="log-size">${tr('Размер файла, МБ','File size, MB')}</label>
        <sakuga-input id="log-size" name="sizeMB" inputmode="numeric" maxlength="3" value="${esc(saved.sizeMB)}" aria-describedby="size-hint modal-error"></sakuga-input>
        <small id="size-hint">${tr('От 1 до 100 МБ','1 to 100 MB')}</small>
      </div>
      <div class="field"><label for="log-hours">${tr('Интервал, ч','Interval, hours')}</label>
        <sakuga-input id="log-hours" name="hours" inputmode="numeric" maxlength="3" value="${esc(saved.hours)}" aria-describedby="hours-hint modal-error"></sakuga-input>
        <small id="hours-hint">${tr('От 1 до 168 часов. При достижении 100 МБ новый файл создаётся досрочно.','1 to 168 hours. The log rotates sooner if the file reaches 100 MB.')}</small>
      </div>
      <div class="notice">${tr('Хранятся текущий файл журнала и два предыдущих.','The server keeps the current log file and the two previous files.')}</div>`, async form => {
      const selected = new FormData(form).getAll('levels');
      if (!selected.length) throw new Error(tr('Выберите хотя бы один уровень событий.','Select at least one log level.'));
      const {rotation, sizeMB, hours} = form.elements;
      const bySize = rotation.value === 'size';
      const input = bySize ? sizeMB : hours, value = input.value.trim(), max = bySize ? 100 : 168;
      if (!/^\d+$/.test(value) || Number(value) < 1 || Number(value) > max) {
        input.focus();
        throw new Error(tr(`Введите целое число от 1 до ${max}.`,`Enter a whole number from 1 to ${max}.`));
      }
      await request(ctx,'/settings/logging','PUT',{
        levels:selected, rotation:rotation.value,
        sizeMB:bySize ? Number(value) : saved.sizeMB, hours:bySize ? saved.hours : Number(value)
      });
      ctx.toast(tr('Настройки логирования сохранены','Logging settings saved'));
    }, tr('Сохранить','Save'));
    const {rotation, sizeMB, hours} = document.querySelector('#modal-form').elements;
    function display() {
      sizeMB.parentElement.hidden = rotation.value !== 'size';
      hours.parentElement.hidden = rotation.value !== 'time';
    }
    rotation.addEventListener('change',display);
    display();
  }

  function time(ctx, status) {
    const {esc, admin} = ctx;
    const initialZone = status.timeZone || status.defaultTimeZone || 'UTC';
    const inherited = status.useDefaultTimeZone;
    const zones = new Set(['UTC', status.defaultTimeZone, initialZone, ...(Intl.supportedValuesOf?.('timeZone') || [])]);
    const choices = [...zones].filter(Boolean).map(zone => [zone,zone]);
    const ntp = admin ? `
      <div class="field ntp-settings">
        <sakuga-checkbox id="ntp-enabled" class="checkbox-label" name="ntpEnabled" aria-describedby="ntp-help" ${status.ntpEnabled ? 'checked' : ''}>${tr('Синхронизация по NTP','NTP synchronization')}</sakuga-checkbox>
        <small id="ntp-help">${tr('Общая настройка для всех пользователей панели. NTP корректирует время на экранах панели. Системные часы сервера остаются без изменений.','This setting applies to all panel users. NTP corrects the time displayed in the panel. The server system clock is unchanged.')}</small>
      </div>
      <div class="field"><label for="ntp-server">${tr('Сервер NTP','NTP server')}</label>
        <sakuga-select id="ntp-server" name="ntpServer" placeholder="${tr('Выберите значение','Choose a value')}">${options(esc,servers.map(name => [name,name]),status.ntpServer)}</sakuga-select>
      </div>
      <div class="time-status">
        <div id="ntp-status" role="status"></div><div class="form-error" id="ntp-error" role="alert"></div>
        <sakuga-button type="button" variant="secondary" id="ntp-sync">${ctx.icon('refresh')}${tr('Синхронизировать','Synchronize')}</sakuga-button>
      </div>` : '';
    ctx.applyClock(status);
    ctx.showModal(admin ? tr('Время','Time') : tr('Часовой пояс','Time zone'),
      tr('Часовой пояс меняется только для вашей учётной записи.','Time zone changes apply only to your account.'), `
      <div class="field"><label for="time-zone">${tr('Часовой пояс IANA','IANA time zone')}</label>
        <sakuga-select id="time-zone" name="timeZone" placeholder="${tr('Выберите значение','Choose a value')}">${options(esc,choices,initialZone)}</sakuga-select>
      </div>
      <div class="time-current"><span>${tr('Время панели','Panel time')}</span><strong id="panel-time"></strong></div>
      ${ntp}`, async form => {
      // Saving NTP alone must not pin the account to today's server time zone.
      const zone = form.elements.timeZone.value;
      const settings = {timeZone:inherited && zone === initialZone ? '' : zone};
      if (admin) {
        settings.ntpEnabled = form.elements.ntpEnabled.checked;
        settings.ntpServer = form.elements.ntpServer.value;
      }
      const result = await request(ctx,'/time','PUT',settings);
      ctx.applyClock(result);
      ctx.toast(admin ? tr('Настройки времени сохранены','Time settings saved') : tr('Часовой пояс сохранён','Time zone saved'));
    }, tr('Сохранить','Save'));
    const modal = document.querySelector('#modal'), form = modal.querySelector('form');

    const clock = form.querySelector('#panel-time'), dialog = new AbortController();
    const signal = AbortSignal.any([ctx.signal, dialog.signal]);
    function tick() { clock.textContent = AWGClock.format(AWGClock.now(),stamp) + ' · ' + AWGClock.label(); }
    tick();
    const interval = setInterval(tick,1000);
    modal.addEventListener('close', () => dialog.abort(), {once:true,signal});
    signal.addEventListener('abort', () => clearInterval(interval), {once:true});
    if (!admin) return;

    const {ntpEnabled, ntpServer} = form.elements;
    const sync = form.querySelector('#ntp-sync'), submit = form.querySelector('[type=submit]');
    const message = form.querySelector('#ntp-status'), problem = form.querySelector('#ntp-error');
    let busy = false, check, syncError = '';
    function display() {
      const enabled = ntpEnabled.checked;
      const changed = status.ntpEnabled !== enabled || (enabled && status.ntpServer !== ntpServer.value);
      ntpServer.parentElement.hidden = !enabled;
      sync.hidden = !enabled;
      sync.disabled = busy || changed || status.syncing;
      message.textContent = changed ? tr('Сохраните изменения, чтобы применить настройки NTP.','Save your changes to apply the NTP settings.')
        : !enabled ? tr('Синхронизация отключена','Synchronization is off')
        : busy || status.syncing ? tr('Синхронизация…','Synchronizing…')
        : status.lastSyncMs ? tr('Последняя синхронизация','Last synchronized') + ' · ' + AWGClock.format(status.lastSyncMs,stamp)
        : tr('Успешных синхронизаций пока нет','No successful synchronizations yet');
      const ntpError = status.error && (window.AWGI18n?.error(status.error) ?? status.error);
      problem.textContent = enabled && !changed ? syncError || ntpError || '' : '';
    }
    function poll() {
      if (status.syncing && !signal.aborted) check = setTimeout(() => synchronize(false),1500);
    }
    async function synchronize(manual) {
      if (busy || signal.aborted) return;
      if (submit.disabled) return poll();
      busy = submit.disabled = true;
      display();
      try {
        status = manual ? await request(ctx,'/time/sync','POST',{},signal)
          : await request(ctx,'/time','GET',undefined,signal);
        syncError = '';
        ctx.applyClock(status);
        tick();
        poll();
      } catch (error) {
        if (!signal.aborted) {
          status = {...status, syncing:false};
          syncError = error.message;
        }
      } finally {
        busy = submit.disabled = false;
        display();
      }
    }
    sync.addEventListener('click', () => synchronize(true));
    ntpEnabled.addEventListener('change', display);
    ntpServer.addEventListener('change', display);
    display();
    poll();
    signal.addEventListener('abort', () => clearTimeout(check), {once:true});
  }

  function settings(ctx) {
    const root = ctx.view.querySelector('#server-preferences');
    const modal = document.querySelector('#modal');
    ctx.signal.addEventListener('abort', () => {
      if (modal.open && modal.querySelector('.log-levels,.time-current')) modal.close();
    }, {once:true});
    root.innerHTML = `
      ${ctx.admin ? `<sakuga-button id="settings-logging" type="button" variant="secondary">${ctx.icon('activity')}${tr('Логирование','Logging')}${ctx.icon('chevron')}</sakuga-button>` : ''}
      <sakuga-button id="settings-time" type="button" variant="secondary">${ctx.icon('clock')}${ctx.admin ? tr('Время','Time') : tr('Часовой пояс','Time zone')}${ctx.icon('chevron')}</sakuga-button>`;
    let pending = false;
    function bind(id, path, open) {
      const button = root.querySelector(id);
      button.shadowRoot.querySelector('button').setAttribute('aria-haspopup','dialog');
      button.addEventListener('click', async () => {
        if (pending || ctx.signal.aborted) return;
        pending = true;
        button.setAttribute('aria-busy','true');
        try {
          const data = await request(ctx,path);
          if (!modal.open) open(ctx,data);
        } catch (error) { ctx.reportError(error); }
        finally { pending = false; button.removeAttribute('aria-busy'); }
      });
    }
    if (ctx.admin) bind('#settings-logging','/settings/logging',logging);
    bind('#settings-time','/time',time);
  }

  window.AWGEvents = {render,settings};
})();
