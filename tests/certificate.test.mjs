import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const scripts = ['fields','certificate'].map(name =>
  readFileSync(new URL('../web/' + name + '.js', import.meta.url), 'utf8'));
const auto = {mode:'auto', host:'panel.example'};
const manual = {...auto, mode:'manual', fingerprint:'ab'.repeat(32)};

function panel({admin=true, protocol='https:', english=false} = {}) {
  class Element extends EventTarget {
    children = new Map();
    part = new Set();
    isConnected = true;
    querySelector(selector) {
      if (!this.children.has(selector)) this.children.set(selector, new Element());
      return this.children.get(selector);
    }
    querySelectorAll() { return []; }
    getAttribute(name) { return this[name]; }
    setAttribute(name, value) { this[name] = value; }
    toggleAttribute(name, value) { this[name] = value; }
    closest(selector) { return selector === 'form' ? form : dialog; }
    remove() {}
    focus() { this.focused = true; }
    click() { this.dispatchEvent(new Event('click')); }
    close() {
      this.open = form.isConnected = false;
      this.dispatchEvent(new Event('close'));
    }
  }
  class FormData extends Map {
    constructor(form) {
      super();
      form.dispatchEvent(Object.assign(new Event('formdata'), {formData:this}));
    }
  }
  const view = new Element(), dialog = new Element(), page = new AbortController();
  const root = view.querySelector('#certificate-settings');
  const action = name => root.querySelector(`[data-action="${name}-certificate"]`);
  for (const name of ['upload','auto']) action(name).shadowRoot = new Element();
  const requests = [], timers = [];
  let form, submit, refreshes = 0;
  const window = {AWGI18n:{tr:(ru,en) => english ? en : ru}, AWGMotion:{result(){}}};
  const context = {
    window, AbortSignal, FormData, location:{protocol}, document:{querySelector:() => dialog},
    setTimeout(fn) { timers.push(fn); return fn; },
    clearTimeout(fn) { if (timers.includes(fn)) timers.splice(timers.indexOf(fn),1); }
  };
  for (const source of scripts) runInNewContext(source, context);
  context.AWGFields = window.AWGFields;
  window.AWGCertificate.mount({
    view, admin, signal:page.signal, icon:() => '',
    api:(path,method,body,signal) => new Promise((resolve,reject) => requests.push({path,method,body,signal,resolve,reject})),
    refreshStatus:() => refreshes++,
    showModal(title,description,content,callback) {
      dialog.open = true;
      dialog.innerHTML = title + description + content;
      form = new Element();
      submit = callback;
      dialog.children.clear();
      for (const selector of ['#certificate-file','#private-key-file']) {
        const drop = dialog.querySelector(selector);
        drop.shadowRoot = new Element();
        drop.parentElement = new Element();
        form.children.set(selector, drop);
      }
    }
  });
  const field = name => dialog.querySelector('#' + name + '-file').shadowRoot;
  return {
    requests, root, action, dialog, field, page, timers, error:window.AWGCertificate.error,
    tick:() => timers.shift()(), get refreshes() { return refreshes; },
    mode:root.querySelector('[role=status]'), alert:root.querySelector('[role=alert]'),
    async reply(data) { requests.at(-1).resolve(data); await settle(); },
    choose(name, file) {
      const input = field(name).querySelector('input[type=file]');
      input.files = [file];
      input.dispatchEvent(new Event('change'));
      input.files = [];
    },
    values:() => new FormData(form),
    async submit() { if (await submit(form) !== false) dialog.close(); }
  };
}

test('certificate management requires an administrator and an HTTPS page', () => {
  const moderator = panel({admin:false}), http = panel({protocol:'http:'});
  assert.equal(moderator.requests.length + http.requests.length, 0);
  assert.equal(moderator.root.innerHTML, undefined);
  assert.match(http.root.innerHTML, /HTTPS/);
  assert.doesNotMatch(http.root.innerHTML, /sakuga-button/);
});

