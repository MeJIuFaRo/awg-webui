import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/events.js',import.meta.url),'utf8');

// Model just the journal's scroll geometry and newest-first HTTP pages. A
// disappearing history button changes the scroll height independently of rows.
function journal(total, i18n, entries, composeProject) {
  const document = new EventTarget(), window = {AWGI18n:i18n}, controller = new AbortController();
  const state = {total, selection:false, calls:[]};
  document.getSelection = () => ({isCollapsed:!state.selection, containsNode:() => state.selection});
  const controls = new Map(), rows = [];
  function control(id) {
    if (!controls.has(id)) controls.set(id, Object.assign(new EventTarget(),{
      checked:true, parentElement:{hidden:true}, label:{}, setAttribute(){}, removeAttribute(){},
      querySelector() { return this.label; }
    }));
    return controls.get(id);
  }
  const root = {querySelector:s => control(s.slice('#event-'.length))};
  const view = {querySelector:s => s === '#event-auto' ? controls.get('auto') : root};
  const list = control('list'), feed = control('feed'), more = control('more');
  const height = () => more.parentElement.hidden ? 0 : 64;
  const rowHeight = 38;
  let scroll = 0;
  Object.defineProperties(feed, {
    clientHeight:{value:300},
    scrollHeight:{get:() => Math.max(300,height() + rows.length * rowHeight)},
    scrollTop:{get:() => scroll, set:n => { scroll = Math.max(0,Math.min(n,feed.scrollHeight - 300)); }}
  });
  Object.defineProperties(list, {
    childElementCount:{get:() => rows.length},
    firstElementChild:{get:() => rows[0]}, lastElementChild:{get:() => rows.at(-1)},
    innerHTML:{set:html => { rows.length = 0; list.insertAdjacentHTML('beforeend',html); }}
  });
  list.insertAdjacentHTML = (where,html) => {
    const items = [...html.matchAll(/<li data-id="(\d+)"[^>]*>[\s\S]*?<\/li>/g)].map(([markup,id]) => ({
      dataset:{id}, markup, querySelector:() => ({textContent:id}), remove() { rows.splice(rows.indexOf(this),1); }
    }));
    if (where === 'afterbegin') rows.unshift(...items);
    else rows.push(...items);
  };
  runInNewContext(source,{
    window,document,URLSearchParams,AbortSignal,AbortController,
    AWGFields:{bind(){}},AWGClock:{label:() => 'UTC',format:String},
    setTimeout(fn) {state.timer = fn; return fn;},
    clearTimeout(fn) {if (state.timer === fn) state.timer = null;}
  });
  const ctx = {
    view, head:() => '', icon:() => '', esc:String, signal:controller.signal, composeProject,
    async api(path,method) {
      state.calls.push({path,method});
      const query = new URL(path,'https://panel.test').searchParams;
      const end = query.has('before') ? Number(query.get('before')) - 1 : state.total;
      const count = Math.min(end,Number(query.get('limit')));
      const events = Array.from({length:count},(_,i) => ({
        id:end-i,time:end-i,service:'web',level:'INFO',message:'entry',...entries?.[end-i-1]
      }));
      return {events,more:end>count};
    }
  };
  const render = () => window.AWGEvents.render(ctx);
  render();
  return Object.assign(state,{
    view,more,feed,control,render,ids:() => rows.map(row => Number(row.dataset.id)),
    rowMarkup:() => rows.map(row => row.markup),
    y:id => height() + rows.findIndex(row => row.dataset.id === String(id))*rowHeight - scroll,
    atBottom:() => scroll === feed.scrollHeight - feed.clientHeight,
    scroll(top) { feed.scrollTop = top; feed.dispatchEvent(new Event('scroll')); },
    async click(id) { control(id).dispatchEvent(new Event('click')); await settle(); },
    close() { controller.abort(); }
  });
}

const range = (start,end) => Array.from({length:end-start+1},(_,i) => start+i);

test('older pages prepend in chronological order without moving visible rows',async () => {
  const log = journal(246);
  await settle();
  assert.ok(log.view.innerHTML.indexOf('id="event-more"') < log.view.innerHTML.indexOf('id="event-list"'));
  assert.deepEqual(log.ids(),range(147,246));
  assert.ok(log.atBottom());
  for (const [first,expected] of [[147,47],[47,1]]) {
    log.scroll(0);
    assert.ok(!log.timer);
    const y = log.y(first);
    await log.click('more');
    assert.deepEqual(log.calls.at(-1),{method:'GET',path:'/events?before=' + first + '&limit=100'});
    assert.deepEqual(log.ids(),range(expected,246));
    assert.equal(log.y(first),y);
  }
  assert.ok(log.more.parentElement.hidden);
  log.total += 5;
  await log.click('refresh');
  assert.deepEqual(log.ids(),range(1,251));
  assert.ok(log.atBottom());
  log.close();
  assert.ok(!log.timer);
});

