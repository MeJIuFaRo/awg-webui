/* Amnezia Cascade. Only the settings card requests SSH connection details. */
(() => {
  'use strict';
  const {tr} = window.AWGI18n;
  const path = '/relays';
  const maxKey = 32 * 1024;
  const maxPassword = 1024;
  const autoPort = () => tr('Авто','Auto');

  // Never show raw SSH output, request contents or an unrecognized server error.
  function error(code) {
    switch (code) {
      case 'relay_ssh_unreachable': return tr('Нет связи по SSH. Проверьте адрес и порт.','Cannot reach the SSH server. Check its address and port.');
      case 'relay_ssh_timeout': return tr('Истекло время ожидания SSH. Проверьте состояние Relay.','SSH timed out. Check the relay status.');
      case 'relay_host_key_changed': return tr('Ключ SSH-сервера изменился. Остановитесь и проверьте отпечаток через консоль провайдера.','The SSH host key changed. Stop and verify the fingerprint in the provider console.');
      case 'relay_ssh_auth': return tr('Сервер отклонил вход по SSH. Проверьте пользователя и данные для входа.','SSH sign-in failed. Check the username and credentials.');
      case 'relay_invalid_key': return tr('Не удалось прочитать приватный ключ. Проверьте формат и парольную фразу.','Cannot read the private key. Check its format and passphrase.');
      case 'relay_invalid_credentials': return tr('Проверьте данные для входа. Максимум 32 КиБ для ключа, 1024 байта для пароля SSH или фразы и 255 байт для пароля sudo.','Check the credentials. Use up to 32 KiB for the key, 1024 bytes for the SSH password or passphrase and 255 bytes for the sudo password.');
      case 'relay_not_root':
      case 'relay_sudo': return tr('Нужны права root. Проверьте доступ и пароль sudo.','Root access required. Check sudo permissions and password.');
      case 'relay_invalid': return tr('Проверьте параметры Relay, адреса и порты.','Check the relay settings, addresses and ports.');
      case 'relay_duplicate': return tr('Такой Relay уже добавлен. Проверьте адрес и входной UDP-порт.','Relay already added. Check its address and incoming UDP port.');
      case 'relay_not_found': return tr('Relay недоступен. Обновите список точек подключения.','Relay unavailable. Refresh the connection list.');
      case 'relay_busy': return tr('Другая операция с Relay ещё выполняется. Повторите позже.','Another relay operation is running. Try again later.');
      case 'relay_storage': return tr('Ошибка хранилища Relay. Проверьте состояние перед повтором.','Relay storage error. Check the relay status before retrying.');
      case 'relay_target_changed': return tr('Параметры VPN-сервера изменились. Обновите страницу.','The VPN server settings changed. Reload the page.');
      case 'relay_target_dns': return tr('У домена VPN-сервера нет подходящей A-записи. Проверьте DNS или введите IPv4.','The VPN server domain has no usable A record. Check DNS or enter an IPv4 address.');
      case 'relay_unavailable': return tr('Управление Relay недоступно.','Relay management unavailable.');
      case 'relay_limit': return tr('Можно добавить не более 32 точек Relay.','You can add up to 32 relays.');
      case 'relay_unsupported': return tr('Система на сервере Relay не поддерживается.','The relay operating system is unsupported.');
      case 'relay_nft_missing': return tr('На сервере Relay нет nftables.','The relay server is missing nftables.');
      case 'relay_conflict': return tr('Правила на сервере Relay конфликтуют с настройками панели.','Existing relay rules conflict with the panel settings.');
      case 'relay_port_busy': return tr('Входной UDP-порт занят. Выберите другой.','The incoming UDP port is in use. Choose another port.');
      case 'relay_no_free_port': return tr('На сервере Relay нет свободных UDP-портов в диапазоне 30000–49999.','No free UDP ports on the relay server in the range 30000–49999.');
      case 'relay_loop': return tr('Получится петля пересылки. Проверьте адрес назначения.','This would create a forwarding loop. Check the destination address.');
      case 'relay_firewall': return tr('Нужен отдельный хост без активных Docker, UFW и конфликтующих правил пересылки.','Use a separate host without active Docker, UFW or conflicting forwarding rules.');
      case 'relay_no_route': return tr('С Relay нет маршрута до VPN-сервера. Проверьте IPv4 назначения.','No route from the relay to the VPN server. Check the destination IPv4 address.');
      case 'relay_apply_failed': return tr('Не удалось установить Relay. Проверьте его состояние.','Could not install the relay. Check its status.');
      case 'relay_remove_failed': return tr('Не удалось удалить Relay. Проверьте его состояние.','Could not remove the relay. Check its status.');
      case 'relay_rollback_failed': return tr('Не удалось восстановить прежние правила. Проверьте сервер Relay вручную.','Could not restore the previous rules. Inspect the relay server manually.');
      case 'relay_remote_error': return tr('Ошибка на сервере Relay. Проверьте его состояние.','Remote relay operation failed. Check the relay status.');
      default: return tr('Не удалось подтвердить состояние Relay.','Could not confirm the relay status.');
    }
  }

  async function options(api) {
    try {
      const data = await api('/relay-options', 'GET', undefined, AbortSignal.timeout(6000));
      if (Array.isArray(data?.relays) && (data.legacy || data.relays.length)) return data;
    } catch { /* The original profile remains available on older installations. */ }
  }

  function picker(slot, {legacy,relays}, selected, esc, change) {
    const direct = tr('Напрямую','Direct');
    const choices = legacy ? [['',tr('Cascade из настроек сервера','Server default (Cascade)')],['direct',direct]] : [['',direct]];
    for (const relay of relays) choices.push([relay.id, `${relay.name} · ${relay.endpoint}:${relay.port}`]);
    slot.hidden = false;
    slot.innerHTML = `<label for="profile-relay">${tr('Подключение','Connection')}</label>
      <sakuga-select id="profile-relay" value="${esc(selected)}">
        ${choices.map(([id,label])=>`<option value="${esc(id)}">${esc(label)}</option>`).join('')}
      </sakuga-select>
      <small>${tr('После смены точки импортируйте новый профиль на устройство.','After changing the connection, import the new profile on your device.')}</small>
      <small role="status"></small><div class="form-error" role="alert"></div>`;
    const select = slot.querySelector('sakuga-select');
    select.addEventListener('change', async () => {
      if (slot.hasAttribute('data-pending') || selected === select.value) return;
      // Hide all stale QR, copy and download controls until the new profile is ready.
      slot.setAttribute('data-pending','');
      select.setAttribute('disabled','');
      slot.querySelector('[role=alert]').textContent = '';
      slot.querySelector('[role=status]').textContent = tr('Получаем профиль…','Loading profile…');
      try {
        await change(select.value);
      } catch (e) {
        if (!slot.isConnected) return;
        select.value = selected;
        select.removeAttribute('disabled');
        slot.removeAttribute('data-pending');
        slot.querySelector('[role=status]').textContent = '';
        slot.querySelector('[role=alert]').textContent = e.message + ' ' + tr('Выбран прежний профиль.','The previous profile is still selected.');
        select.focus({preventScroll:true});
      }
    });
  }

  function validIPv4(host) {
    const parts = host.split('.');
    return parts.length === 4 && parts.every(p => /^(0|[1-9]\d{0,2})$/.test(p) && Number(p) <= 255);
  }

  function validHost(host) {
    if (/^[\d.]+$/.test(host)) return validIPv4(host);
    return host.length <= 253 && host.split('.').every(p => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i.test(p));
  }

  function validTarget(host) {
    if (validIPv4(host)) return true;
    if (host.length > 253) return false;
    const domain = host.toLowerCase().replace(/\.$/, '');
    const dot = domain.lastIndexOf('.');
    return dot > 0 && /[a-z]/.test(domain.slice(dot + 1)) && !domain.endsWith('.localhost') && validHost(domain);
  }

  function settings(form, targetPort) {
    const values = new FormData(form);
    const text = name => values.get(name).trim();
    const port = name => {
      const value = text(name);
      if (!/^\d{1,5}$/.test(value) || Number(value) < 1 || Number(value) > 65535) {
        form.elements[name].focus();
        throw new Error(tr('Введите порт от 1 до 65535.','Enter a port between 1 and 65535.'));
      }
      return Number(value);
    };
    const name = text('name'), sshHost = text('sshHost');
    const endpoint = text('endpoint') || sshHost, targetIP = text('targetIP');
    if (!name) throw new Error(tr('Укажите название Relay.','Enter a relay name.'));
    if (!validHost(sshHost) || !validHost(endpoint)) throw new Error(tr('Введите IPv4 или домен без схемы и порта.','Enter an IPv4 address or domain without a scheme or port.'));
    if (!validTarget(targetIP)) throw new Error(tr('Введите IPv4 или домен VPN-сервера без схемы и порта.','Enter the VPN server IPv4 address or domain without a scheme or port.'));
    const relay = {name,sshHost,sshPort:port('sshPort'),endpoint,targetIP,targetPort};
    if (text('port')) relay.port = port('port');
    return relay;
  }

  function setupFields(defaults, esc) {
    return `<div class="relay-fields">
      <div class="field"><label for="relay-name">${tr('Название Relay','Relay name')}</label>
        <sakuga-input id="relay-name" name="name" value="${esc(defaults.name)}" maxlength="64" required autofocus></sakuga-input></div>
      <div class="relay-pair">
        <div class="field"><label for="relay-sshHost">${tr('Сервер Relay SSH','Relay SSH server')}</label>
          <sakuga-input id="relay-sshHost" name="sshHost" value="${esc(defaults.sshHost)}" placeholder="relay.example.com" maxlength="253" spellcheck="false" autocapitalize="none" required></sakuga-input></div>
        <div class="field"><label for="relay-sshPort">${tr('Порт SSH','SSH port')}</label>
          <sakuga-input id="relay-sshPort" name="sshPort" inputmode="numeric" value="${esc(defaults.sshPort || 22)}" maxlength="5" required></sakuga-input></div>
      </div>
      <div class="relay-pair">
        <div class="field"><label for="relay-endpoint">${tr('Адрес Relay для клиентов','Relay address for clients')}</label>
          <sakuga-input id="relay-endpoint" name="endpoint" value="${esc(defaults.endpoint)}" placeholder="${tr('Как у SSH','Same as SSH host')}" maxlength="253" spellcheck="false" autocapitalize="none" aria-describedby="relay-endpoint-help"></sakuga-input></div>
        <div class="field"><label for="relay-port">${tr('Вход UDP','UDP port')}</label>
          <sakuga-input id="relay-port" name="port" inputmode="numeric" value="${esc(defaults.port)}" placeholder="${autoPort()}" maxlength="5" aria-describedby="relay-port-help"></sakuga-input></div>
        <small id="relay-endpoint-help" class="help">${tr('IPv4 или домен для профилей. Для каждого назначения нужен отдельный UDP-порт.','IPv4 address or domain for client profiles. Each destination needs a separate UDP port.')}</small>
        <small id="relay-port-help" class="help">${tr('Оставьте порт пустым для выбора случайного свободного порта из диапазона 30000–49999.','Leave the port blank to select a random free port from 30000–49999.')}</small>
      </div>
      <div class="relay-pair">
        <div class="field"><label for="relay-targetIP">${tr('Адрес VPN-сервера','VPN server address')}</label>
          <sakuga-input id="relay-targetIP" name="targetIP" maxlength="253" value="${esc(defaults.targetIP)}" spellcheck="false" autocapitalize="none" aria-describedby="relay-target-help" required></sakuga-input></div>
        <div class="field"><span class="field-label">${tr('Порт AWG','AWG port')}</span><strong class="relay-port">${esc(defaults.targetPort)}</strong></div>
        <small id="relay-target-help" class="help">${tr('IPv4 или домен, доступный с Relay. При установке панель определит и сохранит IPv4 домена для пересылки.','Use an IPv4 address or domain reachable from the relay. At installation, the panel resolves and saves the domain’s IPv4 address for forwarding.')}</small>
      </div>
    </div><div class="help relay-progress" role="status"></div>`;
  }

  function secretFields(method) {
    const password = (name,label,required=false) => `<div class="field"><label for="relay-${name}">${label}</label>
      <sakuga-input id="relay-${name}" name="${name}" type="password" autocomplete="new-password" ${required?'required':''}></sakuga-input></div>`;
    const key = method === 'file'
      ? `<input type="file" id="relay-key" name="keyFile" required>`
      : `<sakuga-input multiline id="relay-key" name="privateKey" spellcheck="false" autocapitalize="none" required></sakuga-input>`;
    const login = method === 'password'
      ? password('password',tr('Пароль SSH','SSH password'),true)
      : `<div class="field"><label for="relay-key">${tr('Приватный ключ SSH до 32 КиБ','SSH private key up to 32 KiB')}</label>${key}</div>
         ${password('passphrase',tr('Парольная фраза ключа, если есть','Key passphrase, if any'))}`;
    const sudo = method === 'password'
      ? tr('Пароль sudo, если отличается от SSH','sudo password, if different from SSH')
      : tr('Пароль sudo, если нужен','sudo password, if required');
    return login + password('sudoPassword',sudo);
  }

  function clearSecrets(fields) {
    for (const input of fields.querySelectorAll('sakuga-input,input[type=file]')) input.value = '';
    fields.replaceChildren();
  }

  async function credentials(form) {
    const data = new FormData(form), method = data.get('method');
    const username = data.get('username').trim();
    if (!/^[a-zA-Z_][a-zA-Z0-9_.-]{0,31}$/.test(username)) throw new Error(tr('Проверьте имя пользователя SSH.','Check the SSH username.'));
    const body = {username,auth:method === 'password' ? 'password' : 'key'};
    if (method === 'file') {
      const file = data.get('keyFile');
      if (!file?.size || file.size > maxKey) throw new Error(error('relay_invalid_credentials'));
      try { body.privateKey = await file.text(); }
      catch { throw new Error(tr('Не удалось прочитать файл ключа.','Could not read the key file.')); }
      if (new FormData(form).get('keyFile') !== file) return;
    } else if (method === 'key') body.privateKey = data.get('privateKey');
    else body.password = data.get('password');
    if (data.get('passphrase')) body.passphrase = data.get('passphrase');
    if (username !== 'root' && data.get('sudoPassword')) body.sudoPassword = data.get('sudoPassword');
    const bytes = text => new TextEncoder().encode(text).length;
    if (username !== 'root' && bytes(body.sudoPassword || body.password) > 255) {
      throw new Error(tr('Пароль sudo не должен превышать 255 байт.','The sudo password must be at most 255 bytes.'));
    }
    if ((!body.password && !body.privateKey?.trim()) || bytes(body.privateKey) > maxKey ||
      [body.password,body.passphrase,body.sudoPassword].some(value=>bytes(value) > maxPassword)) {
      throw new Error(error('relay_invalid_credentials'));
    }
    return body;
  }

  function route(relay, esc) {
    const target = `${esc(relay.targetHost || relay.targetIP)}:${esc(relay.targetPort)}`;
    const resolvedIP = relay.targetHost ? ` (${esc(relay.targetIP)})` : '';
    return `<span>${esc(relay.endpoint)}:${esc(relay.port || autoPort())}</span> <b>→</b> <span>${target}${resolvedIP}</span>`;
  }

  function authorization(ctx, dialog, relay, action, label, send, back) {
    const {esc} = ctx;
    const removing = action === 'remove';
    const title = removing ? tr('Удалить Relay?','Remove relay?') : label;
    const content = `<div class="relay-fields">
      <div class="notice relay-summary">
        <strong>${esc(relay.name)} · UDP</strong><div>${route(relay,esc)}</div>
        ${back?`<button type="button" class="text-link" id="relay-back">${tr('Изменить параметры','Edit settings')}</button>`:''}
      </div>
      ${removing ? `<div class="notice relay-warning">${tr('Сначала переключите клиентов на другой адрес. После удаления правила новые подключения через этот порт будут недоступны. Уже открытые UDP-сеансы могут сохраниться.','Move clients to another address first. Removing the rule stops new connections through this port. Existing UDP sessions may continue.')}</div>` : ''}
      <div class="field"><span class="field-label">${tr('Отпечаток ключа SSH','SSH host key fingerprint')}</span>
        <code>${esc(relay.fingerprint)}</code>
        <small id="relay-verify-help">${tr('Сверьте отпечаток через независимый канал, например в консоли провайдера. Если он отличается, отмените операцию.',
          'Check this fingerprint through a separate channel, such as the provider console. Cancel if it differs.')}</small></div>
      <sakuga-checkbox class="checkbox-label" name="verified" aria-describedby="relay-verify-help" required>${tr('Я сверил отпечаток, он совпадает','I verified that the fingerprint matches')}</sakuga-checkbox>
      <div id="relay-auth" hidden>
        <div class="field"><label for="relay-username">${tr('Пользователь SSH','SSH username')}</label>
          <sakuga-input id="relay-username" name="username" value="${esc(relay.username || 'root')}" maxlength="32" spellcheck="false" autocapitalize="none" required></sakuga-input></div>
        <div class="field"><label for="relay-method">${tr('Вход по SSH','SSH authentication')}</label>
          <sakuga-select id="relay-method" name="method" value="password">
            <option value="password">${tr('Пароль','Password')}</option>
            <option value="key">${tr('Вставить приватный ключ','Paste private key')}</option>
            <option value="file">${tr('Файл приватного ключа','Private key file')}</option>
          </sakuga-select></div>
        <div id="relay-secrets"></div>
        <small class="help">${tr('Пароли и ключ используются только для этой операции.','Passwords and keys are used only for this operation.')}</small>
      </div>
    </div><div class="help relay-progress" role="status"></div>`;

    ctx.showModal(title, `SSH · ${relay.sshHost}:${relay.sshPort}`, content, async () => {
      if (!verified.checked || !active()) return false;
      fields.inert = true;
      progress.textContent = tr('Выполняем операцию по SSH…','Running SSH operation…');
      try {
        const auth = await credentials(form);
        if (!auth || !active() || !verified.checked) return false;
        clearSecrets(secrets);
        return await send(auth);
      } catch (e) {
        if (active()) {
          renderSecrets();
          throw e;
        }
        if (!ctx.signal.aborted) ctx.reportError(e);
      } finally {
        fields.inert = false;
        progress.textContent = '';
      }
    }, label, removing);
    dialog.scrollTop = 0;
    const form = dialog.querySelector('form');
    form.autocomplete = 'off';
    const fields = form.querySelector('.relay-fields'), progress = form.querySelector('[role=status]');
    const {verified,username,method} = form.elements;
    const auth = form.querySelector('#relay-auth'), secrets = form.querySelector('#relay-secrets');
    const submit = form.querySelector('[type=submit]');
    const active = () => !ctx.signal.aborted && dialog.open && form.isConnected;
    function syncSudo() {
      const sudo = form.elements.sudoPassword;
      if (!sudo) return;
      const root = username.value.trim() === 'root';
      if (root) sudo.value = '';
      sudo.disabled = sudo.closest('.field').hidden = root;
    }
    function renderSecrets() {
      clearSecrets(secrets);
      auth.hidden = username.disabled = submit.disabled = !verified.checked;
      if (!verified.checked) return;
      secrets.innerHTML = secretFields(method.value);
      AWGFields.bind(secrets);
      if (form.elements.privateKey) form.elements.privateKey.inp.autocomplete = 'off';
      syncSudo();
    }
    username.addEventListener('input', syncSudo);
    verified.addEventListener('change', renderSecrets);
    method.addEventListener('change', renderSecrets);
    renderSecrets();
    const onPageHide = () => {
      cleanup();
      if (active()) dialog.close();
    };
    const cleanup = () => {
      clearSecrets(secrets);
      window.removeEventListener('pagehide',onPageHide);
      dialog.removeEventListener('close',cleanup);
      ctx.signal.removeEventListener('abort',cleanup);
    };
    window.addEventListener('pagehide',onPageHide);
    dialog.addEventListener('close',cleanup);
    ctx.signal.addEventListener('abort',cleanup);
    if (back) form.querySelector('#relay-back').addEventListener('click', () => {
      cleanup();
      back();
    });
    verified.focus({preventScroll:true});
  }

  function mount(ctx) {
    const root = ctx.view.querySelector('#relay-settings');
    if (!ctx.admin || !root) return;
    const {signal,esc,icon} = ctx;
    const dialog = document.querySelector('#modal');
    root.innerHTML = `<div class="panel-head"><div><h2 id="relay-title">Relay · Amnezia Cascade</h2>
      <p>${tr('Установленные точки можно выбрать в профиле подключения клиента. Выданные профили не меняются.',
        'Select an installed relay in a client’s connection profile. Existing profiles stay unchanged.')}</p></div>
      <button type="button" class="button" id="relay-add" aria-haspopup="dialog" disabled>${icon('plus')}${tr('Добавить Relay','Add relay')}</button></div>
      <div id="relay-list"></div><div role="status" class="help"></div><div class="form-error" role="alert"></div>
      <button type="button" id="relay-retry" class="text-link" hidden>${tr('Повторить','Retry')}</button>`;
    const add = root.querySelector('#relay-add'), retry = root.querySelector('#relay-retry');
    const list = root.querySelector('#relay-list'), status = root.querySelector('[role=status]'), alert = root.querySelector('[role=alert]');
    if (location.protocol !== 'https:') {
      add.hidden = true;
      status.textContent = tr('Для управления Relay откройте панель по HTTPS.','Open the panel over HTTPS to manage relays.');
      return;
    }
    const labels = {
      create:tr('Установить Relay','Install relay'), check:tr('Проверить','Check'), apply:tr('Применить повторно','Reapply'),
      remove:tr('Удалить','Remove'), forget:tr('Забыть в панели','Forget in panel')
    };
    const failedRemoval = new Set();
    let data, busy = false;
    signal.addEventListener('abort', () => {
      if (dialog.open && dialog.querySelector('.relay-fields')) dialog.close();
    }, {once:true});

    function row(relay) {
      const pending = relay.state === 'pending';
      const stale = relay.targetPort !== data.targetPort;
      const state = stale ? tr('Порт AWG изменился','AWG port changed')
        : pending ? tr('Нужна проверка','Check required') : tr('Установлен','Installed');
      const button = action => `<button type="button" class="button secondary" aria-haspopup="dialog"
        data-relay="${action}" aria-label="${labels[action]} · ${esc(relay.name)}">${labels[action]}</button>`;
      return `<article class="relay-row" data-id="${esc(relay.id)}">
        <div class="relay-info">
          <h3>${esc(relay.name)} <span class="relay-state${pending || stale?' pending':''}">${state}</span></h3>
          <div class="relay-route">UDP · ${route(relay,esc)}</div>
          <small>SSH · ${esc(relay.username)}@${esc(relay.sshHost)}:${esc(relay.sshPort)}</small>
        </div><div class="button-row">
          ${button('check')}${stale?'':button('apply')}${button('remove')}
          ${pending || failedRemoval.has(relay.id) ? button('forget') : ''}
        </div></article>`;
    }

    async function load() {
      if (signal.aborted) return;
      busy = list.inert = add.disabled = retry.hidden = true;
      alert.textContent = '';
      status.textContent = tr('Загружаем Relay…','Loading relays…');
      try {
        const next = await ctx.api(path,'GET',undefined,AbortSignal.any([signal,AbortSignal.timeout(10000)]));
        if (signal.aborted) return;
        if (!Array.isArray(next?.relays) || !next.targetPort) throw new Error(error('relay_unavailable'));
        data = next;
        list.innerHTML = data.relays.map(row).join('');
        status.textContent = data.relays.length ? '' : tr('Пока нет точек Relay.','No relays yet.');
        list.inert = add.disabled = false;
      } catch (e) {
        if (signal.aborted) return;
        status.textContent = '';
        alert.textContent = e.name === 'TimeoutError' ? error('relay_unavailable') : e.message;
        retry.hidden = false;
      } finally { busy = false; }
    }

    function setup(defaults) {
      ctx.showModal(tr('Добавить Relay','Add relay'),tr('Нужен отдельный Linux-сервер с systemd, nftables, iproute2 и Python 3.8+. Для получения отпечатка SSH пароль или ключ не нужны.',
        'Use a separate Linux host with systemd, nftables, iproute2 and Python 3.8+. Getting the SSH fingerprint requires no password or private key.'), setupFields(defaults,esc), async form => {
        const relay = settings(form, defaults.targetPort);
        const {sshHost,sshPort} = relay;
        const progress = form.querySelector('[role=status]'), fields = form.querySelector('.relay-fields');
        fields.inert = true;
        progress.textContent = tr('Получаем отпечаток…','Getting the fingerprint…');
        try {
          const response = await ctx.api(path+'/fingerprint','POST',{sshHost,sshPort},signal);
          if (signal.aborted || !dialog.open || !form.isConnected) return false;
          if (!/^SHA256:[a-zA-Z0-9+/]{43}$/.test(response?.fingerprint)) throw new Error(error());
          relay.fingerprint = response.fingerprint;
          authorize('create',relay);
        } finally {
          fields.inert = false;
          progress.textContent = '';
        }
        return false;
      },tr('Получить отпечаток','Get fingerprint'));
      dialog.scrollTop = 0;
      dialog.querySelector('#relay-name').focus({preventScroll:true});
    }

    async function perform(action, relay, body) {
      if (busy || signal.aborted) return false;
      const create = action === 'create';
      const url = create ? path : `${path}/${encodeURIComponent(relay.id)}/${action}`;
      busy = list.inert = add.disabled = true;
      status.textContent = tr('Выполняем операцию…','Working…');
      try {
        const response = await ctx.api(url,'POST',body,signal);
        if (signal.aborted) return;
        const state = create ? response?.relay?.state : response?.state;
        const result = {
          active:action === 'check' ? tr('Relay активен','Relay is active') : tr('Relay установлен','Relay installed'),
          pending:tr('Проверьте состояние Relay','Check the relay status'),
          missing:tr('Правила Relay отсутствуют','Relay rules are missing'),
          inactive:tr('Relay неактивен','Relay is inactive'),
          removed:tr('Relay удалён','Relay removed')
        };
        if (action === 'forget') {
          if (state !== 'forgotten') throw new Error(error());
          ctx.toast(tr('Запись удалена из панели','Relay forgotten in panel'));
        } else {
          if (!Object.hasOwn(result,state)) throw new Error(error());
          const port = create ? response.relay.port : response.port;
          const details = state === 'active' && port ? ` · UDP ${port}` : '';
          ctx.toast(`${relay.name} · ${result[state]}${details}`, !['active','removed'].includes(state));
        }
        failedRemoval.delete(relay.id);
      } catch (e) {
        if (action === 'remove') failedRemoval.add(relay.id);
        throw e;
      } finally {
        // Even a failed installation can leave a pending record on the server.
        await load();
      }
    }

    function authorize(action, relay) {
      if (action === 'forget') {
        if (relay.state !== 'pending' && !failedRemoval.has(relay.id)) return;
        ctx.showModal(tr('Забыть Relay в панели?','Forget relay in panel?'), relay.name,
          `<div class="relay-fields notice relay-warning">${tr('Панель удалит только запись. Правила пересылки останутся на сервере Relay. Их придётся удалить вручную.',
            'Only the panel entry will be deleted. Forwarding rules will remain on the relay server. Remove them manually.')}</div>`,
          () => perform(action,relay,{}), labels.forget, true);
        return;
      }
      const create = action === 'create';
      authorization(ctx,dialog,relay,action,labels[action],
        auth => perform(action,relay,create ? {...relay,...auth} : auth), create ? () => setup(relay) : null);
    }

    list.addEventListener('click', event => {
      const button = event.target.closest('[data-relay]');
      if (!button || dialog.open || busy || signal.aborted) return;
      const relay = data.relays.find(item => item.id === button.closest('.relay-row').dataset.id);
      if (relay) authorize(button.dataset.relay, relay);
    });
    add.addEventListener('click', () => {
      if (!dialog.open && !busy && !signal.aborted) setup({targetIP:data.targetHost || data.targetIP,targetPort:data.targetPort});
    });
    retry.addEventListener('click',load);
    load();
  }

  window.AWGRelays = {mount, error, options, picker};
})();
