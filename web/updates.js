/* A server-side check is opt-in. Only an explicit confirmation can start an install. */
(() => {
  'use strict';
  const {tr} = AWGI18n;
  const $ = (selector, root=document) => root.querySelector(selector);
  const jobKey = 'awg-update-job';
  const validID = id => typeof id === 'string' && /^[a-f0-9]{32}$/.test(id);
  const validTag = tag => typeof tag === 'string' && /^v(?:0|[1-9]\d{0,8})(?:\.(?:0|[1-9]\d{0,8})){2}$/.test(tag);
  const terminal = phase => ['done','failed','rolled_back','manual'].includes(phase);
  const validJob = job => validID(job?.id) && validTag(job.version) &&
    Number.isInteger(job.percent) && job.percent >= 0 && job.percent <= 100 &&
    (terminal(job.phase) || ['queued','verify','pull','apply','health','rollback'].includes(job.phase));

  function error(code) {
    switch (code) {
      case 'offline': return tr('Нет связи с GitHub. Повторите проверку позже.','Could not reach GitHub. Check again later.');
      case 'busy': return tr('Сервер занят. Повторите проверку позже.','The server is busy. Check again later.');
      case 'manual': return tr('Установщик на сервере недоступен. Обновите панель вручную по инструкции к выпуску.',
        'The installer is unavailable on this server. Follow the release instructions to update manually.');
      case 'changed': return tr('Версия изменилась. Проверьте обновления ещё раз.','The version has changed. Check for updates again.');
      case 'unavailable': return tr('Сервис обновлений недоступен.','The update service is unavailable.');
      case 'invalid': return tr('Не удалось проверить данные выпуска.','Could not verify the release details.');
      case 'retry': return tr('Повторите проверку позже.','Check again later.');
      default: return tr('Не удалось выполнить запрос. Попробуйте ещё раз.','The request failed. Try again.');
    }
  }

  function phaseText(job) {
    switch (job.phase) {
      case 'queued': return tr('Ожидаем запуска установки…','Waiting for installation to start…');
      case 'verify': return tr('Проверяем выпуск…','Verifying the release…');
      case 'pull': return tr('Загружаем образы…','Downloading images…');
      case 'apply': return tr('Перезапускаем сервисы…','Restarting services…');
      case 'health': return tr('Проверяем работу сервисов…','Checking service health…');
      case 'rollback': return tr('Возвращаем предыдущую версию…','Restoring the previous version…');
      case 'done': return tr('Версия ' + job.version + ' установлена.', 'Version ' + job.version + ' is installed.');
      case 'failed': return tr('Установка не завершена. Проверьте состояние сервисов на сервере.',
        'Installation did not complete. Check the services on the server.');
      case 'rolled_back': return tr('Не удалось установить обновление. Восстановлена предыдущая версия.',
        'The update failed. The previous version has been restored.');
      case 'manual': return tr('Для этой конфигурации Docker Compose требуется ручная установка. Следуйте инструкции к выпуску.',
        'This Docker Compose configuration requires a manual update. Follow the release instructions.');
    }
  }

  // This request survives the web container restart and session expiry.
  async function readProgress(id) {
    if (!validID(id)) throw new Error('Invalid job ID');
    const response = await fetch('/update-progress/' + id, {
      credentials:'omit', cache:'no-store', redirect:'error', signal:AbortSignal.timeout(3500)
    });
    if (response.status === 404) return null;
    if (!response.ok) throw new Error('Progress unavailable');
    const job = await response.json();
    if (!validJob(job) || job.id !== id) throw new Error('Invalid progress');
    return job;
  }

  function create(ctx) {
    const {api,toast,reportError,when} = ctx;
    const notice = $('#update-notice'), dialog = $('#update-dialog'), panel = $('sakuga-dialog', dialog);
    const title = $('#update-title'), versions = $('#update-versions'), phase = $('#update-phase');
    const bar = $('#update-progress'), release = $('#update-release'), install = $('#update-install');
    const cancel = $('#update-cancel'), finish = $('#update-finish');
    const sidebar = $('.sidebar .project-actions'), mobile = sidebar.cloneNode(true);
    const actions = [sidebar,mobile];
    let pendingStar = null;
    let admin = false, status, busy = '', request = 0;
    let offer, job, opener, watching = '', reconnecting = false, missingSince;
    let nextPoll, elapsedTimer, startedAt, reloadTimer;

    function sync() {
      const available = !watching && status?.available && !status.error && validTag(status.latest);
      for (const root of actions) {
        const button = $('[data-action="check-updates"]',root);
        button.hidden = !admin;
        button.disabled = !!busy && busy !== 'load';
        button.toggleAttribute('data-available', !!available);
        button.title = available ? tr('Доступна версия ','Version available · ') + status.latest : '';
        if (available) button.setAttribute('aria-description', button.title);
        else button.removeAttribute('aria-description');
        $('span',button).textContent = watching ? tr('Ход обновления','Update progress')
          : busy === 'check' ? tr('Проверяем…','Checking…') : tr('Проверка обновления','Check for updates');
      }
      $('.mobile-nav [data-nav="settings"]').toggleAttribute('data-available', !!available);
      const auto = $('#updates-auto');
      if (!auto) return;
      const current = $('#updates-version');
      current.hidden = !validTag(status?.current);
      $('strong',current).textContent = current.hidden ? '' : status.current;
      auto.disabled = (!!busy && busy !== 'load') || typeof status?.automatic !== 'boolean' || !!watching;
      if (busy !== 'save') auto.checked = !!status?.automatic;
      const hint = $('#updates-checked');
      hint.textContent = job?.phase === 'done' ? phaseText(job)
        : !status ? (busy === 'load' ? tr('Загружаем…','Loading…') : error('unavailable'))
        : status.error ? error(status.error)
        : available ? tr('Доступна версия ','Version available · ') + status.latest
        : status.checkedAt ? tr('Последняя проверка · ','Last checked · ') + when(status.checkedAt) : '';
    }

    function settings() {
      const root = $('#settings-updates');
      if (admin) {
        root.innerHTML = `<div class="detail-row" id="updates-version" hidden><span>${tr('Версия панели','Panel version')}</span><strong></strong></div>
          <sakuga-checkbox class="checkbox-label" id="updates-auto" aria-describedby="updates-help">
            <span>${tr('Автоматически проверять обновления','Automatically check for updates')}</span>
          </sakuga-checkbox>
          <p id="updates-help">${tr('Проверять GitHub раз в сутки. Установка только после подтверждения.','Check GitHub daily. Installation requires confirmation.')}</p>
          <p id="updates-checked" role="status"></p>`;
        AWGFields.bind(root);
        $('#updates-auto').addEventListener('change', event => refresh('save',event.target.checked));
      }
      root.append(mobile);
      sync();
    }

    function dismissNotice() {
      // The exit animation alone would briefly overlap the next notification.
      notice.hide();
      notice.hidden = true;
    }

    function open(animate=true) {
      if (dialog.open) return;
      dismissNotice();
      dialog.showModal();
      AWGMotion.updateDialog(true);
      panel.open(animate);
      title.focus({preventScroll:true});
    }

    function close() {
      panel.close();
      dialog.close();
      AWGMotion.updateDialog(false);
      offer = null;
      if (admin) opener?.focus({preventScroll:true});
      opener = null;
      if (!watching) job = null;
    }

    function link(tag) {
      release.hidden = !validTag(tag);
      if (release.hidden) release.removeAttribute('href');
      else release.href = $('.github-star',sidebar).href + '/releases/tag/' + tag;
      release.textContent = tr('Описание выпуска на GitHub ↗','Release notes on GitHub ↗');
    }

    function showOffer(data) {
      offer = data;
      title.textContent = tr('Доступно обновление','Update available');
      versions.textContent = data.current + ' → ' + data.latest;
      versions.hidden = false;
      bar.hidden = finish.hidden = true;
      cancel.hidden = false;
      cancel.disabled = false;
      cancel.textContent = data.canInstall ? tr('Позже','Later') : tr('Закрыть','Close');
      install.hidden = !data.canInstall;
      install.disabled = false;
      install.textContent = tr('Установить','Install');
      phase.textContent = data.canInstall
        ? tr('При установке сервисы перезапустятся. VPN и панель могут быть ненадолго недоступны.',
             'Installation restarts services. The VPN and panel may be briefly unavailable.')
        : error(data.error || 'manual');
      link(data.latest);
      open();
    }

    function showElapsed() {
      const seconds = Math.floor((performance.now() - startedAt) / 1000);
      versions.textContent = tr('Прошло ' + seconds + ' с', 'Elapsed ' + seconds + ' s');
    }

    function showProgress() {
      const done = job && terminal(job.phase), success = job?.phase === 'done';
      title.textContent = !done ? tr('Обновление панели','Updating the panel')
        : success ? tr('Обновление завершено','Update complete')
        : job.phase === 'manual' ? tr('Ручное обновление','Manual update') : tr('Обновление не установлено','Update not installed');
      versions.hidden = !!done;
      if (!done) showElapsed();
      install.hidden = true;
      cancel.hidden = !!done;
      cancel.disabled = false;
      cancel.textContent = tr('Скрыть','Hide');
      finish.hidden = !done;
      finish.textContent = tr('Обновить страницу','Reload page');
      link(job?.phase === 'manual' ? job.version : '');
      bar.hidden = !job || !!done && !success;
      bar.setAttribute('label',tr('Ход обновления','Update progress'));
      if (!bar.hidden) bar.set(success ? 1 : Math.min(job.percent,99) / 100, true);
      const message = reconnecting ? tr('Нет связи с сервером. Пробуем подключиться снова…','Connection lost. Reconnecting…')
        : success ? phaseText(job) + tr(' Обновляем страницу…',' Reloading the page…')
        : job ? phaseText(job) : tr('Запрашиваем ход обновления…','Retrieving update progress…');
      if (phase.textContent !== message) phase.textContent = message;
      if (done && dialog.open) finish.focus({preventScroll:true});
    }

    function stopWatching() {
      watching = '';
      clearInterval(elapsedTimer);
      versions.hidden = true;
      try { sessionStorage.removeItem(jobKey); } catch {}
      sync();
    }

    // Only interrupt a pending delay. Never overlap two reads of the same job.
    function resumePoll() {
      if (!watching || nextPoll == null || document.hidden) return;
      clearTimeout(nextPoll);
      poll(watching);
    }

    function reloadPanel() {
      clearTimeout(reloadTimer);
      reloadTimer=undefined;
      if (!ctx.reload) return location.reload();
      if (dialog.open) close();
      ctx.reload();
    }

    async function poll(id) {
      nextPoll = null;
      let next;
      try {
        next = await readProgress(id);
      } catch {
        // A timeout or a gateway error says nothing about whether the job exists.
      }
      if (id !== watching) return;
      // Allow the full Compose restart window even after restoring only an ID.
      // Extra polls on focus or reconnection must not shorten that window.
      const now = performance.now();
      if (next === null) missingSince ??= now;
      else missingSince = undefined;
      if (missingSince !== undefined && now - missingSince >= 240000) {
        job = null;
        stopWatching();
        if (dialog.open) {
          title.textContent = tr('Статус недоступен','Status unavailable');
          phase.textContent = tr('Обновите страницу и проверьте версию панели.',
            'Reload the page and check the panel version.');
          cancel.hidden = bar.hidden = true;
          finish.hidden = false;
          finish.focus();
        }
        return;
      }
      reconnecting = !next || (!!job && next.version !== job.version);
      if (!reconnecting) job = next;
      if (!reconnecting && terminal(job.phase)) {
        if (job.phase === 'done') {
          status = {...status,current:job.version,latest:job.version,available:false,error:'',job};
          // Leave time for the 100% effect, even when the previous session expired.
          reloadTimer = setTimeout(reloadPanel, 1800);
        }
        stopWatching();
        showProgress();
        if (!dialog.open) open(false);
        return;
      }
      // web and edge both restart. Keep the retry interval short and bounded.
      nextPoll = setTimeout(() => poll(id), reconnecting ? 2000 : 1200);
      showProgress();
    }

    function follow(id,initial) {
      if (watching || !validID(id)) return;
      watching = id;
      missingSince = undefined;
      reconnecting = false;
      startedAt = performance.now();
      elapsedTimer = setInterval(showElapsed, 1000);
      offer = null;
      job = initial;
      try { sessionStorage.setItem(jobKey,id); } catch {}
      poll(id);
      bar.reset();
      showProgress();
      sync();
      open(false);
    }

    async function refresh(mode='load', automatic) {
      if (!admin || busy && busy !== 'load') return;
      if (watching) {
        if (mode === 'check') open(false);
        return;
      }
      if (offer || job?.phase === 'done' || (mode === 'load' && (busy || (status && document.hidden)))) return;
      const token = ++request;
      busy = mode;
      if (mode !== 'load') dismissNotice();
      if (mode === 'check' && opener && window.SakugaFX && !window.SakugaFX.calm) {
        const fx = window.SakugaFX, start = fx.at(opener, .9, .1);
        fx.smearTrail(start.x, start.y, 8, 4, {dir:-1,travel:start.w*.8,tail:start.w*.36,life:.38});
      }
      sync();
      try {
        const next = mode === 'check' ? await api('/updates/check','POST',{},AbortSignal.timeout(30000))
          : mode === 'save' ? await api('/updates','PUT',{automatic},AbortSignal.timeout(10000))
          : await api('/updates','GET',undefined,AbortSignal.timeout(10000));
        if (token !== request) return;
        if (typeof next?.automatic !== 'boolean') throw new Error(error('unavailable'));
        status = next;
        if (validJob(next.job) && !terminal(next.job.phase)) {
          follow(next.job.id,next.job);
        } else if (mode === 'save') {
          if (next.automatic !== automatic) throw new Error(error('unavailable'));
          toast(tr('Настройка сохранена','Setting saved'));
        } else if (mode === 'check') {
          if (next.error && next.error !== 'manual') throw new Error(error(next.error));
          if (!validTag(next.latest) || !validTag(next.current) || typeof next.available !== 'boolean') throw new Error(error('invalid'));
          if (next.available) showOffer({...next,canInstall:next.canInstall === true && !next.error});
          else {
            // Both the sidebar and the mobile settings card end with the stars.
            const target = sidebar.offsetWidth ? sidebar : mobile;
            target.append(notice);
            notice.hidden = false;
            notice.show(tr('Установлена актуальная версия ','You’re up to date · ') + next.current);
            notice.scrollIntoView?.({block:'nearest',inline:'nearest',behavior:'instant'});
          }
        }
      } catch (e) {
        if (token !== request || mode === 'load') return;
        reportError(e.name === 'TimeoutError' ? new Error(error('retry')) : e);
      } finally {
        if (token === request) {
          busy = '';
          sync();
          if (!dialog.open && document.activeElement === document.body) {
            if (mode === 'check') opener?.focus({preventScroll:true});
            if (mode === 'save') $('#updates-auto')?.focus({preventScroll:true});
          }
        }
      }
    }

    async function confirmInstall() {
      if (!admin || !offer?.canInstall || busy || !dialog.open) return;
      const token = ++request, version = offer.latest;
      busy = 'install';
      cancel.disabled = install.disabled = true;
      phase.textContent = tr('Запускаем установку…','Starting installation…');
      sync();
      try {
        const next = await api('/updates/install','POST',{version},AbortSignal.timeout(30000));
        if (token !== request) return;
        if (!validJob(next) || next.version !== version) throw new Error(error('invalid'));
        follow(next.id,next);
      } catch (e) {
        if (token !== request) return;
        showOffer({...offer,canInstall:false,error:e.code});
        phase.textContent = e.name === 'TimeoutError' ? error('retry') : e.message;
        cancel.focus();
      } finally {
        if (token === request) { busy = ''; sync(); }
      }
    }

    function localize() {
      notice.shadowRoot.querySelector('button').setAttribute('aria-label',tr('Закрыть уведомление','Dismiss notification'));
      for (const root of actions) {
        const github = $('.github-star',root);
        github.setAttribute('aria-label',tr('Открыть awg-webui на GitHub в новой вкладке','Open awg-webui on GitHub in a new tab'));
      }
      if (job || watching) showProgress();
      else if (offer && busy !== 'install') showOffer(offer);
      sync();
    }

    for (const root of actions) {
      $('[data-action="check-updates"]',root).addEventListener('click',event=>{
        opener = event.currentTarget;
        refresh('check');
      });
      const github = $('.github-star',root);
      github.addEventListener('click',event=>{
        // Leave browser shortcuts and reduced-motion navigation native.
        if (event.defaultPrevented || event.button > 0 || event.ctrlKey || event.metaKey ||
            event.shiftKey || event.altKey || !window.SakugaFX || window.SakugaFX.calm) return;
        event.preventDefault();
        if (pendingStar) return;
        // A shallow copy keeps href, target and rel without replaying this handler.
        const link = github.cloneNode(false);
        pendingStar = link;
        $('sakuga-star-rating',github).play(()=>{
          if (pendingStar !== link) return;
          pendingStar = null;
          if (github.isConnected && !document.hidden) link.click();
        });
      });
    }
    cancel.addEventListener('click', close);
    install.addEventListener('click',confirmInstall);
    finish.addEventListener('click', reloadPanel);
    window.addEventListener('online', resumePoll);
    window.addEventListener('focus', resumePoll);
    window.addEventListener('pageshow', resumePoll);
    document.addEventListener('visibilitychange', resumePoll);
    dialog.addEventListener('cancel',e=>{
      e.preventDefault();
      if (busy !== 'install') close();
    });
    localize();
    try {
      const saved = sessionStorage.getItem(jobKey);
      if (validID(saved)) follow(saved);
    } catch {}
    return {
      get installing(){return !!watching || busy==='install' || reloadTimer!=null;},
      start(isAdmin) {
        admin = isAdmin;
        sync();
        refresh();
      },
      stop() {
        request++;
        pendingStar = null;
        admin = false;
        opener = null;
        status = null;
        busy = '';
        dismissNotice();
        if (offer) close();
        sync();
      },
      settings,localize,refresh,dismissNotice
    };
  }
  window.AWGUpdates = {create,error};
})();