test('polling follows the bottom but respects scrolling and copying during a request',async () => {
  const log = journal(150);
  await settle();
  log.total = 155;
  log.timer();
  log.scroll(80);
  await settle();
  assert.equal(log.feed.scrollTop,80);
  assert.deepEqual(log.ids(),range(51,150));
  log.scroll(log.feed.scrollHeight);
  log.selection = true;
  const requests = log.calls.length;
  log.timer();
  assert.equal(log.calls.length,requests);
  log.selection = false;
  log.timer();
  await settle();
  assert.deepEqual(log.ids(),range(51,155));
  assert.ok(log.atBottom());
  // No overlap after a long pause. A new complete page avoids a hole.
  log.total = 301;
  log.timer();
  await settle();
  assert.deepEqual(log.ids(),range(202,301));
  assert.ok(log.atBottom());
  log.close();
});

test('switching languages re-renders journal labels and preserves disabled auto-refresh',async () => {
  let english = false;
  const log = journal(150,{
    tr:(ru,en) => english ? en : ru,
    locale:() => english ? 'en-US' : 'ru-RU'
  });
  await settle();
  assert.match(log.view.innerHTML,/aria-label="Журнал событий"/);
  const auto = log.control('auto');
  auto.checked = false;
  auto.dispatchEvent(new Event('change'));
  english = true;
  log.render();
  await settle();
  assert.match(log.view.innerHTML,/aria-label="Event log"/);
  assert.match(log.view.innerHTML,/id="event-auto" aria-label="Auto-refresh"\s*>/);
  assert.equal(auto.label.textContent,'Auto-refresh');
  assert.equal(log.control('count').textContent,'Showing 100');
  assert.ok(!log.timer);
  log.close();
});

test('journal renders container names for stored service keys and preserves the log messages', async t => {
  const containers = [
    ['edge','awg-webui-edge-1'], ['web','awg-webui-web-1'], ['warp','awg-webui-warp-1'],
    ['events','awg-webui-events-1'], ['updater','awg-webui-updater-1'], ['awg','amnezia-awg2'], ['unbound','amnezia-dns']
  ];
  const entries = containers.map(([service]) => ({service,message:`Existing message from ${service}`}));
  const log = journal(entries.length,undefined,entries);
  t.after(log.close);
  await settle();
  const rows = log.rowMarkup();
  assert.equal(rows.length,entries.length);
  for (const [i,[,name]] of containers.entries()) {
    assert.match(rows[i],new RegExp(`<strong[^>]*>${name}</strong>`));
    assert.match(rows[i],new RegExp(`<span class="event-message"[^>]*>${entries[i].message}</span>`));
  }
});

test('a custom Compose project changes generated names only', async t => {
  const entries = ['edge','updater','awg','unbound','legacy'].map(service => ({service}));
  const log = journal(entries.length,undefined,entries,'test-panel');
  t.after(log.close);
  await settle();
  const names = log.rowMarkup().map(row => row.match(/<strong>([^<]+)<\/strong>/)[1]);
  assert.deepEqual(names,['test-panel-edge-1','test-panel-updater-1','amnezia-awg2','amnezia-dns','legacy']);
});

async function settingsDialog(t, {section, language, status, form, mount, FormData}) {
  const controller = new AbortController();
  t.after(() => controller.abort());
  const document = {querySelector:selector => selector === '#modal-form' ? form : dialog};
  const dialog = Object.assign(new EventTarget(),{querySelector:selector => selector === 'form' ? form : null});
  const settingsButton = () => Object.assign(new EventTarget(),{
    shadowRoot:{querySelector:() => ({setAttribute(){}})}, setAttribute(){}, removeAttribute(){}
  });
  const buttons = {'#settings-time':settingsButton(),'#settings-logging':settingsButton()};
  const requests = [];
  let submit, openError;
  const window = {AWGI18n:{tr:(ru,en) => language === 'en' ? en : ru}};
  runInNewContext(source,{
    window,document,AbortController,AbortSignal,FormData,
    AWGClock:{format:String,now:() => 0,label:() => status.timeZone},
    Intl:{supportedValuesOf:() => ['Europe/Berlin','Asia/Tokyo']},
    setInterval(){},clearInterval(){},setTimeout(){},clearTimeout(){}
  });
  window.AWGEvents.settings({
    view:{querySelector:() => ({querySelector:selector => buttons[selector]})},admin:true,
    signal:controller.signal,esc:String,icon:() => '',applyClock(){},toast(){},
    reportError(error) {openError = error;},
    async api(path,method,payload) {
      if(method === 'PUT') requests.push({path,body:{...payload}});
      return status;
    },
    showModal(_title,_description,markup,onSubmit) {
      mount(markup);
      submit = () => onSubmit(form);
    }
  });
  buttons['#settings-' + section].dispatchEvent(new Event('click'));
  await settle();
  if(openError) throw openError;
  assert.equal(typeof submit,'function');
  return {requests,submit};
}

