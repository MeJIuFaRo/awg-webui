import assert from 'node:assert/strict';
import {randomBytes} from 'node:crypto';
import {readFileSync} from 'node:fs';
import test from 'node:test';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';
import {inflateSync} from 'node:zlib';

const script = readFileSync(new URL('../web/native-admin.js', import.meta.url), 'utf8');
const container = 'amnezia-awg2';
const template = {
  format_version: 1, description: 'Панель', hostName: 'vpn.example.org', dns1: '10.8.1.1', defaultContainer: container,
  containers: [{container, awg: {port: '51820', protocol_version: '3.1', subnet_address: '10.8.1.1', H1: '1'}}]
};

function fixture({admin = true, protocol = 'https:', config = template} = {}) {
  class Element extends EventTarget {
    isConnected = true;
    children = new Map();
    attrs = new Map();
    files = [];
    value = '';
    hidden = false;
    textContent = '';
    innerHTML = '';
    querySelector(selector) {
      if (!this.children.has(selector)) this.children.set(selector, new Element());
      return this.children.get(selector);
    }
    setAttribute(name, value) { this.attrs.set(name, value); }
    removeAttribute(name) { if (name === 'src') this.src = undefined; this.attrs.delete(name); }
    insertAdjacentHTML(_, html) { this.innerHTML += html; }
    replaceChildren() { this.children.clear(); }
    focus() { document.activeElement = this; }
    click() { this.dispatchEvent(new Event('click')); }
    remove() { this.isConnected = false; }
  }
  const requests = [], frames = [], downloads = [], revoked = [], blobs = new Map();
  const view = new Element(), root = view.querySelector('#native-admin-settings'), dialog = new Element();
  const page = new AbortController();
  let form, submit, sequence = 0;
  dialog.close = () => {
    dialog.open = form.isConnected = false;
    dialog.dispatchEvent(new Event('close'));
  };
  const document = {
    querySelector: () => dialog,
    body: {append() {}},
    createElement() {
      const link = new Element();
      link.addEventListener('click', () => downloads.push({url: link.href, name: link.download, blob: blobs.get(link.href)}));
      return link;
    }
  };
  const window = Object.assign(new EventTarget(), {
    AWGI18n: {tr: (_, en) => en}, AWGFields: {bind() {}},
    AWGQRCode: {dataURL(frame) { frames.push(frame); return 'data:image/png;base64,AA=='; }}
  });
  const URL = {
    createObjectURL(blob) { const url = `blob:${++sequence}`; blobs.set(url, blob); return url; },
    revokeObjectURL(url) { revoked.push(url); blobs.delete(url); }
  };
  runInNewContext(script, {
    window, document, URL, location: {protocol}, AbortSignal, atob, btoa, Blob, CompressionStream, Response, TextEncoder,
    setTimeout() {}
  });
  const field = name => form.querySelector('#native-admin-' + name);
  window.AWGNativeAdmin.mount({
    view, admin, signal: page.signal, icon: () => '', esc: String,
    api(path, method, body, signal) { requests.push({path, method, body, signal}); return {config}; },
    showModal(_title, description, html, action) {
      dialog.open = true;
      dialog.innerHTML = description + html;
      form = dialog.querySelector('#modal-form');
      dialog.form = form;
      submit = action;
      field('host').value = config.hostName;
      field('user').value = 'root';
      field('port').value = '22';
      field('name').value = config.description;
      field('method').value = 'password';
      field('link').hidden = field('qr').hidden = true;
    }
  });
  return {
    root, requests, frames, downloads, revoked, dialog, field, page, window,
    async open() { root.querySelector('#native-admin-create').click(); await settle(); },
    submit() { return submit(); },
    setMethod(value) {
      field('method').value = value;
      field('method').dispatchEvent(new Event('change'));
    }
  };
}

function unpack(packed) {
  const bytes = inflateSync(packed.subarray(4));
  assert.equal(packed.readUInt32BE(), bytes.length);
  return JSON.parse(bytes.toString('utf8'));
}

test('only a labelled client gets the admin badge, including after a rename and a live refresh', () => {
  const app = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
  const code = app.slice(app.indexOf('function adminProfileBadge('), app.indexOf('function peerLink('));
  const holder = {};
  const {peerName, syncPeerName} = runInNewContext(code + '\n({peerName, syncPeerName})', {
    tr: (_, en) => en, esc: s => s.replaceAll('<', '&lt;'), $: sel => sel === '.peer-name' ? holder : null
  });
  const client = {name: 'Admin [Android]', ip: '10.8.1.1', externalKey: true};
  assert.doesNotMatch(peerName(client), /peer-admin/);
  const renamed = {...client, name: 'Phone <1>', adminProfile: true};
  syncPeerName({}, renamed);
  assert.match(holder.outerHTML, /Phone &lt;1>/);
  assert.match(holder.outerHTML, /class="peer-admin"[^>]*>admin<\/span>/);
});