test('one upload, transient proxy outage, real status refresh and confirmed return to automatic mode', async () => {
  const ui = panel();
  assert.equal(ui.requests[0].path,'/settings/certificate');
  await ui.reply(auto);
  assert.equal(ui.action('auto').hidden,true);
  ui.action('upload').click();
  assert.match(ui.dialog.innerHTML,/panel\.example/);
  assert.match(ui.dialog.innerHTML,/>Сертификат сервера</);
  assert.match(ui.dialog.innerHTML,/промежуточные сертификаты.*в тот же файл после сертификата сервера/);
  assert.match(ui.dialog.innerHTML,/Имя и IP-адрес не проверяются/);
  assert.match(ui.dialog.innerHTML,/браузер может показать предупреждение/);
  ui.choose('certificate', new File(['chain'], 'fullchain.crt'));
  const key = new File(['key contents'], 'secret.key');
  ui.field('private-key').querySelector('.zone').dispatchEvent(Object.assign(new Event('drop'), {dataTransfer:{files:[key]}}));
  assert.equal(ui.requests.length,1);
  assert.equal(ui.values().get('privateKey'),key);
  const saving = ui.submit();
  await settle();
  assert.deepEqual({...ui.requests.at(-1).body},{certificate:'chain', privateKey:'key contents'});
  assert.doesNotMatch(ui.dialog.innerHTML, /key contents/);
  await ui.reply({...manual,pending:true});
  await saving;
  assert.equal(ui.values().size,0);
  assert.equal(ui.action('upload').hidden,true);
  ui.tick();
  ui.requests.at(-1).reject(new Error('offline'));
  await settle();
  ui.tick();
  await ui.reply(manual);
  assert.equal(ui.refreshes,1);
  assert.equal(ui.action('auto').hidden,false);
  assert.equal(ui.action('upload').querySelector('span').textContent,'Заменить сертификат');
  assert.equal(ui.root.querySelector('details').querySelector('code').textContent,manual.fingerprint);
  ui.action('auto').click();
  assert.doesNotMatch(ui.dialog.innerHTML,/sakuga-dropzone/);
  assert.equal(ui.requests.at(-1).method,'GET');
  const restore = ui.submit();
  assert.equal(ui.requests.at(-1).body,undefined);
  await ui.reply({...auto,pending:true});
  await restore;
  ui.tick();
  await ui.reply(auto);
  assert.equal(ui.refreshes,2);
  assert.equal(ui.timers.length,0);
  assert.deepEqual(ui.requests.map(r=>r.method),['GET','PUT','GET','GET','DELETE','GET']);
});

test('missing and oversized files are rejected before reading, changed and closed selections are discarded', async () => {
  const ui = panel({english:true});
  await ui.reply(manual);
  ui.action('upload').click();
  assert.match(ui.dialog.innerHTML,/does not check the name or IP address/);
  assert.match(ui.dialog.innerHTML,/browser warning/);
  await assert.rejects(ui.submit(),/certificate/);
  const chain = new File(['chain'], 'chain.pem');
  ui.choose('certificate',chain);
  await assert.rejects(ui.submit(),/private key/);
  let reads = 0;
  const large = size => ({size, text(){reads++;}});
  ui.choose('private-key',large(32*1024+1));
  await assert.rejects(ui.submit(),/32 KiB/);
  ui.choose('private-key',large(32*1024));
  ui.choose('certificate',large(128*1024+1));
  await assert.rejects(ui.submit(),/128 KiB/);
  assert.equal(reads,0);
  ui.choose('certificate',chain);
  ui.choose('private-key',new File(['first'], 'first.pem'));
  const changed = ui.submit();
  ui.field('private-key').querySelector('.reset').click();
  await changed;
  assert.equal(ui.dialog.open,true);
  ui.choose('private-key',new File(['second'], 'second.pem'));
  const closed = ui.submit();
  ui.page.abort();
  await closed;
  assert.equal(ui.dialog.open,false);
  assert.equal(ui.requests.length,1);
});

test('certificate errors distinguish PEM format, key mismatch, validity dates and size in both languages', () => {
  const ru = panel({admin:false}), en = panel({admin:false,english:true});
  for (const [code,russian,english] of [
    ['invalid_certificate', /сертификат в формате PEM/, /PEM certificate/],
    ['invalid_chain', /файл сертификата.*PEM/, /certificate file.*PEM/],
    ['invalid_key', /ключ.*без пароля/, /unencrypted PEM private key/],
    ['key_mismatch', /не соответствует/, /does not match/],
    ['invalid_dates', /просрочен/, /expired/],
    ['too_large', /128 КиБ.*32 КиБ/, /128 KiB.*32 KiB/]
  ]) {
    assert.match(ru.error(code),russian);
    assert.match(en.error(code),english);
  }
});

test('a rollback displays the previous mode and stops polling, leaving the page also stops polling', async () => {
  const ui = panel({english:true});
  await ui.reply({...manual,pending:true});
  ui.tick();
  await ui.reply({...auto,error:'apply_failed'});
  assert.match(ui.alert.textContent,/previous mode/);
  assert.equal(ui.mode.textContent,'Automatic');
  assert.equal(ui.timers.length,0);
  assert.doesNotMatch(ui.error('unrecognized server detail'),/unrecognized server detail/);
  const next = panel();
  await next.reply({...auto,pending:true});
  next.page.abort();
  assert.equal(next.timers.length,0);
});

test('a timed-out upload leaves the dialog usable and does not report success', async () => {
  const ui = panel();
  await ui.reply(auto);
  ui.action('upload').click();
  ui.choose('certificate',new File(['chain'], 'chain.pem'));
  ui.choose('private-key',new File(['key contents'], 'secret.key'));
  const submit = ui.submit();
  await settle();
  ui.requests.at(-1).reject(new DOMException('timeout', 'TimeoutError'));
  await assert.rejects(submit,/Сервер не ответил/);
  assert.equal(ui.dialog.open,true);
  assert.equal(ui.action('upload').disabled,false);
  assert.equal(ui.refreshes,0);
  ui.dialog.close();
  assert.equal(ui.values().size,0);
});