async function timeSettings(t, {timeZone='Europe/Moscow', useDefaultTimeZone=true, language='ru'} = {}) {
  const status = {defaultTimeZone:'Europe/Moscow',timeZone,useDefaultTimeZone,ntpEnabled:true,ntpServer:'time.cloudflare.com'};
  const controls = new Map();
  const control = key => {
    if (!controls.has(key)) controls.set(key,Object.assign(new EventTarget(),{parentElement:{}}));
    return controls.get(key);
  };
  const elements = {timeZone:control('timeZone'),ntpEnabled:control('ntpEnabled'),ntpServer:control('ntpServer')};
  let options;
  const dialog = await settingsDialog(t,{
    section:'time',language,status,form:{elements,querySelector:control},
    mount(markup) {
      const [,attributes,choices] = markup.match(/<sakuga-select\b([^>]*\bname="timeZone"[^>]*)>([\s\S]*?)<\/sakuga-select>/);
      options = [...choices.matchAll(/<option\s+value="([^"]*)"([^>]*)>(.*?)<\/option>/g)]
        .map(([,value,attrs,label]) => ({value,selected:/\bselected\b/.test(attrs),label}));
      // SakugaSelect prefers an explicit value on the control, then a selected option.
      elements.timeZone.value = attributes.match(/\bvalue="([^"]*)"/)?.[1] ?? options.find(option => option.selected)?.value ?? '';
      elements.ntpEnabled.checked = status.ntpEnabled;
      elements.ntpServer.value = status.ntpServer;
    }
  });
  return {elements,options,...dialog};
}

test('an inherited zone appears selected and an NTP-only edit preserves inheritance', async t => {
  for (const language of ['ru','en']) {
    const {elements,options,requests,submit} = await timeSettings(t,{language});
    assert.equal(elements.timeZone.value,'Europe/Moscow');
    assert.ok(options.some(option => option.value === 'Europe/Moscow' && option.label === 'Europe/Moscow'));
    assert.ok(options.every(option => option.value && !/Из \.env|From \.env/i.test(option.label)));
    elements.ntpServer.value = 'time.google.com';
    elements.ntpServer.dispatchEvent(new Event('change'));
    await submit();
    assert.deepEqual(requests,[{path:'/time',body:{timeZone:'',ntpEnabled:true,ntpServer:'time.google.com'}}]);
  }
});

test('saving a different zone sends its actual name', async t => {
  const {elements,options,requests,submit} = await timeSettings(t);
  assert.ok(options.some(option => option.value === 'Asia/Tokyo'));
  elements.timeZone.value = 'Asia/Tokyo';
  await submit();
  assert.equal(requests[0].body.timeZone,'Asia/Tokyo');
});

test('an existing explicit zone stays selected and explicit even when it matches the default', async t => {
  for (const timeZone of ['Europe/Berlin','Europe/Moscow']) {
    const {elements,requests,submit} = await timeSettings(t,{timeZone,useDefaultTimeZone:false});
    assert.equal(elements.timeZone.value,timeZone);
    await submit();
    assert.equal(requests[0].body.timeZone,timeZone);
  }
});

test('journal badges and logging checkboxes use the same English labels and API values in both locales', async t => {
  const expected = [['ERROR','Error'],['WARNING','Warning'],['INFO','Info'],['DEBUG','Debug']];
  const levels = expected.map(([value]) => value);
  for (const language of ['ru','en']) {
    const i18n = {tr:(ru,en) => language === 'en' ? en : ru,locale:() => language === 'en' ? 'en-US' : 'ru-RU'};
    const log = journal(levels.length,i18n,levels.map(level => ({level})));
    t.after(log.close);
    await settle();
    const badges = log.rowMarkup().map(row => row.match(/<span class="event-level" data-level="([^"]+)"[^>]*>([^<]*)<\/span>/).slice(1));
    assert.deepEqual(badges,expected,language);

    const status = {levels,rotation:'size',sizeMB:5,hours:24};
    const rotation = Object.assign(new EventTarget(),{value:status.rotation});
    const form = {elements:{rotation,sizeMB:{value:'5',parentElement:{}},hours:{value:'24',parentElement:{}}}};
    let checkboxes, checked;
    const {submit,requests} = await settingsDialog(t,{
      section:'logging',language,status,form,
      FormData:class {getAll(name){assert.equal(name,'levels');return checked;}},
      mount(markup) {
        const fields = [...markup.matchAll(/<sakuga-checkbox\b[^>]*name="levels"\s+value="([^"]+)"([^>]*)>([^<]*)<\/sakuga-checkbox>/g)];
        checkboxes = fields.map(([,value,,label]) => [value,label]);
        checked = fields.filter(([,,attrs]) => /\bchecked\b/.test(attrs)).map(([,value]) => value);
      }
    });
    assert.deepEqual(checkboxes,expected,language);
    await submit();
    assert.deepEqual(requests,[{path:'/settings/logging',body:status}],language);
  }
});
