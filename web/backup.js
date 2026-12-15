/* Keep the archive as a File. Only the server reads its contents. */
(() => {
  'use strict';
  const maxBytes = 112 * 1024 * 1024;
  const tar = 'application/x-tar';
  const invalid = 'Сервер вернул некорректный ответ.';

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
        typeof data.warpNeedsConsent !== 'boolean') throw new Error(invalid);
    const date = AWGClock.format(created, {dateStyle:'short',timeStyle:'short'});
    return `<dl class="backup-info">
      <div><dt>Сервер в архиве</dt><dd>${esc(data.host)}</dd></div>
      ${Number.isInteger(data.port) && data.port > 0 ? `<div><dt>UDP-порт VPN</dt><dd>${data.port}</dd></div>` : ''}
      <div><dt>Дата создания</dt><dd>${esc(date)} · ${esc(AWGClock.label())}</dd></div>
      <div><dt>Клиентов</dt><dd>${data.clients}</dd></div>
      <div><dt>Учётных записей</dt><dd>${data.accounts}</dd></div>
      <div><dt>WARP</dt><dd>${data.warpEnabled ? 'Включится автоматически' : 'Выключен'}</dd></div>
    </dl>`;
  }

  function render({view, head, icon, esc, showModal, toast, reportError, signal, expire, onRestored}) {
    view.innerHTML = head('УПРАВЛЕНИЕ СЕРВЕРОМ','Резервные копии','Скачайте настройки сервера или восстановите их из архива AWG.') + `
      <awg-backup>
        <section class="card panel backup-export">
          <div class="panel-head"><div><h2>Создать копию</h2><p>Настройки и данные на момент скачивания</p></div>${icon('download')}</div>
          <ul class="backup-contents">
            <li>${icon('settings')}Настройки AmneziaWG и статус включения WARP</li>
            <li>${icon('users')}Профили и ключи VPN-клиентов</li>
            <li>${icon('shield')}Списки блокировки и маршруты DNS</li>
            <li>${icon('lock')}Учётные записи панели и хеши паролей</li>
          </ul>
          <p>В копию не входят история трафика, сертификаты TLS, регистрация WARP и файл .env.</p>
          <div class="notice backup-warning"><strong>Архив не зашифрован.</strong> В нём есть закрытые ключи. Храните файл в защищённом месте и не передавайте посторонним.</div>
          <button type="button" class="button" id="backup-export">${icon('download')}<span>Скачать архив .tar</span></button>
        </section>
        <section class="card panel backup-import">
          <div class="panel-head"><div><h2>Восстановить из копии</h2><p>Выберите доверенный архив .tar до 112 МиБ. Сервер проверит его перед восстановлением.</p></div></div>
          <div class="backup-inputs">
            <div class="field source-file">
              <sakuga-dropzone id="backup-file" label="Выберите архив" accept=".tar,application/x-tar"></sakuga-dropzone>
            </div>
            <div class="backup-options">
              <div>
                <sakuga-checkbox class="checkbox-label" id="restore-host" aria-describedby="restore-host-help">Восстановить DNS имя сервера</sakuga-checkbox>
                <p id="restore-host-help">Использовать имя из архива в профилях подключения клиентов.</p>
              </div>
              <div>
                <sakuga-checkbox class="checkbox-label" id="restore-accounts" aria-describedby="restore-accounts-help">Заменить учётные записи веб-панели</sakuga-checkbox>
                <p id="restore-accounts-help">После замены потребуется войти с логином и паролем из копии.</p>
              </div>
            </div>
          </div>
          <p id="backup-status" role="status"></p>
          <p id="backup-error" class="form-error" role="alert"></p>
          <div id="backup-summary" hidden></div>
          <div class="backup-actions">
            <p>Текущие настройки VPN, клиенты и DNS будут заменены.</p>
            <button type="button" class="button secondary" id="backup-restore" aria-haspopup="dialog" disabled>Восстановить…</button>
          </div>
        </section>
      </awg-backup>`;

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
    let checking, selected, confirmation, exporting;

    function checkSession(status) {
      if (status !== 401) return;
      expire();
      throw new DOMException('Сессия завершена', 'AbortError');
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
        throw new Error('Нет связи с сервером');
      }
      requestSignal.throwIfAborted();
      checkSession(response.status);
      if (!response.ok) {
        const data = await response.json().catch(() => null);
        requestSignal.throwIfAborted();
        throw new Error(typeof data?.error === 'string' ? data.error : `Ошибка сервера (${response.status})`);
      }
      const result = await (archive ? response.blob() : response.json()).catch(() => null);
      requestSignal.throwIfAborted();
      if (!result || (archive && (!result.size || result.type.split(';')[0] !== tar))) throw new Error(invalid);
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
            if (fraction < 1) update(fraction * .8, `Загрузка архива · ${Math.floor(fraction * 100)}%`);
          };
          xhr.upload.onload = () => update(.8,'Сервер проверяет архив и применяет настройки…');
          xhr.onload = resolve;
          xhr.onabort = () => reject(new DOMException('Запрос прерван','AbortError'));
          xhr.onerror = xhr.ontimeout = () => reject(new Error('Связь прервана. Проверьте состояние сервера перед повторной попыткой.'));
          xhr.send(file);
        });
      } finally {
        signal.removeEventListener('abort', abort);
      }
      signal.throwIfAborted();
      checkSession(xhr.status);
      const data = xhr.response;
      if (xhr.status !== 200) throw new Error(typeof data?.error === 'string' ? data.error : `Ошибка сервера (${xhr.status})`);
      if (data?.ok !== true || typeof data.accountsReplaced !== 'boolean') throw new Error(invalid);
      return data;
    }

    save.addEventListener('click', async () => {
      save.disabled = restore.disabled = true;
      save.querySelector('span').textContent = 'Готовим архив…';
      try {
        exporting = post('export', undefined, active);
        const blob = await exporting;
        if (!active.aborted) download(blob);
      } catch (e) {
        if (!active.aborted) reportError(e);
      } finally {
        exporting = null;
        save.disabled = !!checking;
        restore.disabled = !selected;
        save.querySelector('span').textContent = 'Скачать архив .tar';
      }
    });

    function clear() {
      checking?.abort();
      checking = selected = null;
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

    async function inspect(file) {
      const current = checking = new AbortController();
      const checkSignal = AbortSignal.any([active, current.signal]);
      save.disabled = true;
      reset.textContent = 'Отменить проверку';
      try {
        if (exporting) {
          status.textContent = 'Ждём завершения экспорта…';
          await exporting.catch(() => {});
          if (checkSignal.aborted) return;
        }
        status.textContent = 'Проверяем архив…';
        const data = await post('inspect', file, checkSignal);
        if (checkSignal.aborted) return;
        const details = summary(data, esc);
        selected = {file, details, acceptWarp:data.warpNeedsConsent};
        preview.innerHTML = details;
        preview.hidden = restore.disabled = false;
        status.textContent = 'Архив проверен';
        reset.textContent = 'Убрать файл';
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
        error.textContent = !file || !/\.tar$/i.test(file.name) ? 'Выберите один архив .tar.' :
          !file.size ? 'Файл пуст.' : 'Размер архива превышает 112 МиБ.';
        return;
      }
      error.textContent = '';
      drop.setAttribute('data-selected', '');
      zone.setAttribute('aria-label', `Выбран файл ${file.name}. Выбрать другой архив`);
      inspect(file);
    }
    shadow.querySelector('.demo-pill').remove();
    shadow.querySelector('.fname').textContent = shadow.querySelector('.impact-doc span').textContent = '';
    shadow.querySelector('.sub').textContent = 'или перетащите его сюда';
    for (const part of ['lbl','sub','fname','reset','impact-doc','uploaded','idle-copy','chk']) {
      shadow.querySelector('.' + part).part.add(part);
    }
    input.tabIndex = -1;
    input.setAttribute('aria-hidden','true');
    input.addEventListener('change', event => { if (input.files.length) choose(event, input.files); }, true);
    zone.addEventListener('drop', event => choose(event, event.dataTransfer?.files), true);
    reset.textContent = 'Убрать файл';
    reset.addEventListener('keydown', event => {
      if (event.key === 'Enter' || event.key === ' ') event.stopPropagation();
    });
    reset.addEventListener('click', () => { clear(); zone.focus(); });

    async function confirmRestore(form, backup, replaceHost, replaceAccounts) {
      if (selected !== backup || active.aborted) throw new Error('Проверьте выбранный архив ещё раз.');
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
      title.textContent = 'Восстановление';
      update(0,'Загрузка архива · 0%');
      dialog.scrollTop = 0;
      try {
        const result = await applyArchive(backup.file, replaceHost, replaceAccounts, backup.acceptWarp, update);
        if (signal.aborted) return false;
        if (root.isConnected) { clear(); drop.reset(); }
        title.textContent = 'Восстановление завершено';
        update(1, result.accountsReplaced ? 'Готово. Войдите в панель заново.' : 'Готово. Настройки восстановлены.');
        // The shared dialog handler re-enables its submit in finally. Convert
        // it to a close button so neither a second click nor Enter can resubmit.
        submit.setAttribute('type','button');
        submit.classList.remove('danger');
        submit.dataset.action = 'close-modal';
        submit.id = 'backup-done';
        submit.textContent = 'Готово';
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
          } else if (!signal.aborted) toast('Настройки восстановлены');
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
      showModal('Восстановить из архива?',
        'Настройки VPN, клиенты, ключи, данные DNS и настройки WARP будут заменены. Подключения могут прерваться.',
        `<div id="backup-confirmation">
          <div id="backup-review">
            <strong>${esc(backup.file.name)}</strong>
            ${backup.details}
            <p>${replaceHost ? 'Для подключения клиентов будет использоваться имя сервера из копии.' : 'Текущее имя сервера для подключения клиентов сохранится.'}</p>
            <p>${replaceAccounts ? 'Учётные записи панели будут заменены. Для повторного входа понадобятся логин и пароль из копии.' : 'Текущие учётные записи панели сохранятся.'}</p>
            ${backup.acceptWarp ? '<p class="backup-warning">При восстановлении включится WARP. Будут зарегистрированы два устройства. Нажимая «Восстановить и включить WARP», вы принимаете <a href="https://www.cloudflare.com/application/terms/" target="_blank" rel="noopener noreferrer">условия Cloudflare</a>.</p>' : ''}
            <p>После подтверждения отменить восстановление нельзя.</p>
          </div>
          <sakuga-progress id="backup-progress" label="Ход восстановления" done-label="100%" hidden></sakuga-progress>
          <p id="backup-phase" role="status" aria-atomic="true"></p>
        </div>`, form => confirmRestore(form, backup, replaceHost, replaceAccounts), backup.acceptWarp?'Восстановить и включить WARP':'Восстановить', true);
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

    root.dispose = () => {
      page.abort();
      checking?.abort();
      selected = null;
      if (confirmation?.isConnected) confirmation.closest('dialog')?.close();
      // The vendor clock retains its back canvases, so detach this one.
      const canvas = shadow.querySelector('canvas.back');
      canvas.remove();
      canvas.width = canvas.height = 0;
    };
  }
  window.AWGBackup = {render};
})();
