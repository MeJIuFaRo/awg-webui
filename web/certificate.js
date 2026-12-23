/* External TLS certificate. The live certificate and its expiry still come from /status. */
(() => {
  'use strict';
  const {tr} = window.AWGI18n;
  const path = '/settings/certificate';

  // Never display arbitrary server text for a request containing a private key.
  function error(code) {
    switch (code) {
      case 'invalid_certificate': return tr('Выберите сертификат в формате PEM.','Choose a PEM certificate.');
      case 'invalid_key': return tr('Нужен закрытый ключ в формате PEM без пароля.','Use an unencrypted PEM private key.');
      case 'key_mismatch': return tr('Закрытый ключ не соответствует сертификату.','The private key does not match the certificate.');
      case 'invalid_chain': return tr('Не удалось прочитать файл сертификата. Проверьте формат PEM и порядок сертификатов.','Could not read the certificate file. Check the PEM format and certificate order.');
      case 'invalid_dates': return tr('Сертификат просрочен или ещё не вступил в силу.','The certificate has expired or is not yet valid.');
      case 'too_large': return tr('Размер файла сертификата — до 128 КиБ, закрытого ключа — до 32 КиБ.','The certificate file must fit within 128 KiB and the private key within 32 KiB.');
      case 'busy': return tr('Сервер занят. Повторите попытку позже.','The server is busy. Try again later.');
      case 'unavailable': return tr('Управление сертификатом недоступно.','Certificate management is unavailable.');
      case 'apply_failed': return tr('Не удалось применить изменения. Восстановлен прежний режим.','The change failed. The previous mode was restored.');
      default: return tr('Не удалось получить ответ о состоянии сертификата.','Could not confirm the certificate status.');
    }
  }

  function fileField(id, label, accept, limit) {
    return `<div class="field source-file">
      <span class="field-label">${label}</span>
      <sakuga-dropzone id="${id}" label="${tr('Выберите файл','Choose a file')}" accept="${accept}"></sakuga-dropzone>
      <small>${accept.replaceAll(',',', ')} · <span>${tr(`до ${limit} КиБ`,`up to ${limit} KiB`)}</span></small>
    </div>`;
  }

  async function readFiles(form) {
    const data = new FormData(form);
    const chain = data.get('certificate'), key = data.get('privateKey');
    if (!chain?.size || !key?.size) {
      form.querySelector(!chain?.size ? '#certificate-file' : '#private-key-file').focus();
      throw new Error(!chain?.size ? error('invalid_certificate') : error('invalid_key'));
    }
    if (chain.size > 128*1024 || key.size > 32*1024) throw new Error(error('too_large'));
    let certificate, privateKey;
    try {
      [certificate, privateKey] = await Promise.all([chain.text(), key.text()]);
    } catch {
      throw new Error(tr('Не удалось прочитать файлы. Выберите их заново.','Could not read the files. Select them again.'));
    }
    if (!form.isConnected || !form.closest('dialog').open) return;
    const current = new FormData(form);
    if (current.get('certificate') !== chain || current.get('privateKey') !== key) return;
    return {certificate, privateKey};
  }

  function mount(ctx) {
    const root = ctx.view.querySelector('#certificate-settings');
    if (!ctx.admin || !root) return;
    if (location.protocol !== 'https:') {
      root.innerHTML = `<div class="notice">${tr('Чтобы управлять сертификатом, откройте панель по HTTPS.','Open the panel over HTTPS to manage the certificate.')}</div>`;
      return;
    }
    const dialog = document.querySelector('#modal');
    const {signal} = ctx;
    root.innerHTML = `
      <div class="detail-row"><span>${tr('Режим сертификата','Certificate mode')}</span><strong role="status"></strong></div>
      <details hidden><summary>${tr('Отпечаток SHA-256','SHA-256 fingerprint')}</summary><code></code></details>
      <div class="form-error" role="alert"></div>
      <div id="certificate-actions">
        <sakuga-button type="button" variant="secondary" data-action="upload-certificate" hidden>${ctx.icon('arrow-up')}<span></span></sakuga-button>
        <sakuga-button type="button" variant="secondary" data-action="auto-certificate" hidden>${ctx.icon('refresh')}${tr('Вернуть автоматический режим','Switch to automatic')}</sakuga-button>
        <sakuga-button type="button" variant="secondary" data-action="retry-certificate" hidden>${tr('Повторить','Retry')}</sakuga-button>
      </div>`;
    const mode = root.querySelector('[role=status]'), alert = root.querySelector('[role=alert]');
    const details = root.querySelector('details');
    const upload = root.querySelector('[data-action="upload-certificate"]');
    const auto = root.querySelector('[data-action="auto-certificate"]');
    const retry = root.querySelector('[data-action="retry-certificate"]');
    let host, manual, pending = false, saving = false, timer, failures = 0;
    signal.addEventListener('abort', () => {
      clearTimeout(timer);
      if (dialog.open && dialog.querySelector('.certificate-change')) dialog.close();
    }, {once:true});

    function show(data) {
      if (!['manual','auto'].includes(data?.mode) || !data.host) throw new Error(error(data?.error));
      host = data.host;
      manual = data.mode === 'manual';
      pending = !!data.pending;
      failures = 0;
      mode.textContent = pending ? tr('Применяем изменения…','Applying changes…')
        : manual ? tr('Ручной','Manual') : tr('Автоматический','Automatic');
      alert.textContent = data.error ? error(data.error) : '';
      details.hidden = pending || !manual || !/^[a-f0-9]{64}$/i.test(data.fingerprint);
      details.querySelector('code').textContent = details.hidden ? '' : data.fingerprint;
      upload.querySelector('span').textContent = manual ? tr('Заменить сертификат','Replace certificate') : tr('Загрузить сертификат','Upload certificate');
      upload.hidden = pending;
      auto.hidden = pending || !manual;
      if (pending) timer = setTimeout(load, 2000);
    }

    async function load() {
      if (signal.aborted) return;
      retry.hidden = true;
      if (!pending) mode.textContent = tr('Проверяем…','Checking…');
      try {
        const data = await ctx.api(path, 'GET', undefined, AbortSignal.any([signal, AbortSignal.timeout(10000)]));
        if (signal.aborted) return;
        const wasPending = pending;
        show(data);
        if (wasPending && !pending) ctx.refreshStatus();
      } catch (e) {
        if (signal.aborted) return;
        // The proxy can be briefly unreachable while the certificate changes.
        if (pending && ++failures < 10) {
          timer = setTimeout(load, 2000);
          return;
        }
        mode.textContent = '—';
        alert.textContent = e.name === 'TimeoutError' ? error('unavailable') : e.message;
        retry.hidden = false;
      }
    }

    async function change(form, restore) {
      if (signal.aborted || saving || pending) return false;
      const body = restore ? undefined : await readFiles(form);
      if (signal.aborted || (!restore && !body)) return false;
      const fields = form.querySelector('#certificate-files');
      if (fields) fields.inert = true;
      saving = upload.disabled = auto.disabled = true;
      try {
        const active = AbortSignal.any([signal, AbortSignal.timeout(30000)]);
        const data = await ctx.api(path, restore ? 'DELETE' : 'PUT', body, active);
        if (signal.aborted) return;
        show(data);
        if (!pending) ctx.refreshStatus();
      } catch (e) {
        if (signal.aborted) return;
        const failure = e.name === 'TimeoutError'
          ? new Error(tr('Сервер не ответил. Обновите страницу, чтобы проверить режим сертификата.',
            'The server did not respond. Reload the page to check the certificate mode.')) : e;
        if (dialog.open && form.isConnected) throw failure;
        ctx.reportError(failure);
      } finally {
        if (fields) fields.inert = false;
        saving = upload.disabled = auto.disabled = false;
      }
    }

    function open(restore) {
      if (dialog.open || signal.aborted || saving || pending || !host || (restore && !manual)) return;
      const title = restore ? tr('Вернуть автоматический режим?','Switch back to automatic mode?') : upload.querySelector('span').textContent;
      const fields = restore ? '' : `
        <div class="help">${tr('Оба файла должны быть в формате PEM. Если есть промежуточные сертификаты, добавьте их в тот же файл после сертификата сервера. Закрытый ключ должен быть без пароля.',
          'Use PEM files. Include any intermediate certificates after the server certificate in the same file. Use a private key without a password.')}</div>
        <div id="certificate-files">
          ${fileField('certificate-file', tr('Сертификат сервера','Server certificate'), '.crt,.pem,.cer', 128)}
          ${fileField('private-key-file', tr('Закрытый ключ','Private key'), '.key,.pem', 32)}
        </div>`;
      const warning = restore
        ? tr('Caddy снова будет получать и продлевать сертификат. При перезапуске панель может быть временно недоступна, а во время выпуска может использоваться резервный сертификат.',
          'Caddy will obtain and renew the certificate again. The panel may be briefly unavailable during restart and may use a fallback certificate during issuance.')
        : tr('Панель проверит только срок действия сертификата и соответствие ключа. Имя и IP-адрес не проверяются. При несовпадении адреса браузер может показать предупреждение.',
          'The panel checks only the validity dates and whether the key matches. It does not check the name or IP address. A mismatch may trigger a browser warning.');
      ctx.showModal(title, tr(`Внешний адрес панели · ${host}`,`Public panel address · ${host}`),
        `${fields}<div class="notice certificate-change">${warning}</div>`, form => change(form, restore),
        restore ? tr('Вернуть','Switch') : tr('Установить','Install'), restore);
      if (!restore) {
        AWGFields.bindFile(dialog.querySelector('#certificate-file'), 'certificate');
        AWGFields.bindFile(dialog.querySelector('#private-key-file'), 'privateKey');
      }
    }

    for (const button of [upload, auto]) {
      button.shadowRoot.querySelector('button').setAttribute('aria-haspopup','dialog');
      button.addEventListener('click', () => open(button === auto));
    }
    retry.addEventListener('click', load);
    load();
  }

  window.AWGCertificate = {mount, error};
})();
