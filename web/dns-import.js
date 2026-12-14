/* DNS list editor and one-time route import. */
(() => {
  'use strict';
  const list = {
    id: 'list', limit: 32, urlLabel: 'URL списка', example: 'hosts.txt',
    accept: '.txt,.list,.hosts,text/plain',
    format: 'По одной записи в строке\nads.example.com\n0.0.0.0 tracker.example.org\n||banner.example.net^'
  };
  const routes = {
    id: 'route', limit: 1, urlLabel: 'URL файла с маршрутами', example: 'routes.txt',
    accept: '.txt,.list,.conf,.json,text/plain,application/json',
    format: 'Домен и до 6 резолверов\nexample.com 1.1.1.1 8.8.8.8\n*.example.org tls://1.1.1.1'
  };

  function sources(spec, item, esc) {
    const {id, urlLabel, example, limit, accept, format} = spec;
    const editor = spec === list;
    return `
      <div class="field dns-import-source">
        <label for="${id}-source">Источник</label>
        <div class="dns-import-choice">
          <select id="${id}-source" name="source">
            <option value="url">URL</option>
            <option value="file">Файл</option>
            ${editor ? `<option value="text" ${item && !item.url ? 'selected' : ''}>Редактор</option>` : ''}
          </select>
          <sakuga-tooltip label="Примеры записей" text="${esc(format)}"></sakuga-tooltip>
        </div>
      </div>
      <div class="field source-url">
        <label for="${id}-url">${urlLabel}</label>
        <sakuga-input id="${id}-url" name="url" type="url" value="${esc(item?.url || '')}" placeholder="https://example.com/${example}" required></sakuga-input>
        <small>Публичная ссылка HTTP или HTTPS. Файл UTF-8 до ${limit} МиБ.</small>
      </div>
      <div class="field source-file" hidden>
        <sakuga-dropzone id="${id}-file" label="Выберите файл" accept="${accept}"></sakuga-dropzone>
        <small>Текстовый файл UTF-8 до ${limit} МиБ. Содержимое будет отправлено на сервер.</small>
      </div>
      ${editor ? `<div class="field source-text" hidden>
        <label for="list-text">Домены, hosts или правила AdGuard</label>
        <sakuga-input multiline id="list-text" name="text" placeholder="example.com&#10;ads.example.org"></sakuga-input>
        <small>${item ? 'Сохранённый текст недоступен для просмотра. Введите новый текст для замены или оставьте поле пустым, чтобы сохранить текущий список.' : 'По одной записи в строке.'}</small>
      </div>` : `<small class="help">Один маршрут на строку. Разделяйте домен и адреса пробелами или табуляцией. Комментарии начинайте с #. Также можно загрузить JSON-массив с полями domain и upstreams.</small>`}`;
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
    root.querySelector('.sub').textContent = 'или перетащите его сюда';
    reset.textContent = 'Убрать файл';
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
      zone.setAttribute('aria-label', file ? `Выбран файл ${file.name}. Выбрать другой файл` : label);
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
      error.textContent = 'Перетащите один текстовый файл.';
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
      if (!url) throw new Error('Укажите URL');
      return url === item?.url ? {} : {url};
    }
    if (data.get('source') === 'text') {
      const text = data.get('text');
      if (!item && !text.trim()) throw new Error('Введите список доменов');
      return text.trim() ? {text} : {};
    }
    const file = data.get('file');
    if (!file) throw new Error('Выберите файл');
    if (file.size > spec.limit * 1024 * 1024) throw new Error(`Файл больше ${spec.limit} МиБ`);
    let bytes;
    try { bytes = await file.arrayBuffer(); }
    catch { throw new Error('Не удалось прочитать файл. Выберите его заново.'); }
    if (!form.isConnected || !form.closest('dialog').open || new FormData(form).get('file') !== file) return null;
    let text;
    try { text = new TextDecoder('utf-8', {fatal: true}).decode(bytes); }
    catch { throw new Error('Сохраните файл в кодировке UTF-8'); }
    if (!text.trim()) throw new Error('Файл пуст');
    return {text};
  }

  function editList(item, {showModal, api, esc, motion, toast, onSaved}) {
    showModal(item ? 'Изменить список' : 'Добавить список', 'Поддерживаются URL, текстовый файл и ручной ввод.', `
      <div class="field">
        <label for="list-name">Название</label>
        <sakuga-input id="list-name" name="name" value="${esc(item?.name || '')}" maxlength="120" required placeholder="Например, Реклама"></sakuga-input>
      </div>
      ${sources(list, item, esc)}`, async form => {
      const name = form.elements.name.value.trim();
      if (!name) throw new Error('Укажите название списка');
      const source = await readSource(form, list, item);
      if (!source) return false;
      const data = item
        ? await api('/dns/lists/' + encodeURIComponent(item.id), 'PATCH', {name, ...source})
        : await api('/dns/lists', 'POST', {name, enabled: true, url: '', text: '', ...source});
      onSaved(data);
      toast(item ? 'Список сохранён' : 'Список добавлен');
    }, item ? 'Сохранить' : 'Добавить');
    setupSources(motion);
  }

  function importRoutes({showModal, api, esc, motion, toast, onSaved}) {
    showModal('Импорт маршрутов DNS',
      'Новые маршруты добавятся в конец списка. Всего можно сохранить до 256 маршрутов. Если домен повторяется, импорт отменится целиком.',
      sources(routes, null, esc), async form => {
        const source = await readSource(form, routes);
        if (!source) return false;
        onSaved(await api('/dns/rules/import', 'POST', source));
        toast('Маршруты импортированы');
      }, 'Импортировать');
    setupSources(motion);
  }

  window.AWGDNSImport = {editList, importRoutes};
})();
