/* DNS list editor and one-time route import. */
(() => {
  'use strict';
  const tr = window.AWGI18n?.tr ?? (ru => ru);
  const list = {
    id: 'list', limit: 32, urlLabel: ['URL списка', 'List URL'], example: 'hosts.txt',
    accept: '.txt,.list,.hosts,text/plain',
    formatLabel: ['По одной записи в строке', 'One entry per line'],
    format: 'ads.example.com\n0.0.0.0 tracker.example.org\n||banner.example.net^'
  };
  const routes = {
    id: 'route', limit: 1, urlLabel: ['URL файла с маршрутами', 'Route file URL'], example: 'routes.txt',
    accept: '.txt,.list,.conf,.json,text/plain,application/json',
    formatLabel: ['Домен и до 6 резолверов', 'Domain and up to 6 resolvers'],
    format: 'example.com 1.1.1.1 8.8.8.8\n*.example.org tls://1.1.1.1'
  };

  function sources(spec, item, esc) {
    const {id, urlLabel, example, limit, accept, formatLabel, format} = spec;
    const editor = spec === list;
    return `
      <div class="field dns-import-source">
        <label for="${id}-source">${tr('Источник','Source')}</label>
        <div class="dns-import-choice">
          <select id="${id}-source" name="source">
            <option value="url">URL</option>
            <option value="file">${tr('Файл','File')}</option>
            ${editor ? `<option value="text" ${item && !item.url ? 'selected' : ''}>${tr('Редактор','Text editor')}</option>` : ''}
          </select>
          <sakuga-tooltip label="${tr('Примеры записей','Example entries')}" text="${esc(tr(...formatLabel) + '\n' + format)}"></sakuga-tooltip>
        </div>
      </div>
      <div class="field source-url">
        <label for="${id}-url">${tr(...urlLabel)}</label>
        <sakuga-input id="${id}-url" name="url" type="url" value="${esc(item?.url || '')}" placeholder="https://example.com/${example}" required></sakuga-input>
        <small>${tr(`Публичная ссылка HTTP или HTTPS. Файл UTF-8 до ${limit} МиБ.`,`Public HTTP or HTTPS URL. UTF-8 file up to ${limit} MiB.`)}</small>
      </div>
      <div class="field source-file" hidden>
        <sakuga-dropzone id="${id}-file" label="${tr('Выберите файл','Choose a file')}" accept="${accept}"></sakuga-dropzone>
        <small>${tr(`Текстовый файл UTF-8 до ${limit} МиБ. Содержимое будет отправлено на сервер.`,
          `UTF-8 text file up to ${limit} MiB. The contents will be sent to the server.`)}</small>
      </div>
      ${editor ? `<div class="field source-text" hidden>
        <label for="list-text">${tr('Домены, hosts или правила AdGuard','Domains, hosts entries, or AdGuard rules')}</label>
        <sakuga-input multiline id="list-text" name="text" placeholder="example.com&#10;ads.example.org"></sakuga-input>
        <small>${item
          ? tr('Сохранённый текст недоступен для просмотра. Введите новый текст для замены или оставьте поле пустым, чтобы сохранить текущий список.',
            'Enter new text to replace the saved list or leave this field blank to keep it. The saved text is hidden.')
          : tr('По одной записи в строке.','Enter one entry per line.')}</small>
      </div>` : `<small class="help">${tr('Один маршрут на строку. Разделяйте домен и адреса пробелами или табуляцией. Комментарии начинайте с #. Также можно загрузить JSON-массив с полями domain и upstreams.',
        'Use one route per line. Separate the domain and addresses with spaces or tabs. Start comments with #. You can also upload a JSON array with domain and upstreams fields.')}</small>`}`;
  }

  function setupSources(motion) {
    const form = document.querySelector('#modal-form');
    const dialog = form.closest('dialog');
    const select = form.elements.source;
    const error = form.querySelector('.form-error');
    const tip = form.querySelector('sakuga-tooltip');
    const drop = form.querySelector('sakuga-dropzone');
    const root = drop.shadowRoot;
    const zone = root.querySelector('.zone');
    const input = root.querySelector('input[type=file]');
    const reset = root.querySelector('.reset');
    const label = drop.getAttribute('label');

    function switchSource(event) {
      error.textContent = '';
      for (const option of select.options) {
        const field = form.querySelector('.source-' + option.value);
        field.hidden = option.value !== select.value;
        // Exclude the hidden URL from native validity checks and FormData.
        for (const control of field.querySelectorAll('sakuga-input')) control.disabled = field.hidden;
        if (event && !field.hidden) motion.enter(field);
      }
    }
    select.addEventListener('change', switchSource);
    switchSource();

    // A scrolled dialog may leave no space above the trigger. Keep the
    // vendor's own hover/focus state and mirror it for reduced-motion CSS.
    const trigger = tip.shadowRoot.querySelector('button');
    const bubble = tip.shadowRoot.querySelector('[role=tooltip]');
    function syncTip() {
      tip.toggleAttribute('data-open', tip.open);
      if (!tip.open) return;
      const bounds = dialog.getBoundingClientRect();
      const button = trigger.getBoundingClientRect();
      const above = button.top - bounds.top;
      const zoom = bounds.width / dialog.offsetWidth;
      tip.toggleAttribute('data-below', above < (bubble.offsetHeight + 20) * zoom && bounds.bottom - button.bottom > above);
    }
    let closeOnTap = false;
    trigger.addEventListener('pointerdown', event => {
      closeOnTap = event.pointerType === 'touch' && tip.open;
    });
    trigger.addEventListener('click', () => {
      if (closeOnTap) tip.hide();
      closeOnTap = false;
    });
    for (const event of ['pointerenter','pointerleave','focus','blur','click']) trigger.addEventListener(event, syncTip);
    function escapeTip(event) {
      if (event.key === 'Escape' && tip.open) {
        event.preventDefault();
        tip.hide();
        syncTip();
      }
    }
    dialog.addEventListener('keydown', escapeTip, true);

    root.querySelector('.demo-pill').remove();
    root.querySelector('.fname').textContent = '';
    root.querySelector('.impact-doc span').textContent = '';
    root.querySelector('.sub').textContent = tr('или перетащите его сюда','or drag it here');
    reset.textContent = tr('Убрать файл','Remove file');
    for (const name of ['lbl','sub','fname','reset','impact-doc','uploaded','idle-copy','chk']) {
      root.querySelector('.' + name).part.add(name);
    }
    input.tabIndex = -1;
    input.setAttribute('aria-hidden', 'true');
    // The vendor opens the picker for any Enter/Space inside the zone.
    reset.addEventListener('keydown', event => {
      if (event.key === 'Enter' || event.key === ' ') event.stopPropagation();
    });

    // Sakuga emits only a name and clears its input. Capture the actual File
    // before its picker and drop handlers run, including repeated selections.
    let file;
    function selectFile(next) {
      file = next;
      error.textContent = '';
      drop.toggleAttribute('data-selected', !!file);
      zone.setAttribute('aria-label', file
        ? tr(`Выбран файл ${file.name}. Выбрать другой файл`,`Selected file ${file.name}. Choose a different file`)
        : label);
    }
    input.addEventListener('change', () => {
      if (input.files.length) selectFile(input.files[0]);
    }, true);
    zone.addEventListener('drop', event => {
      const files = event.dataTransfer?.files;
      if (files?.length === 1) return selectFile(files[0]);
      // Suppress Sakuga's demo filename for links, text and empty drops.
      event.preventDefault();
      event.stopImmediatePropagation();
      drop.setHover(false);
      drop.reset();
      selectFile(null);
      error.textContent = tr('Перетащите один текстовый файл.','Drop one text file.');
      motion.result(error, true);
    }, true);
    reset.addEventListener('click', () => {
      selectFile(null);
      zone.focus();
    });
    form.addEventListener('formdata', event => {
      if (file && select.value === 'file') event.formData.set('file', file);
    });
    dialog.addEventListener('close', () => {
      file = null;
      dialog.removeEventListener('keydown', escapeTip, true);
      // The shared Sakuga clock retains registered back canvases.
      const canvas = root.querySelector('canvas.back');
      canvas.remove();
      canvas.width = canvas.height = 0;
    }, {once: true});
  }

  async function readSource(form, spec, item) {
    const data = new FormData(form);
    if (data.get('source') === 'url') {
      const url = data.get('url').trim();
      if (!url) throw new Error(tr('Укажите URL','Enter a URL'));
      return url === item?.url ? {} : {url};
    }
    if (data.get('source') === 'text') {
      const text = data.get('text');
      if (!item && !text.trim()) throw new Error(tr('Введите список доменов','Enter a list of domains'));
      return text.trim() ? {text} : {};
    }
    const file = data.get('file');
    if (!file) throw new Error(tr('Выберите файл','Choose a file'));
    if (file.size > spec.limit * 1024 * 1024) throw new Error(tr(`Файл больше ${spec.limit} МиБ`,`The file exceeds ${spec.limit} MiB`));
    let bytes;
    try { bytes = await file.arrayBuffer(); }
    catch { throw new Error(tr('Не удалось прочитать файл. Выберите его заново.','Could not read the file. Select it again.')); }
    if (!form.isConnected || !form.closest('dialog').open || new FormData(form).get('file') !== file) return null;
    let text;
    try { text = new TextDecoder('utf-8', {fatal: true}).decode(bytes); }
    catch { throw new Error(tr('Сохраните файл в кодировке UTF-8','Save the file with UTF-8 encoding')); }
    if (!text.trim()) throw new Error(tr('Файл пуст','The file is empty'));
    return {text};
  }

  function editList(item, {showModal, api, esc, motion, toast, onSaved}) {
    showModal(item ? tr('Изменить список','Edit list') : tr('Добавить список','Add list'),
      tr('Поддерживаются URL, текстовый файл и ручной ввод.','Use a URL, upload a text file, or enter the list manually.'), `
      <div class="field">
        <label for="list-name">${tr('Название','Name')}</label>
        <sakuga-input id="list-name" name="name" value="${esc(item?.name || '')}" maxlength="120" required placeholder="${tr('Например, Реклама','For example, Ads')}"></sakuga-input>
      </div>
      ${sources(list, item, esc)}`, async form => {
      const name = form.elements.name.value.trim();
      if (!name) throw new Error(tr('Укажите название списка','Enter a list name'));
      const source = await readSource(form, list, item);
      if (!source) return false;
      const data = item
        ? await api('/dns/lists/' + encodeURIComponent(item.id), 'PATCH', {name, ...source})
        : await api('/dns/lists', 'POST', {name, enabled: true, url: '', text: '', ...source});
      onSaved(data);
      toast(item ? tr('Список сохранён','List saved') : tr('Список добавлен','List added'));
    }, item ? tr('Сохранить','Save') : tr('Добавить','Add'));
    setupSources(motion);
  }

  function importRoutes({showModal, api, esc, motion, toast, onSaved}) {
    showModal(tr('Импорт маршрутов DNS','Import DNS routes'),
      tr('Новые маршруты добавятся в конец списка. Всего можно сохранить до 256 маршрутов. Если домен повторяется, импорт отменится целиком.',
        'New routes are added at the end of the list. You can save up to 256 routes. A duplicate domain cancels the entire import.'),
      sources(routes, null, esc), async form => {
        const source = await readSource(form, routes);
        if (!source) return false;
        onSaved(await api('/dns/rules/import', 'POST', source));
        toast(tr('Маршруты импортированы','Routes imported'));
      }, tr('Импортировать','Import'));
    setupSources(motion);
  }

  window.AWGDNSImport = {editList, importRoutes};
})();