test('requires a panel administrator, HTTPS and a template with the documented AWG port type', async () => {
  const moderator = fixture({admin: false}), http = fixture({protocol: 'http:'});
  await Promise.all([moderator.open(), http.open()]);
  assert.equal(moderator.requests.length + http.requests.length, 0);
  assert.match(http.root.innerHTML, /Open the panel over HTTPS/);
  const wrongPort = fixture({config: {...template, containers: [{container, awg: {port: 51820}}]}});
  await wrongPort.open();
  assert.ok(!wrongPort.dialog.open);
  assert.match(wrongPort.root.querySelector('[role=alert]').textContent, /Could not load/);
});

test('creates an upstream-compatible full-access URL, .vpn, and multi-part QR only on request', async () => {
  const ui = fixture();
  await ui.open();
  assert.match(ui.dialog.innerHTML, /Removing protocols and services/);
  assert.equal(ui.field('host').value, 'vpn.example.org');
  assert.equal(ui.field('port').value, '22');
  assert.equal(ui.field('user').value, 'root');
  await assert.rejects(ui.submit(), /Confirm/);
  ui.field('confirm').checked = true;
  ui.field('host').value = 'https://vpn.example.org';
  await assert.rejects(ui.submit(), /DNS name/);
  const password = randomBytes(2600).toString('base64');
  ui.field('secret').value = password;
  ui.field('host').value = '203.0.113.8';
  ui.field('port').value = '2222';
  await ui.submit();
  assert.deepEqual(ui.requests.map(({path, method, body}) => [path, method, body]), [['/native-admin', 'GET', undefined]]);
  assert.equal(ui.field('secret').value, '');
  assert.equal(ui.field('link').value, '');
  assert.equal(ui.frames.length + ui.downloads.length, 0);
  ui.field('show-link').click();
  const link = ui.field('link').value;
  assert.match(link, /^vpn:\/\/[A-Za-z0-9_-]+$/);
  const payload = Buffer.from(link.slice(6), 'base64url');
  assert.deepEqual(unpack(payload), {...template, hostName: '203.0.113.8', userName: 'root', port: 2222, password});
  ui.field('save').click();
  assert.equal(ui.downloads[0].name, 'Панель.vpn');
  assert.equal(await ui.downloads[0].blob.text(), link);
  ui.field('show-qr').click();
  const count = Math.ceil(payload.length / 850), chunks = [];
  assert.ok(count > 1);
  for (let i = 0; i < count; i++) {
    if (i) ui.field('next').click();
    assert.match(ui.frames[i], /^[A-Za-z0-9_-]{1,1200}$/);
    const frame = Buffer.from(ui.frames[i], 'base64url');
    assert.equal(frame.readInt16BE(), 1984);
    assert.equal(frame[2], count);
    assert.equal(frame[3], i);
    assert.equal(frame.readUInt32BE(4), frame.length - 8);
    chunks.push(frame.subarray(8));
  }
  assert.deepEqual(Buffer.concat(chunks), payload);
  ui.field('save-qr').click();
  assert.match(ui.downloads[1].name, /\.png$/);
  const shown = ui.field('link'), qr = ui.field('qr').querySelector('img');
  ui.window.AWGNativeAdmin.close();
  assert.equal(shown.value, '');
  assert.equal(qr.src, undefined);
  assert.deepEqual(ui.revoked, [ui.downloads[0].url]);
  assert.equal(ui.dialog.open, false);
});

test('manages locally supplied key files, rejects encrypted and oversized inputs, and drops late reads', async () => {
  const ui = fixture(), waiting = fixture();
  await ui.open();
  ui.field('confirm').checked = true;
  const originalPassword = ui.field('secret');
  originalPassword.value = 'old password';
  ui.setMethod('file');
  assert.equal(originalPassword.value, '');
  const input = ui.field('secret');
  let reads = 0;
  input.files = [{size: 16 * 1024 + 1, text() { reads++; }}];
  await assert.rejects(ui.submit(), /16 KiB/);
  assert.equal(reads, 0);
  const key = Buffer.from('openssh-key-v1\0\0\0\0\x04none\0\0\0\x04none\0\0\0\0fixture').toString('base64');
  input.files = [new File(['-----BEGIN ENCRYPTED PRIVATE KEY-----\nZml4dHVyZQ==\n-----END ENCRYPTED PRIVATE KEY-----'], 'test.pem')];
  await assert.rejects(ui.submit(), /without a passphrase/);
  const keyText = `-----BEGIN OPENSSH PRIVATE KEY-----\n${key}\n-----END OPENSSH PRIVATE KEY-----\n`;
  input.files = [new File([keyText], 'test.key')];
  await ui.submit();
  ui.field('show-link').click();
  assert.equal(unpack(Buffer.from(ui.field('link').value.slice(6), 'base64url')).password, keyText);
  await waiting.open();
  waiting.field('confirm').checked = true;
  waiting.setMethod('file');
  let finish;
  waiting.field('secret').files = [{size: keyText.length, text: () => new Promise(resolve => { finish = resolve; })}];
  const pending = waiting.submit();
  waiting.page.abort();
  finish(keyText);
  await pending;
  assert.equal(waiting.dialog.open, false);
  assert.equal(waiting.frames.length + waiting.downloads.length, 0);
  assert.equal(waiting.requests.length, 1);
});
