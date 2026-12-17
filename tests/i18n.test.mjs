import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

const scripts = ['i18n', 'errors'].map(name =>
  readFileSync(new URL('../web/' + name + '.js', import.meta.url), 'utf8'));

function panel(lang, storage = new Map()) {
  const root = {lang};
  const sandbox = {document: {documentElement: root}, window: {}, localStorage: {
    getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value)
  }};
  for (const script of scripts) runInNewContext(script, sandbox);
  return {root, ui: sandbox.window.AWGI18n};
}

test('sign-in uses the installation default, ignoring old browser settings', () => {
  const storage = new Map([['awg-language', 'RU']]);
  const {ui, root} = panel('en', storage);
  assert.equal(ui.defaultLanguage, 'EN');
  assert.equal(ui.locale(), 'en-US');
  assert.equal(ui.tr('Обзор','Overview'), 'Overview');
  assert.equal(ui.select('FR'), false);
  assert.equal(ui.select('RU'), true);
  assert.equal(root.lang, 'ru');
  assert.equal(ui.locale(), 'ru-RU');
  assert.equal(ui.tr('Обзор','Overview'), 'Обзор');
  assert.equal(ui.select('RU'), false);
  assert.equal(panel('en', storage).ui.language, 'EN');
  assert.equal(ui.select(''), true);
  assert.equal(root.lang, 'en');
  assert.equal(storage.get('awg-language'), 'RU');
  assert.equal(panel('ru', storage).ui.language, 'RU');
});

test('each session selects its own preference, including explicit choices matching the default', async () => {
  const {ui, root} = panel('ru', null);
  const writes = [];
  function signIn(initial) {
    const preference = ui.preference(initial, lang => writes.push(lang), ui.select, assert.fail);
    ui.select(preference.value);
    return preference;
  }
  const first = signIn('EN');
  assert.equal(root.lang, 'en');
  await first.change('RU');
  assert.equal(root.lang, 'ru');
  await first.change('');
  assert.equal(first.value, '');
  assert.equal(root.lang, 'ru');
  await first.change('EN');
  const second = signIn();
  assert.equal(root.lang, 'ru');
  await second.change('invalid');
  assert.equal(second.value, '');
  assert.deepEqual(writes, ['RU', '', 'EN']);
  signIn(first.value);
  assert.equal(root.lang, 'en');
});

test('rapid choices are persisted in order and a failed save restores the last confirmed language', async () => {
  const {ui} = panel('en');
  const pending = [], errors = [];
  const choice = ui.preference('', language => new Promise((resolve, reject) => {
    pending.push({language, resolve, reject});
  }), ui.select, error => errors.push(error.message));
  const finished = choice.change('RU');
  await choice.change('EN');
  assert.equal(ui.language, 'EN');
  assert.equal(pending.length, 1);
  assert.equal(choice.saving, true);
  pending[0].resolve();
  await new Promise(setImmediate);
  assert.deepEqual(pending.map(task => task.language), ['RU', 'EN']);
  pending[1].reject(new Error('save failed'));
  await finished;
  assert.equal(choice.saving, false);
  assert.equal(choice.value, 'RU');
  assert.equal(ui.language, 'RU');
  assert.deepEqual(errors, ['save failed']);
});

test('API messages follow the current language and unknown text stays intact', () => {
  const {ui} = panel('en');
  const login = 'Неверный логин или пароль';
  assert.equal(ui.error(login), 'Incorrect username or password');
  assert.equal(ui.error('импортируемое правило 17: некорректное доменное имя'), 'Import rule 17: invalid domain name');
  assert.equal(ui.error('Телефон 17'), 'Телефон 17');
  ui.select('RU');
  assert.equal(ui.error(login), login);
});
