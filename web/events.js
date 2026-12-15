/* Read-only journal, personal time zone and administrator settings. */
(() => {
  'use strict';
  const levels = {ERROR:'Error', WARNING:'Warning', INFO:'Info', DEBUG:'Debug'};
  const servers = ['time.cloudflare.com', 'time.google.com', 'pool.ntp.org'];
  const stamp = {day:'2-digit', month:'2-digit', year:'numeric', hour:'2-digit', minute:'2-digit', second:'2-digit'};

  async function request(ctx, path, method='GET', body, signal=ctx.signal) {
    const active = AbortSignal.any([signal, AbortSignal.timeout(15000)]);
    try {
      const result = await ctx.api(path, method, body, active);
      active.throwIfAborted();
      return result;
    } catch (error) {
      if (active.reason?.name === 'TimeoutError') throw new Error('Сервер не ответил за 15 секунд. Повторите попытку.');
      throw error;
    }
  }

  function options(esc, values, selected) {
    return values.map(([value, label]) =>
      `<option value="${esc(value)}"${value === selected ? ' selected' : ''}>${esc(label)}</option>`).join('');
  }

  function render(ctx) {
    const {view, head, icon, esc} = ctx;
    const page = new AbortController();
    const signal = AbortSignal.any([ctx.signal, page.signal]);
    view.innerHTML = head('ДИАГНОСТИКА', 'События', 'Журнал всех контейнеров приложения. Новые записи внизу.') + `
      <section class="card events" aria-label="Журнал событий">
        <div class="event-tools">
          <span>${icon('clock')}<span id="event-zone"></span></span>
          <span id="event-count" role="status"></span>
          <sakuga-checkbox class="checkbox-label" id="event-auto" aria-label="Автообновление" checked><span>Автообновление</span></sakuga-checkbox>
          <sakuga-button type="button" variant="secondary" id="event-refresh">${icon('refresh')}<span>Обновить</span></sakuga-button>
        </div>
        <div id="event-error" class="form-error" role="alert"></div>
        <div id="event-feed" role="region" aria-label="Записи журнала" tabindex="0">
          <div class="event-history" hidden>
            <sakuga-button id="event-more" type="button" variant="secondary">${icon('arrow-up')}Показать более ранние</sakuga-button>
          </div>
          <div class="empty" id="event-empty" role="status">Загружаем события…</div>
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
      return `<li data-id="${esc(id)}" tabindex="-1">
        <time datetime="${esc(new Date(time).toISOString())}">${esc(AWGClock.format(time,stamp))}</time>
        <strong>${esc(service)}</strong>
        <span class="event-level" data-level="${esc(level)}">${esc(levels[level] || level)}</span>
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
      auto.querySelector('span').textContent = paused ? 'Авто · пауза' : 'Автообновление';
      auto.title = paused ? 'Прокрутите журнал вниз, чтобы возобновить обновление' : 'Обновлять каждые 5 секунд';
      refresh.querySelector('span').textContent = reading ? 'К последним' : 'Обновить';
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
        if (!Array.isArray(data.events)) throw new Error('Сервер вернул некорректный журнал.');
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
        count.textContent = list.childElementCount ? 'Показано ' + list.childElementCount.toLocaleString('ru-RU') : '';
        empty.hidden = !!list.childElementCount;
        if (!empty.hidden) empty.innerHTML = '<strong>Событий пока нет</strong>Здесь появятся новые записи журналов контейнеров.';
        if (!older) feed.scrollTop = feed.scrollHeight;
        reading = aboveBottom();
        updateAuto();
      } catch (ex) {
        if (active.aborted) return;
        error.textContent = ex.message;
        if (!list.childElementCount) empty.textContent = 'Не удалось загрузить журнал. Нажмите «Обновить».';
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
    ctx.showModal('Логирование', 'Настройки записи событий действуют для всех контейнеров приложения.', `
      <fieldset class="log-levels"><legend class="field-label">Уровни событий</legend>
        ${Object.entries(levels).map(([level,label]) => `<sakuga-checkbox name="levels" value="${level}" class="checkbox-label" ${saved.levels.includes(level) ? 'checked' : ''}>${label}</sakuga-checkbox>`).join('')}
      </fieldset>
      <div class="field"><label for="log-rotation">Ротация журнала</label>
        <sakuga-select id="log-rotation" name="rotation">${options(esc,[['size','По размеру'],['time','По времени']],saved.rotation)}</sakuga-select>
      </div>
      <div class="field"><label for="log-size">Размер файла, МБ</label>
        <sakuga-input id="log-size" name="sizeMB" inputmode="numeric" maxlength="3" value="${esc(saved.sizeMB)}" aria-describedby="size-hint modal-error"></sakuga-input>
        <small id="size-hint">От 1 до 100 МБ</small>
      </div>
      <div class="field"><label for="log-hours">Интервал, ч</label>
        <sakuga-input id="log-hours" name="hours" inputmode="numeric" maxlength="3" value="${esc(saved.hours)}" aria-describedby="hours-hint modal-error"></sakuga-input>
        <small id="hours-hint">От 1 до 168 часов. При достижении 100 МБ новый файл создаётся досрочно.</small>
      </div>
      <div class="notice">Хранятся текущий файл журнала и два предыдущих.</div>`, async form => {
      const selected = new FormData(form).getAll('levels');
      if (!selected.length) throw new Error('Выберите хотя бы один уровень событий.');
      const {rotation, sizeMB, hours} = form.elements;
      const bySize = rotation.value === 'size';
      const input = bySize ? sizeMB : hours, value = input.value.trim(), max = bySize ? 100 : 168;
      if (!/^\d+$/.test(value) || Number(value) < 1 || Number(value) > max) {
        input.focus();
        throw new Error(`Введите целое число от 1 до ${max}.`);
      }
      await request(ctx,'/settings/logging','PUT',{
        levels:selected, rotation:rotation.value,
        sizeMB:bySize ? Number(value) : saved.sizeMB, hours:bySize ? saved.hours : Number(value)
      });
      ctx.toast('Настройки логирования сохранены');
    });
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
    const zones = new Set(['UTC', status.defaultTimeZone, status.timeZone, ...(Intl.supportedValuesOf?.('timeZone') || [])]);
    const choices = [['','Из .env · ' + status.defaultTimeZone], ...[...zones].map(zone => [zone,zone])];
    const ntp = admin ? `
      <div class="field ntp-settings">
        <sakuga-checkbox id="ntp-enabled" class="checkbox-label" name="ntpEnabled" aria-describedby="ntp-help" ${status.ntpEnabled ? 'checked' : ''}>Синхронизация по NTP</sakuga-checkbox>
        <small id="ntp-help">Общая настройка для всех пользователей панели. NTP корректирует время на экранах панели. Системные часы сервера остаются без изменений.</small>
      </div>
      <div class="field"><label for="ntp-server">Сервер NTP</label>
        <sakuga-select id="ntp-server" name="ntpServer">${options(esc,servers.map(name => [name,name]),status.ntpServer)}</sakuga-select>
      </div>
      <div class="time-status">
        <div id="ntp-status" role="status"></div><div class="form-error" id="ntp-error" role="alert"></div>
        <sakuga-button type="button" variant="secondary" id="ntp-sync">${ctx.icon('refresh')}Синхронизировать</sakuga-button>
      </div>` : '';
    ctx.applyClock(status);
    ctx.showModal(admin ? 'Время' : 'Часовой пояс', 'Часовой пояс меняется только для вашей учётной записи.', `
      <div class="field"><label for="time-zone">Часовой пояс IANA</label>
        <sakuga-select id="time-zone" name="timeZone">${options(esc,choices,status.useDefaultTimeZone ? '' : status.timeZone)}</sakuga-select>
      </div>
      <div class="time-current"><span>Время панели</span><strong id="panel-time"></strong></div>
      ${ntp}`, async form => {
      const settings = {timeZone:form.elements.timeZone.value};
      if (admin) {
        settings.ntpEnabled = form.elements.ntpEnabled.checked;
        settings.ntpServer = form.elements.ntpServer.value;
      }
      const result = await request(ctx,'/time','PUT',settings);
      ctx.applyClock(result);
      ctx.toast(admin ? 'Настройки времени сохранены' : 'Часовой пояс сохранён');
    });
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
    let busy = false, check;
    function display() {
      const enabled = ntpEnabled.checked;
      const changed = status.ntpEnabled !== enabled || (enabled && status.ntpServer !== ntpServer.value);
      ntpServer.parentElement.hidden = !enabled;
      sync.hidden = !enabled;
      sync.disabled = busy || changed || status.syncing;
      message.textContent = changed ? 'Сохраните изменения, чтобы применить настройки NTP.'
        : !enabled ? 'Синхронизация отключена'
        : busy || status.syncing ? 'Синхронизация…'
        : status.lastSyncMs ? 'Последняя синхронизация · ' + AWGClock.format(status.lastSyncMs,stamp)
        : 'Успешных синхронизаций пока нет';
      problem.textContent = enabled && !changed ? status.error || '' : '';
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
        ctx.applyClock(status);
        tick();
        poll();
      } catch (error) {
        if (!signal.aborted) status = {...status, syncing:false, error:error.message};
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
      ${ctx.admin ? `<sakuga-button id="settings-logging" type="button" variant="secondary">${ctx.icon('activity')}Логирование${ctx.icon('chevron')}</sakuga-button>` : ''}
      <sakuga-button id="settings-time" type="button" variant="secondary">${ctx.icon('clock')}${ctx.admin ? 'Время' : 'Часовой пояс'}${ctx.icon('chevron')}</sakuga-button>`;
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
