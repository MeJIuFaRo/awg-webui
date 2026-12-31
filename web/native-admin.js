/* Build a full-access AmneziaVPN export on the device that owns the SSH credentials. */
(() => {
  'use strict';
  const {tr} = window.AWGI18n;
  const maxSecretBytes = 16 * 1024;
  const chunkSize = 850;
  const containerName = 'amnezia-awg2';
  const awgKeys = [
    'port', 'transport_proto', 'protocol_version', 'subnet_address', 'subnet_cidr',
    'Jc', 'Jmin', 'Jmax', 'S1', 'S2', 'S3', 'S4', 'H1', 'H2', 'H3', 'H4', 'I1', 'I2', 'I3', 'I4', 'I5',
    'HeaderProtectionKey', 'ContentPaddingAddition', 'RekeyAfterTime', 'RekeyTimeout', 'RejectAfterTime',
    'KeepaliveTimeout', 'MaxHandshakeAttempts', 'RandomTrailers', 'DisableCookies'
  ];
  const utf8 = new TextEncoder();
  let closeProfile;

  function portNumber(value) {
    if (!/^\d{1,5}$/.test(value) || Number(value) < 1 || Number(value) > 65535) return null;
    return Number(value);
  }

  function validHost(value) {
    const host = value.replace(/\.$/, '');
    if (!host || value.length > 253) return false;
    const labels = host.split('.');
    if (/^[\d.]+$/.test(host)) {
      return host === value && labels.length === 4 && labels.every(label =>
        /^(0|[1-9]\d{0,2})$/.test(label) && Number(label) <= 255);
    }
    return labels.every(label => /^[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?$/i.test(label));
  }

  function readTemplate(config, serverHost) {
    const entry = Array.isArray(config?.containers) && config.containers.find(item => item?.container === containerName);
    const awg = entry?.awg;
    if (config?.format_version !== 1 || config.defaultContainer !== containerName ||
        typeof awg?.port !== 'string' || portNumber(awg.port) === null || awg.isThirdPartyConfig) {
      throw new Error('Invalid template');
    }
    const hostName = typeof config.hostName === 'string' && config.hostName ? config.hostName : serverHost || '';
    const description = typeof config.description === 'string' ? config.description : '';
    const containers = [{container: containerName, awg: Object.fromEntries(awgKeys
      .filter(key => typeof awg[key] === 'string').map(key => [key, awg[key]]))}];
    const result = {format_version: 1, description, hostName, defaultContainer: containerName, containers};
    for (const key of ['dns1', 'dns2']) {
      if (typeof config[key] === 'string' && config[key]) result[key] = config[key];
    }
    return result;
  }

  function unencryptedKey(value) {
    const lines = value.trim().split(/\r?\n/);
    const label = /^-----BEGIN ((?:[A-Z\d]+ )*PRIVATE KEY)-----$/.exec(lines.shift())?.[1];
    if (!label || label === 'ENCRYPTED PRIVATE KEY' || lines.pop() !== `-----END ${label}-----` ||
        !lines.length || !/^[A-Za-z\d+/]+={0,2}$/.test(lines.join(''))) return false;
    try {
      const bytes = atob(lines.join(''));
      if (label !== 'OPENSSH PRIVATE KEY') return true;
      // OpenSSH stores the cipher and KDF as length-prefixed strings, then their options.
      const none = '\0\0\0\x04none';
      const header = 'openssh-key-v1\0' + none + none + '\0\0\0\0';
      return bytes.length > header.length && bytes.startsWith(header);
    } catch {
      return false;
    }
  }

  const secretLimitError = () => tr('Пароль или ключ должен занимать не больше 16 КиБ.',
    'The password or key must fit within 16 KiB.');

  async function readSecret(field, method) {
    let value = field.value;
    if (method === 'file') {
      const file = field.files[0];
      if (!file?.size) throw new Error(tr('Выберите файл приватного ключа SSH.','Select an SSH private key file.'));
      if (file.size > maxSecretBytes) throw new Error(secretLimitError());
      try { value = await file.text(); }
      catch { throw new Error(tr('Не удалось прочитать файл ключа.','Could not read the key file.')); }
    }
    const bytes = utf8.encode(value);
    const tooLarge = bytes.length > maxSecretBytes;
    bytes.fill(0);
    if (tooLarge) throw new Error(secretLimitError());
    if (method === 'password') {
      if (!value) throw new Error(tr('Введите пароль SSH.','Enter the SSH password.'));
      return value;
    }
    if (!unencryptedKey(value)) {
      throw new Error(tr('Укажите приватный ключ SSH без парольной фразы.','Use an SSH private key without a passphrase.'));
    }
    const key = value.trim().replaceAll('\r\n', '\n') + '\n';
    if (key.length > maxSecretBytes) throw new Error(secretLimitError());
    return key;
  }

  async function compressConfig(config) {
    const plain = utf8.encode(JSON.stringify(config));
    try {
      const stream = new Blob([plain]).stream().pipeThrough(new CompressionStream('deflate'));
      const compressed = new Uint8Array(await new Response(stream).arrayBuffer());
      const packed = new Uint8Array(4 + compressed.length);
      // qCompress prefixes zlib data with the original UTF-8 size in big-endian order.
      new DataView(packed.buffer).setUint32(0, plain.length);
      packed.set(compressed, 4);
      compressed.fill(0);
      return packed;
    } finally {
      plain.fill(0);
    }
  }

  function base64URL(bytes) {
    let binary = '';
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary).replaceAll('+', '-').replaceAll('/', '_').replace(/=+$/, '');
  }

  function qrFrame(packed, index, count) {
    // QDataStream writes the magic, count, index and a length-prefixed QByteArray.
    const part = packed.subarray(index * chunkSize, (index + 1) * chunkSize);
    const frame = new Uint8Array(8 + part.length);
    const header = new DataView(frame.buffer);
    header.setInt16(0, 1984);
    header.setUint8(2, count);
    header.setUint8(3, index);
    header.setUint32(4, part.length);
    frame.set(part, 8);
    try { return base64URL(frame); }
    finally { frame.fill(0); }
  }

  function secretInput(method) {
    if (method === 'file') {
      return `<div class="field"><label for="native-admin-secret">${tr('Файл приватного ключа SSH', 'SSH private key file')}</label>
        <input id="native-admin-secret" type="file" required></div>`;
    }
    const label = method === 'paste' ? tr('Приватный ключ SSH', 'SSH private key') : tr('Пароль SSH', 'SSH password');
    const type = method === 'paste' ? 'multiline' : 'type="password"';
    return `<div class="field"><label for="native-admin-secret">${label}</label>
      <sakuga-input ${type} id="native-admin-secret" autocomplete="off" spellcheck="false" autocapitalize="off"
        maxlength="${maxSecretBytes}" required></sakuga-input></div>`;
  }

  function profileFields(config, esc) {
    return `<div class="native-admin-fields">
      <div class="notice native-admin-warning" id="native-admin-warning">${tr(
        'Ссылка, файл и QR-код содержат данные SSH и дают полный доступ к серверу. Из AmneziaVPN можно удалять протоколы и службы, от которых зависит работа панели и VPN. Храните профиль как пароль.',
        'The link, file, and QR code contain SSH credentials and grant full server access. Removing protocols and services in AmneziaVPN can disrupt the panel and VPN. Treat the profile like a password.')}</div>
      <sakuga-checkbox id="native-admin-confirm" class="checkbox-label" aria-describedby="native-admin-warning" required>${tr(
        'Понимаю, что профиль даёт полный доступ', 'I understand that this profile grants full access')}</sakuga-checkbox>
      <div class="field"><label for="native-admin-host">${tr('Адрес SSH и VPN','SSH and VPN host')}</label>
        <sakuga-input id="native-admin-host" value="${esc(config.hostName)}" maxlength="253" spellcheck="false" autocapitalize="off" required></sakuga-input></div>
      <div class="native-admin-pair">
        <div class="field"><label for="native-admin-user">${tr('Пользователь SSH','SSH username')}</label>
          <sakuga-input id="native-admin-user" value="root" maxlength="64" spellcheck="false" autocapitalize="off" required></sakuga-input></div>
        <div class="field"><label for="native-admin-port">${tr('Порт SSH','SSH port')}</label>
          <sakuga-input id="native-admin-port" value="22" inputmode="numeric" maxlength="5" required></sakuga-input></div>
      </div>
      <div class="field"><label for="native-admin-name">${tr('Название профиля','Profile name')}</label>
        <sakuga-input id="native-admin-name" value="${esc(config.description)}" maxlength="100"></sakuga-input></div>
      <div class="field"><label for="native-admin-method">${tr('Вход по SSH','SSH authentication')}</label>
        <sakuga-select id="native-admin-method" value="password">
          <option value="password">${tr('Пароль','Password')}</option>
          <option value="paste">${tr('Вставить приватный ключ','Paste private key')}</option>
          <option value="file">${tr('Файл приватного ключа','Private key file')}</option>
        </sakuga-select></div>
      <div id="native-admin-secret-field">${secretInput('password')}</div>
      <small class="help">${tr('Пароль или ключ до 16 КиБ. Ключ должен быть без парольной фразы. Данные SSH обрабатываются в браузере.',
        'Use a password or key up to 16 KiB. The key must have no passphrase. SSH credentials are processed in this browser.')}</small>
    </div>`;
  }

  function resultFields(icon) {
    return `<div class="native-admin-result" hidden>
      <div class="native-admin-actions">
        <sakuga-button type="button" variant="secondary" id="native-admin-show-link" aria-controls="native-admin-link">${tr('Показать ссылку','Show link')}</sakuga-button>
        <sakuga-button type="button" variant="secondary" id="native-admin-show-qr" aria-controls="native-admin-qr">${tr('Показать QR','Show QR')}</sakuga-button>
        <sakuga-button type="button" variant="secondary" id="native-admin-save">${icon('download')} ${tr('Скачать .vpn','Download .vpn')}</sakuga-button>
      </div>
      <sakuga-copy id="native-admin-link" label="${tr('Копировать административную ссылку','Copy admin link')}" hidden></sakuga-copy>
      <div id="native-admin-qr" class="native-admin-qr" hidden>
        <img alt="${tr('QR-код административного профиля','Admin profile QR code')}">
        <div class="native-admin-actions">
          <button type="button" class="button subtle" id="native-admin-prev">${tr('Назад','Previous')}</button>
          <span role="status" id="native-admin-qr-index"></span>
          <button type="button" class="button subtle" id="native-admin-next">${tr('Далее','Next')}</button>
        </div>
        <small class="help" id="native-admin-qr-help">${tr('Отсканируйте все кадры в AmneziaVPN.','Scan every frame in AmneziaVPN.')}</small>
        <button type="button" class="button secondary" id="native-admin-save-qr">${icon('download')} ${tr('Скачать этот QR','Download this QR')}</button>
      </div>
    </div>`;
  }

  function download(url, filename) {
    const link = document.createElement('a');
    link.href = url;
    link.download = filename;
    document.body.append(link);
    link.click();
    link.remove();
  }

  function setExpanded(control, expanded) {
    control.setAttribute('aria-expanded', String(expanded));
    control.shadowRoot?.querySelector('button').setAttribute('aria-expanded', String(expanded));
  }

  function openProfile(ctx, dialog, config) {
    const title = tr('Административный профиль AmneziaVPN','AmneziaVPN admin profile');
    ctx.showModal(title, '', profileFields(config, ctx.esc) + resultFields(ctx.icon), generate,
      tr('Создать профиль','Create profile'));
    const form = dialog.querySelector('#modal-form');
    form.autocomplete = 'off';
    const find = id => form.querySelector('#native-admin-' + id);
    const fields = form.querySelector('.native-admin-fields');
    const result = form.querySelector('.native-admin-result');
    const error = form.querySelector('.form-error');
    const method = find('method'), confirmed = find('confirm');
    const secretField = find('secret-field'), link = find('link'), qr = find('qr'), image = qr.querySelector('img');
    const showLink = find('show-link'), showQR = find('show-qr');
    const prev = find('prev'), next = find('next');
    const downloads = new Set();
    let packed, filename, index = 0, count = 0, closed = false;
    const active = () => !closed && !ctx.signal.aborted && dialog.open && form.isConnected;
    const vpnLink = () => 'vpn://' + base64URL(packed);

    function clearInput() {
      const input = find('secret');
      if (input) input.value = '';
      secretField.replaceChildren();
    }

    function close() {
      const ownsDialog = dialog.open && form.isConnected;
      cleanup();
      if (ownsDialog) dialog.close();
    }

    function cleanup() {
      closed = true;
      clearInput();
      packed?.fill(0);
      packed = undefined;
      link.value = '';
      image.removeAttribute('src');
      form.replaceChildren();
      for (const url of downloads) URL.revokeObjectURL(url);
      downloads.clear();
      if (closeProfile === close) closeProfile = undefined;
      dialog.removeEventListener('close', cleanup);
      ctx.signal.removeEventListener('abort', close);
      window.removeEventListener('pagehide', close);
    }

    async function generate() {
      if (!active() || packed) return false;
      if (!confirmed.checked) throw new Error(tr('Подтвердите полный доступ.','Confirm that the profile grants full access.'));
      const hostName = find('host').value.trim();
      if (!validHost(hostName)) throw new Error(tr('Введите DNS-имя или IPv4 без схемы и порта.',
        'Enter a DNS name or IPv4 address without a scheme or port.'));
      const userName = find('user').value.trim();
      if (!userName || /[\s\x00-\x1f\x7f]/.test(userName)) throw new Error(tr('Проверьте имя пользователя SSH.','Check the SSH username.'));
      const port = portNumber(find('port').value.trim());
      if (port === null) throw new Error(tr('Введите порт SSH от 1 до 65535.','Enter an SSH port between 1 and 65535.'));
      const description = find('name').value.trim() || config.description || hostName;
      const selectedMethod = method.value;
      const input = find('secret');
      fields.inert = true;
      try {
        const password = await readSecret(input, selectedMethod);
        if (!active()) return false;
        let data;
        try { data = await compressConfig({...config, hostName, description, userName, port, password}); }
        catch { throw new Error(tr('Не удалось создать профиль.','Could not create the profile.')); }
        if (!active()) {
          data.fill(0);
          return false;
        }
        packed = data;
        filename = description.replace(/[^\p{L}\p{N}_.-]+/gu, '_').replace(/^[.-]+/, '').slice(0, 80) || 'amnezia-admin';
        count = Math.ceil(packed.length / chunkSize);
        clearInput();
        fields.remove();
        result.hidden = false;
        form.querySelector('[type=submit]').hidden = true;
        form.querySelector('.form-actions [data-action=close-modal]').textContent = tr('Закрыть','Close');
        showLink.focus();
      } finally {
        fields.inert = false;
      }
      return false;
    }

    function paintQR() {
      try {
        if (count > 255) throw new Error('Too many frames');
        const url = window.AWGQRCode.dataURL(qrFrame(packed, index, count));
        if (!url?.startsWith('data:image/png;base64,')) throw new Error('Invalid QR image');
        image.src = url;
        qr.hidden = false;
        setExpanded(showQR, true);
        showQR.textContent = tr('Скрыть QR','Hide QR');
        find('qr-index').textContent = tr(`${index + 1} из ${count}`,`${index + 1} of ${count}`);
        find('qr-help').hidden = count === 1;
        prev.hidden = next.hidden = count === 1;
        prev.disabled = index === 0;
        next.disabled = index + 1 === count;
        error.textContent = '';
      } catch {
        hideQR();
        error.textContent = tr('Не удалось создать QR-код. Используйте ссылку или файл .vpn.',
          'Could not create the QR code. Use the link or the .vpn file.');
      }
    }

    function hideQR() {
      qr.hidden = true;
      image.removeAttribute('src');
      setExpanded(showQR, false);
      showQR.textContent = tr('Показать QR','Show QR');
    }

    method.addEventListener('change', () => {
      clearInput();
      error.textContent = '';
      secretField.innerHTML = secretInput(method.value);
      window.AWGFields.bind(secretField);
      if (find('secret').inp) find('secret').inp.autocomplete = 'off';
    });
    for (const button of [showLink, showQR]) setExpanded(button, false);
    showLink.addEventListener('click', () => {
      if (!active() || !packed) return;
      const visible = link.hidden;
      link.value = visible ? vpnLink() : '';
      link.hidden = !visible;
      setExpanded(showLink, visible);
      showLink.textContent = visible ? tr('Скрыть ссылку','Hide link') : tr('Показать ссылку','Show link');
    });
    showQR.addEventListener('click', () => {
      if (!active() || !packed) return;
      if (qr.hidden) paintQR();
      else hideQR();
    });
    for (const [button, step] of [[prev, -1], [next, 1]]) {
      button.addEventListener('click', () => {
        if (!active() || qr.hidden || index + step < 0 || index + step >= count) return;
        const wasFocused = document.activeElement === button;
        index += step;
        paintQR();
        if (wasFocused && button.disabled) (step < 0 ? next : prev).focus();
      });
    }
    find('save').addEventListener('click', () => {
      if (!active() || !packed) return;
      const url = URL.createObjectURL(new Blob([vpnLink()], {type: 'text/plain;charset=utf-8'}));
      downloads.add(url);
      setTimeout(() => { if (downloads.delete(url)) URL.revokeObjectURL(url); }, 1000);
      download(url, filename + '.vpn');
    });
    find('save-qr').addEventListener('click', () => {
      if (active() && !qr.hidden) download(image.src, `${filename}-qr-${index + 1}-${count}.png`);
    });
    closeProfile = close;
    dialog.addEventListener('close', cleanup);
    ctx.signal.addEventListener('abort', close, {once: true});
    window.addEventListener('pagehide', close, {once: true});
    confirmed.focus({preventScroll: true});
  }

  function mount(ctx) {
    const root = ctx.view.querySelector('#native-admin-settings');
    if (!root || !ctx.admin || ctx.signal.aborted) return;
    root.innerHTML = `<div class="panel-head"><div><h2 id="native-admin-title">${tr('Управление из мобильного приложения AmneziaVPN','Manage from AmneziaVPN')}</h2>
      <p>${tr('Создайте профиль с полным доступом к серверу.','Create a profile with full server access.')}</p></div>${ctx.icon('shield')}</div>`;
    root.setAttribute('aria-labelledby', 'native-admin-title');
    if (location.protocol !== 'https:' || typeof CompressionStream !== 'function') {
      const message = location.protocol !== 'https:'
        ? tr('Откройте панель по HTTPS.','Open the panel over HTTPS.')
        : tr('Браузер не поддерживает создание профиля.','This browser cannot create the profile.');
      root.insertAdjacentHTML('beforeend', `<div class="notice">${message}</div>`);
      return;
    }
    root.insertAdjacentHTML('beforeend', `<div class="form-error" role="alert"></div>
      <div class="native-admin-actions"><sakuga-button type="button" variant="secondary" id="native-admin-create">${tr('Создать профиль','Create profile')}</sakuga-button></div>`);
    const dialog = document.querySelector('#modal');
    const create = root.querySelector('#native-admin-create');
    const error = root.querySelector('[role=alert]');
    create.shadowRoot?.querySelector('button').setAttribute('aria-haspopup', 'dialog');
    create.addEventListener('click', async () => {
      if (ctx.signal.aborted || dialog.open || create.disabled) return;
      create.disabled = true;
      error.textContent = '';
      try {
        const signal = AbortSignal.any([ctx.signal, AbortSignal.timeout(10000)]);
        const data = await ctx.api('/native-admin', 'GET', undefined, signal);
        signal.throwIfAborted();
        if (!dialog.open && root.isConnected) openProfile(ctx, dialog, readTemplate(data?.config, ctx.serverHost));
      } catch (failure) {
        if (!ctx.signal.aborted && failure?.name !== 'AbortError') {
          error.textContent = tr('Не удалось получить параметры административного профиля.','Could not load the admin profile settings.');
        }
      } finally {
        create.disabled = false;
      }
    });
  }

  window.AWGNativeAdmin = {mount, close: () => closeProfile?.()};
})();
