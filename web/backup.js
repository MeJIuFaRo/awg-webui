/* Keep the archive as a File. Only the server reads its contents. */
(() => {
  'use strict';
  const tr = window.AWGI18n?.tr ?? (ru => ru);
  const maxBytes = 112 * 1024 * 1024;
  const tar = 'application/x-tar';
  const invalid = () => tr('Сервер вернул некорректный ответ.','The server returned an invalid response.');

  function serverError(data, status) {
    return typeof data?.error === 'string'
      ? window.AWGI18n?.error(data.error) ?? data.error
      : tr(`Ошибка сервера (${status})`,`Server error (${status})`);
  }

  customElements.define('awg-backup', class extends HTMLElement {
    disconnectedCallback() { this.dispose?.(); }
  });

  function download(blob) {
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = 'awg-backup-' + new Date().toISOString().slice(0,19).replaceAll(':','-') + 'Z.tar';
    document.body.append(link);
    try { link.click(); }
    finally {
      link.remove();
      // Allow the browser to start the download before releasing the Blob.
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    }
  }

  function summary(data, esc) {
    const created = new Date(data?.created);
    if (typeof data?.host !== 'string' || typeof data.created !== 'string' || isNaN(created.getTime()) ||
        ![data.clients,data.accounts].every(n => Number.isSafeInteger(n) && n >= 0) ||
        typeof data.warpNeedsConsent !== 'boolean') throw new Error(invalid());
    const date = AWGClock.format(created, {dateStyle:'short',timeStyle:'short'});
    return `<dl class="backup-info">
      <div><dt>${tr('Сервер в архиве','Server in archive')}</dt><dd>${esc(data.host)}</dd></div>
      ${Number.isInteger(data.port) && data.port > 0 ? `<div><dt>${tr('UDP-порт VPN','VPN UDP port')}</dt><dd>${data.port}</dd></div>` : ''}
      <div><dt>${tr('Дата создания','Created')}</dt><dd>${esc(date)} · ${esc(AWGClock.label())}</dd></div>
      <div><dt>${tr('Клиентов','Clients')}</dt><dd>${data.clients}</dd></div>
      <div><dt>${tr('Учётных записей','Accounts')}</dt><dd>${data.accounts}</dd></div>
      <div><dt>WARP</dt><dd>${data.warpEnabled ? tr('Включится автоматически','Enables automatically') : tr('Выключен','Off')}</dd></div>
    </dl>`;
  }

  function render({view, head, icon, esc, showModal, toast, reportError, signal, expire, unauthorized, onRestored}) {
    const exportLabel = tr('Скачать архив .tar','Download .tar archive');
    const markup = head(tr('УПРАВЛЕНИЕ СЕРВЕРОМ','SERVER MANAGEMENT'), tr('Резервные копии','Backups'),
      tr('Скачайте настройки сервера или восстановите их из архива AWG.','Download your server settings or restore them from an AWG archive.')) + `
      <awg-backup>
        <section class="card panel backup-export">
          <div class="panel-head"><div><h2>${tr('Создать копию','Create backup')}</h2><p>${tr('Настройки и данные на момент скачивания','Settings and data at the time of download')}</p></div>${icon('download')}</div>
          <ul class="backup-contents">
            <li>${icon('settings')}${tr('Настройки AmneziaWG и статус включения WARP','AmneziaWG settings and whether WARP is enabled')}</li>
            <li>${icon('users')}${tr('Профили и ключи VPN-клиентов','VPN client profiles and keys')}</li>
            <li>${icon('shield')}${tr('Списки блокировки и маршруты DNS','DNS blocklists and routes')}</li>
            <li>${icon('lock')}${tr('Учётные записи панели и хеши паролей','Panel accounts and password hashes')}</li>
          </ul>
          <p>${tr('В копию не входят история трафика, сертификаты TLS, регистрация WARP и файл .env.','The backup excludes traffic history, TLS certificates, WARP registration, and the .env file.')}</p>
          <div class="notice backup-warning"><strong>${tr('Архив не зашифрован.','The archive is unencrypted.')}</strong> ${tr('В нём есть закрытые ключи. Храните файл в защищённом месте и не передавайте посторонним.','It contains private keys. Store it securely and share it only with authorized people.')}</div>
          <button type="button" class="button" id="backup-export">${icon('download')}<span>${exportLabel}</span></button>
        </section>
        <section class="card panel backup-import">
          <div class="panel-head"><div><h2>${tr('Восстановить из копии','Restore from backup')}</h2><p>${tr('Выберите доверенный архив .tar до 112 МиБ. Сервер проверит его перед восстановлением.','Choose a trusted .tar archive up to 112 MiB. The server will check it before restoring.')}</p></div></div>
          <div class="backup-inputs">
            <div class="field source-file">
              <sakuga-dropzone id="backup-file" label="${tr('Выберите архив','Choose an archive')}" accept=".tar,application/x-tar"></sakuga-dropzone>
            </div>
            <div class="backup-options">
              <div>
                <sakuga-checkbox class="checkbox-label" id="restore-host" aria-describedby="restore-host-help">${tr('Восстановить DNS имя сервера','Restore the server DNS name')}</sakuga-checkbox>
                <p id="restore-host-help">${tr('Использовать имя из архива в профилях подключения клиентов.','Use the name from the archive in client connection profiles.')}</p>
              </div>
              <div>
                <sakuga-checkbox class="checkbox-label" id="restore-accounts" aria-describedby="restore-accounts-help">${tr('Заменить учётные записи веб-панели','Replace web panel accounts')}</sakuga-checkbox>
                <p id="restore-accounts-help">${tr('После замены потребуется войти с логином и паролем из копии.','After replacement, sign in with the username and password from the backup.')}</p>
              </div>
            </div>
          </div>
          <p id="backup-status" role="status"></p>
          <p id="backup-error" class="form-error" role="alert"></p>
          <div id="backup-summary" hidden></div>
          <div class="backup-actions">
            <p>${tr('Текущие настройки VPN, клиенты и DNS будут заменены.','Current VPN settings, clients, and DNS settings will be replaced.')}</p>
            <button type="button" class="button secondary" id="backup-restore" aria-haspopup="dialog" disabled>${tr('Восстановить…','Restore…')}</button>
          </div>
        </section>
      </awg-backup>`;

    const saved = view.querySelector('awg-backup')?.takeSnapshot?.();
    view.innerHTML = markup;
    const root = view.querySelector('awg-backup');
    AWGFields.bind(root);
    const find = id => root.querySelector('#' + id);
    const save = find('backup-export'), restore = find('backup-restore');
    const host = find('restore-host'), accounts = find('restore-accounts');
    const preview = find('backup-summary'), status = find('backup-status'), error = find('backup-error');
    const drop = find('backup-file'), shadow = drop.shadowRoot;
    const zone = shadow.querySelector('.zone'), input = shadow.querySelector('input[type=file]');
    const reset = shadow.querySelector('.reset');
    const page = new AbortController();
    const active = AbortSignal.any([signal, page.signal]);
    let checking, selected, confirmation, exporting, chosenFile;

    function checkSession(status, build) {
      if (status !== 401) return;
      unauthorized(build);
      throw new DOMException(tr('Сессия завершена','Session expired'), 'AbortError');
    }

    async function post(action, file, requestSignal) {
      const archive = action === 'export';
      let response;
      try {
        response = await fetch('/api/v1/backup/' + action, {
          method:'POST', mode:'same-origin', credentials:'same-origin', redirect:'error', cache:'no-store',
          signal:requestSignal, body:file,
          headers:{'X-AWG':'1', Accept:archive ? tar : 'application/json',
            ...(file && {'Content-Type':tar})}
        });
      } catch {
        requestSignal.throwIfAborted();
        throw new Error(tr('Нет связи с сервером','Could not reach the server'));
      }
      requestSignal.throwIfAborted();
      checkSession(response.status, response.headers?.get('X-AWG-UI-Build'));
      if (!response.ok) {
        const data = await response.json().catch(() => null);
        requestSignal.throwIfAborted();
        throw new Error(serverError(data, response.status));
      }
      const result = await (archive ? response.blob() : response.json()).catch(() => null);
      requestSignal.throwIfAborted();
      if (!result || (archive && (!result.size || result.type.split(';')[0] !== tar))) throw new Error(invalid());
      return result;
    }

    // XHR reports bytes actually uploaded. The server exposes no intermediate
    // milestones, so hold at 80% until it confirms the complete restore.
    async function applyArchive(file, replaceHost, replaceAccounts, acceptWarp, update) {
      signal.throwIfAborted();
      const xhr = new XMLHttpRequest();
      xhr.open('POST','/api/v1/backup/restore');
      xhr.responseType = 'json';
      xhr.setRequestHeader('X-AWG','1');
      xhr.setRequestHeader('Cache-Control','no-store');
      xhr.setRequestHeader('Content-Type',tar);
      xhr.setRequestHeader('Accept','application/json');
      xhr.setRequestHeader('X-Restore-Host',String(replaceHost));
      xhr.setRequestHeader('X-Restore-Accounts',String(replaceAccounts));
      if (acceptWarp) xhr.setRequestHeader('X-Accept-Warp','true');
      const abort = () => xhr.abort();
      signal.addEventListener('abort', abort, {once:true});
      try {
        await new Promise((resolve, reject) => {
          xhr.upload.onprogress = event => {
            const fraction = Math.min(1, event.loaded / (event.total || file.size));
            if (fraction < 1) {
              const percent = Math.floor(fraction * 100);
              update(fraction * .8, tr(`Загрузка архива · ${percent}%`,`Uploading archive · ${percent}%`));
            }
          };
          xhr.upload.onload = () => update(.8,tr('Сервер проверяет архив и применяет настройки…','The server is checking the archive and applying settings…'));
          xhr.onload = resolve;
          xhr.onabort = () => reject(new DOMException(tr('Запрос прерван','Request interrupted'),'AbortError'));
          xhr.onerror = xhr.ontimeout = () => reject(new Error(tr('Связь прервана. Проверьте состояние сервера перед повторной попыткой.',
            'The connection was interrupted. Check the server status before trying again.')));
          xhr.send(file);
        });
      } finally {
        signal.removeEventListener('abort', abort);
      }
      signal.throwIfAborted();
      checkSession(xhr.status, xhr.getResponseHeader('X-AWG-UI-Build'));
      const data = xhr.response;
      if (xhr.status !== 200) throw new Error(serverError(data, xhr.status));
      if (data?.ok !== true || typeof data.accountsReplaced !== 'boolean') throw new Error(invalid());
      return data;
    }

    async function watchExport(task) {
      exporting = task;
      save.disabled = restore.disabled = true;
      save.querySelector('span').textContent = tr('Готовим архив…','Preparing archive…');
      try {
        const blob = await task.result;
        if (exporting === task && !active.aborted) download(blob);
      } catch (e) {
        if (exporting === task && !active.aborted) reportError(e);
      } finally {
        if (exporting === task) {
          exporting = null;
          save.disabled = !!checking;
          restore.disabled = !selected;
          save.querySelector('span').textContent = exportLabel;
        }
      }
    }

    save.addEventListener('click', () => {
      if (exporting || checking || active.aborted) return;
      const request = new AbortController();
      const result = post('export', undefined, AbortSignal.any([signal, request.signal]));
      watchExport({request, result});
    });

    function clear() {
      checking?.abort();
      checking = selected = chosenFile = null;
      restore.disabled = true;
      save.disabled = !!exporting;
      host.checked = accounts.checked = false;
      preview.hidden = true;
      preview.replaceChildren();
      status.textContent = error.textContent = '';
      drop.removeAttribute('data-selected');
      shadow.querySelector('.fname').textContent = shadow.querySelector('.impact-doc span').textContent = '';
      zone.setAttribute('aria-label', drop.getAttribute('label'));
    }

    function showFile(file) {
      chosenFile = file;
      drop.setAttribute('data-selected', '');
      zone.setAttribute('aria-label', tr(`Выбран файл ${file.name}. Выбрать другой архив`,`Selected file ${file.name}. Choose a different archive`));
    }

    function showSummary(file, data) {
      preview.innerHTML = summary(data, esc);
      selected = {file, data};
      preview.hidden = false;
      restore.disabled = !!exporting;
      status.textContent = tr('Архив проверен','Archive checked');
      reset.textContent = tr('Убрать файл','Remove file');
    }

    async function inspect(file) {
      const current = checking = new AbortController();
      const checkSignal = AbortSignal.any([active, current.signal]);
      save.disabled = true;
      reset.textContent = tr('Отменить проверку','Cancel check');
      try {
        if (exporting) {
          status.textContent = tr('Ждём завершения экспорта…','Waiting for the export to finish…');
          await exporting.result.catch(() => {});
          if (checkSignal.aborted) return;
        }
        status.textContent = tr('Проверяем архив…','Checking archive…');
        const data = await post('inspect', file, checkSignal);
        if (checkSignal.aborted) return;
        showSummary(file, data);
      } catch (e) {
        if (checkSignal.aborted || e.name === 'AbortError') return;
        clear();
        drop.reset();
        error.textContent = e.message;
      } finally {
        if (checking === current) {
          checking = null;
          save.disabled = false;
        }
      }
    }

    // Capture the File before the vendor clears its native input. Its own
    // change event contains only a name and a text drop triggers a demo.
    function choose(event, files) {
      if (selected || checking) clear();
      const file = files?.length === 1 && files[0];
      if (!file || !/\.tar$/i.test(file.name) || !file.size || file.size > maxBytes) {
        event.preventDefault();
        event.stopImmediatePropagation();
        input.value = '';
        drop.setHover(false);
        drop.reset();
        error.textContent = !file || !/\.tar$/i.test(file.name) ? tr('Выберите один архив .tar.','Choose one .tar archive.') :
          !file.size ? tr('Файл пуст.','The file is empty.') : tr('Размер архива превышает 112 МиБ.','The archive exceeds 112 MiB.');
        return;
      }
      error.textContent = '';
      showFile(file);
      inspect(file);
    }
    shadow.querySelector('.demo-pill').remove();
    shadow.querySelector('.fname').textContent = shadow.querySelector('.impact-doc span').textContent = '';
    shadow.querySelector('.sub').textContent = tr('или перетащите его сюда','or drag it here');
    for (const part of ['lbl','sub','fname','reset','impact-doc','uploaded','idle-copy','chk']) {
      shadow.querySelector('.' + part).part.add(part);
    }
    input.tabIndex = -1;
    input.setAttribute('aria-hidden','true');
    input.addEventListener('change', event => { if (input.files.length) choose(event, input.files); }, true);
    zone.addEventListener('drop', event => choose(event, event.dataTransfer?.files), true);
    reset.textContent = tr('Убрать файл','Remove file');
    reset.addEventListener('keydown', event => {
      if (event.key === 'Enter' || event.key === ' ') event.stopPropagation();
    });
    reset.addEventListener('click', () => { clear(); zone.focus(); });

    async function confirmRestore(form, backup, replaceHost, replaceAccounts) {
      if (selected !== backup || active.aborted) throw new Error(tr('Проверьте выбранный архив ещё раз.','Check the selected archive again.'));
      const dialog = form.closest('dialog');
      const close = dialog.querySelectorAll('[data-action="close-modal"]');
      const review = form.querySelector('#backup-review');
      const progress = form.querySelector('#backup-progress');
      const phase = form.querySelector('#backup-phase');
      const actions = form.querySelector('.form-actions');
      const submit = form.querySelector('[type=submit]');
      const title = dialog.querySelector('#modal-title');
      const initialTitle = title.textContent;
      const prevent = event => { if (form.isConnected) event.preventDefault(); };
      function update(fraction, message) {
        if (signal.aborted || !form.isConnected) return;
        progress.set(fraction, true);
        phase.textContent = message;
      }

      // The form already locks the submit button. Block Escape and both close
      // controls too: leaving the dialog cannot cancel an accepted restore.
      dialog.addEventListener('cancel', prevent);
      for (const button of close) button.disabled = true;
      actions.hidden = review.hidden = true;
      progress.hidden = false;
      title.textContent = tr('Восстановление','Restoring backup');
      update(0,tr('Загрузка архива · 0%','Uploading archive · 0%'));
      dialog.scrollTop = 0;
      try {
        const result = await applyArchive(backup.file, replaceHost, replaceAccounts, backup.data.warpNeedsConsent, update);
        if (signal.aborted) return false;
        if (root.isConnected) { clear(); drop.reset(); }
        title.textContent = tr('Восстановление завершено','Restore complete');
        update(1, result.accountsReplaced
          ? tr('Готово. Войдите в панель заново.','Done. Sign in to the panel again.')
          : tr('Готово. Настройки восстановлены.','Done. Settings restored.'));
        // The shared dialog handler re-enables its submit in finally. Convert
        // it to a close button so neither a second click nor Enter can resubmit.
        submit.setAttribute('type','button');
        submit.classList.remove('danger');
        submit.dataset.action = 'close-modal';
        submit.id = 'backup-done';
        submit.textContent = tr('Готово','Done');
        form.querySelector('[data-action="close-modal"][variant=secondary]').hidden = true;
        if (result.accountsReplaced) {
          // Show the confirmed 100% briefly before the login screen replaces
          // this dialog. The server has already invalidated the old session.
          if (form.isConnected && !document.hidden) await new Promise(resolve => SakugaFX.later(1000, resolve));
          if (!signal.aborted) expire();
        } else {
          // Don't keep the dialog locked while refreshing the status page.
          Promise.resolve().then(onRestored).catch(reportError);
          if (form.isConnected) {
            actions.hidden = submit.disabled = false;
            submit.focus();
          } else if (!signal.aborted) toast(tr('Настройки восстановлены','Settings restored'));
        }
        return false;
      } catch (e) {
        progress.reset();
        progress.hidden = true;
        review.hidden = actions.hidden = false;
        title.textContent = initialTitle;
        phase.textContent = '';
        throw e;
      } finally {
        dialog.removeEventListener('cancel', prevent);
        for (const button of close) button.disabled = false;
      }
    }

    restore.addEventListener('click', () => {
      if (!selected || active.aborted) return;
      const backup = selected, replaceHost = host.checked, replaceAccounts = accounts.checked;
      const acceptWarp = backup.data.warpNeedsConsent;
      const terms = `<a href="https://www.cloudflare.com/application/terms/" target="_blank" rel="noopener noreferrer">${tr('условия Cloudflare','Cloudflare terms')}</a>`;
      showModal(tr('Восстановить из архива?','Restore from archive?'),
        tr('Настройки VPN, клиенты, ключи, данные DNS и настройки WARP будут заменены. Подключения могут прерваться.',
          'VPN settings, clients, keys, DNS data, and WARP settings will be replaced. Connections may be interrupted.'),
        `<div id="backup-confirmation">
          <div id="backup-review">
            <strong>${esc(backup.file.name)}</strong>
            ${summary(backup.data, esc)}
            <p>${replaceHost
              ? tr('Для подключения клиентов будет использоваться имя сервера из копии.','Clients will connect using the server name from the backup.')
              : tr('Текущее имя сервера для подключения клиентов сохранится.','Clients will continue using the current server name.')}</p>
            <p>${replaceAccounts
              ? tr('Учётные записи панели будут заменены. Для повторного входа понадобятся логин и пароль из копии.','Panel accounts will be replaced. Sign in again with the username and password from the backup.')
              : tr('Текущие учётные записи панели сохранятся.','The panel will keep its current accounts.')}</p>
            ${acceptWarp ? `<p class="backup-warning">${tr(`При восстановлении включится WARP. Будут зарегистрированы два устройства. Нажимая «Восстановить и включить WARP», вы принимаете ${terms}.`,
              `Restoring will enable WARP and register two devices. By selecting Restore and enable WARP, you accept the ${terms}.`)}</p>` : ''}
            <p>${tr('После подтверждения отменить восстановление нельзя.','Once confirmed, the restore cannot be canceled.')}</p>
          </div>
          <sakuga-progress id="backup-progress" label="${tr('Ход восстановления','Restore progress')}" done-label="100%" hidden></sakuga-progress>
          <p id="backup-phase" role="status" aria-atomic="true"></p>
        </div>`, form => confirmRestore(form, backup, replaceHost, replaceAccounts),
        acceptWarp ? tr('Восстановить и включить WARP','Restore and enable WARP') : tr('Восстановить','Restore'), true);
      confirmation = document.getElementById('backup-confirmation');
      const panel = confirmation;
      const dialog = panel.closest('dialog');
      const canvases = [...dialog.querySelectorAll('sakuga-progress,sakuga-button')]
        .map(el => el.shadowRoot.querySelector('canvas.back')).filter(Boolean);
      dialog.addEventListener('close', () => {
        if (confirmation === panel) confirmation = null;
        for (const canvas of canvases) {
          canvas.remove();
          canvas.width = canvas.height = 0;
        }
      }, {once:true});
    });

    root.takeSnapshot = () => {
      // The next render takes ownership of the same request and its result.
      const snapshot = {file:chosenFile, data:selected?.data, host:host.checked, accounts:accounts.checked, exporting};
      exporting = null;
      return snapshot;
    };
    root.dispose = () => {
      page.abort();
      checking?.abort();
      exporting?.request.abort();
      exporting = null;
      selected = chosenFile = null;
      if (confirmation?.isConnected) confirmation.closest('dialog')?.close();
      // The vendor clock retains its back canvases, so detach this one.
      const canvas = shadow.querySelector('canvas.back');
      canvas.remove();
      canvas.width = canvas.height = 0;
    };
    if (saved) {
      if (saved.exporting) watchExport(saved.exporting);
      host.checked = saved.host;
      accounts.checked = saved.accounts;
      if (saved.file) {
        showFile(saved.file);
        // Restore the completed dropzone without replaying its drop animation.
        drop.file = saved.file.name;
        shadow.querySelector('.fname').textContent = saved.file.name;
        zone.classList.add('done');
        drop.ok.x = drop.ok.to = 1;
        if (saved.data) showSummary(saved.file, saved.data);
        else inspect(saved.file);
      }
    }
  }
  window.AWGBackup = {render};
})();
