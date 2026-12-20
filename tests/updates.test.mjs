import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/updates.js',import.meta.url),'utf8');
const index = readFileSync(new URL('../web/index.html',import.meta.url),'utf8');
const repository = 'https://github.com/MeJIuFaRo/awg-webui';
const state = {current:'v0.6.3',latest:'v0.6.4',automatic:true,available:true,canInstall:true};
const task = {id:'a'.repeat(32),version:state.latest,phase:'queued',percent:0};

function panel(saved, fx) {
  class Element extends EventTarget {
    children = new Map();
    querySelector(selector) {
      if (!this.children.has(selector)) this.children.set(selector,new Element());
      return this.children.get(selector);
    }
    cloneNode() {return new Element();}
    setAttribute(name,value) {this[name] = value;}
    removeAttribute(name) {delete this[name];}
    toggleAttribute(name,value) {this[name] = value;}
    click() {this.dispatchEvent(new Event('click'));}
    focus() {document.activeElement = this;}
    showModal() {this.open = true;}
    close() {this.open = false;}
    show(text) {this.message = text;}
    hide() {this.message = '';}
    set(value) {this.value = value;}
    reset() {this.value = 0;}
    append(child) {this.lastElementChild = child;}
    play() {}
  }
  const document = new Element(), $ = selector => document.querySelector(selector);
  const sidebar = $('.sidebar .project-actions');
  sidebar.offsetWidth = 209;
  const button = sidebar.querySelector('[data-action="check-updates"]');
  const github = sidebar.querySelector('.github-star');
  github.href = repository;
  $('#update-notice').shadowRoot = new Element();
  $('#update-dialog').querySelector('sakuga-dialog').open = () => {};
  const requests = [], pending = [], timers = [], errors = [], window = new EventTarget();
  window.SakugaFX = fx;
  const intervals = new Set();
  const tick = () => timers.shift()?.fn();
  const storage = new Map(saved ? [['awg-update-job',saved]] : []);
  const request = (path,method,body) => new Promise((resolve,reject) => {
    requests.push({path,method,body,resolve,reject});
  });
  let reloads = 0, now = 0;
  runInNewContext(source,{
    performance:{now:()=>now},
    window,document,AbortSignal,AWGFields:{bind(){}},AWGMotion:{updateDialog(){}},
    AWGI18n:{tr:(ru,en)=>en},location:{reload(){reloads++;}},
    sessionStorage:{getItem:key=>storage.get(key),setItem:(key,v)=>storage.set(key,v),removeItem:key=>storage.delete(key)},
    setTimeout(fn,delay) { const timer={fn,delay}; timers.push(timer); return timer; },
    clearTimeout(timer) { const i=timers.indexOf(timer); if(i>=0) timers.splice(i,1); },
    setInterval(fn) { intervals.add(fn); return fn; },
    clearInterval(fn) { intervals.delete(fn); },
    fetch:(path,options)=>new Promise((resolve,reject)=>pending.push({path,options,resolve,reject}))
  });
  const updates = window.AWGUpdates.create({api:request,toast(){},reportError:e=>errors.push(e),when:String});
  return {updates,$,button,github,requests,pending,storage,errors,window,document,timers,intervals,tick,get reloads(){return reloads;},
    advanceTime(ms) {now+=ms;},
    async reply(data) {requests.at(-1).resolve(data); await settle();},
    async progress(data,advance=true) {
      const current = pending.shift();
      assert.equal(current.path,'/update-progress/'+task.id);
      assert.equal(current.options.credentials,'omit');
      assert.equal(current.options.cache,'no-store');
      if (data instanceof Error) current.reject(data);
      else current.resolve(data ? {ok:true,json:async()=>data} : {ok:false,status:404});
      await settle();
      if (advance) tick();
    }
  };
}

test('moderators only have a native GitHub link and never call the update API', async () => {
  const ui = panel();
  ui.updates.start(false);
  ui.updates.settings();
  assert.equal(ui.button.hidden,true);
  ui.button.click();
  ui.github.click();
  await settle();
  assert.equal(ui.requests.length + ui.pending.length,0);
  assert.match(index,/<a class="github-star" href="https:\/\/github\.com\/MeJIuFaRo\/awg-webui" target="_blank" rel="noopener noreferrer">\s*<sakuga-star-rating/);
  assert.doesNotMatch(index.match(/<a class="github-star"[^>]*>([\s\S]*?)<\/a>/)[1],/GitHub|<svg/);
  assert.match(ui.github['aria-label'],/GitHub/);
});

test('one GitHub navigation follows the last star glint, not the initial click', () => {
  const {github,updates} = panel(undefined,{calm:false});
  const completions = [];
  let visits = 0;
  github.isConnected = true;
  github.querySelector('sakuga-star-rating').play = done => completions.push(done);
  github.cloneNode = () => ({click:()=>visits++});
  const activate = () => github.dispatchEvent(new Event('click',{cancelable:true}));
  assert.equal(activate(),false);
  assert.equal(activate(),false);
  assert.equal(visits,0);
  assert.equal(completions.length,1);
  completions[0]();
  assert.equal(visits,1);
  activate();
  updates.stop();
  completions[1]();
  assert.equal(visits,1);
});

test('GitHub stays a native link with reduced motion or browser shortcuts', () => {
  const fx = {calm:true};
  const {github} = panel(undefined,fx);
  github.querySelector('sakuga-star-rating').play = () => assert.fail('unexpected animation');
  const activate = props => github.dispatchEvent(Object.assign(new Event('click',{cancelable:true}),props));
  assert.equal(activate({}),true);
  fx.calm = false;
  for (const props of [{ctrlKey:true},{metaKey:true},{shiftKey:true},{altKey:true},{button:1}]) {
    assert.equal(activate(props),true);
  }
});

test('only a manual update check sweeps right to left', async () => {
  const trails = [];
  const fx = {
    at:(el,x,y) => ({x:200*x,y:42*y,w:200}),
    smearTrail:(x,y,w,h,opts) => trails.push([x, x + opts.dir*opts.travel])
  };
  const ui = panel(undefined,fx);
  ui.updates.start(true);
  await ui.reply(state);
  assert.equal(trails.length,0);
  ui.button.click();
  assert.deepEqual(trails,[[180,20]]);
  await ui.reply({...state,available:false});
  assert.match(index,/<sakuga-toast id="update-notice" enter-from="right"/);
  assert.equal(ui.$('.sidebar .project-actions').lastElementChild,ui.$('#update-notice'));
  fx.calm = true;
  ui.button.click();
  await ui.reply(state);
  assert.equal(trails.length,1);
});

test('loading cached availability only adds an indicator, a failed preference save restores the checkbox', async () => {
  const ui = panel();
  ui.updates.start(true);
  ui.updates.settings();
  await ui.reply(state);
  assert.equal(ui.requests.length,1);
  assert.equal(ui.requests[0].method,'GET');
  assert.equal(ui.button['data-available'],true);
  assert.equal(ui.$('#update-dialog').open,undefined);
  const auto = ui.$('#updates-auto');
  assert.equal(auto.checked,true);
  auto.checked = false;
  auto.dispatchEvent(new Event('change'));
  const save = ui.requests.at(-1);
  assert.equal(save.path,'/updates');
  assert.equal(save.method,'PUT');
  assert.equal(save.body.automatic,false);
  save.reject(new Error('offline'));
  await settle();
  assert.equal(auto.checked,true);
  assert.equal(auto.disabled,false);
  assert.equal(ui.errors.length,1);
});

test('manual checks distinguish an up-to-date release, a manual update, and an invalid response', async () => {
  const ui = panel();
  ui.updates.start(true);
  await ui.reply(state);
  ui.button.click();
  await ui.reply({...state,latest:state.current,available:false});
  assert.match(ui.$('#update-notice').message,/up to date/);
  ui.button.click();
  await ui.reply({...state,canInstall:false});
  assert.equal(ui.$('#update-install').hidden,true);
  assert.equal(ui.$('#update-release').href,repository+'/releases/tag/'+state.latest);
  ui.$('#update-install').click();
  ui.$('#update-cancel').click();
  ui.button.click();
  await ui.reply({...state,latest:'../unexpected'});
  assert.equal(ui.errors.length,1);
  assert.equal(ui.$('#update-dialog').open,false);
  assert.deepEqual(ui.requests.map(r=>r.path),['/updates','/updates/check','/updates/check','/updates/check']);
});

test('one confirmed installation survives a restart and does not report success until done', async () => {
  const ui = panel();
  ui.updates.start(true);
  await ui.reply(state);
  ui.button.click();
  await ui.reply(state);
  assert.equal(ui.requests.length,2);
  assert.equal(ui.$('#update-dialog').open,true);
  ui.$('#update-install').click();
  ui.$('#update-install').click();
  assert.equal(ui.requests.length,3);
  assert.equal(ui.requests[2].path,'/updates/install');
  assert.equal(ui.requests[2].body.version,state.latest);
  await ui.reply(task);
  assert.equal(ui.storage.get('awg-update-job'),task.id);
  await ui.progress({...task,phase:'apply',percent:60});
  assert.equal(ui.$('#update-progress').value,.6);
  ui.updates.stop();
  await ui.progress(null);
  assert.match(ui.$('#update-phase').textContent,/Reconnecting/);
  await ui.progress({...task,phase:'health',percent:100});
  assert.ok(ui.$('#update-progress').value < 1);
  assert.equal(ui.$('#update-finish').hidden,true);
  await ui.progress({...task,phase:'done',percent:100},false);
  assert.equal(ui.$('#update-progress').value,1);
  assert.equal(ui.$('#update-finish').hidden,false);
  assert.equal(ui.storage.size + ui.pending.length,0);
  ui.$('#update-finish').click();
  ui.tick();
  assert.equal(ui.reloads,1);
});

test('a long restart followed by a transient 404 recovers and reloads once without another install', async () => {
  const ui = panel(task.id);
  await ui.progress({...task,phase:'apply',percent:65});
  for (let i=0;i<10;i++) await ui.progress(new Error('connection reset'));
  await ui.progress(null,false);
  assert.equal(ui.storage.get('awg-update-job'),task.id);
  assert.ok(ui.timers[0].delay <= 2500);
  assert.equal(ui.$('#update-progress').value,.65);
  assert.equal(ui.reloads,0);
  ui.updates.stop(); // The previous session expired while web restarted.
  ui.window.dispatchEvent(new Event('online'));
  ui.document.dispatchEvent(new Event('visibilitychange'));
  assert.equal(ui.pending.length,1);
  assert.equal(ui.timers.length,0);
  await ui.progress({...task,phase:'health',percent:90},false);
  assert.equal(ui.$('#update-progress').value,.9);
  ui.document.dispatchEvent(new Event('visibilitychange'));
  assert.equal(ui.pending.length,1);
  assert.equal(ui.reloads,0);
  await ui.progress({...task,phase:'done',percent:100},false);
  assert.equal(ui.$('#update-progress').value,1);
  assert.equal(ui.storage.size + ui.intervals.size,0);
  assert.equal(ui.reloads,0);
  ui.tick();
  ui.window.dispatchEvent(new Event('online'));
  assert.equal(ui.reloads,1);
  assert.equal(ui.requests.length + ui.pending.length + ui.timers.length,0);
});

test('a failed update never reloads automatically', async () => {
  for (const phase of ['failed','rolled_back','manual']) {
    const ui = panel(task.id);
    await ui.progress({...task,phase,percent:100});
    assert.equal(ui.reloads,0);
    assert.equal(ui.timers.length + ui.intervals.size + ui.storage.size,0);
  }
});

test('temporary 404s during a confirmed restart preserve the last real percent', async () => {
  const ui = panel(task.id);
  await ui.progress({...task,phase:'apply',percent:65});
  for (let i=0;i<15;i++) await ui.progress(null);
  assert.equal(ui.$('#update-progress').value,.65);
  assert.equal(ui.intervals.size,1);
  assert.equal(ui.reloads,0);
  await ui.progress({...task,phase:'done',percent:100});
  assert.equal(ui.reloads,1);
  assert.equal(ui.intervals.size,0);
});

test('resume validates the ID, ignores mismatched results and reports rollback without a success animation', async () => {
  assert.equal(panel('../unsafe').pending.length,0);
  const ui = panel(task.id);
  await ui.progress({...task,id:'b'.repeat(32),phase:'done',percent:100});
  assert.equal(ui.$('#update-finish').hidden,true);
  await ui.progress({...task,phase:'rolled_back',percent:100});
  assert.match(ui.$('#update-phase').textContent,/previous version/);
  assert.equal(ui.$('#update-progress').hidden,true);
  assert.equal(ui.requests.length + ui.storage.size + ui.pending.length,0);
});

test('a saved job survives 404s and repeated focus events throughout the Compose restart window', async () => {
  const ui = panel(task.id);
  for (let i=0;i<15;i++) {
    await ui.progress(null,false);
    ui.window.dispatchEvent(new Event('focus'));
    assert.equal(ui.pending.length,1);
  }
  ui.advanceTime(239999);
  await ui.progress(null);
  assert.equal(ui.storage.get('awg-update-job'),task.id);
  await ui.progress({...task,phase:'done',percent:100});
  assert.equal(ui.reloads,1);
});

test('an expired job cannot permanently disable future checks', async () => {
  const ui = panel(task.id);
  await ui.progress(null);
  ui.advanceTime(240000);
  await ui.progress(null);
  assert.equal(ui.pending.length + ui.storage.size,0);
  assert.match(ui.$('#update-title').textContent,/unavailable/);
  assert.equal(ui.$('#update-finish').hidden,false);
});

test('a late response from a previous login cannot offer an installation to a moderator', async () => {
  const ui = panel();
  ui.updates.start(true);
  await ui.reply(state);
  ui.button.click();
  ui.updates.stop();
  ui.updates.start(false);
  await ui.reply(state);
  assert.equal(ui.button.hidden,true);
  assert.ok(!ui.$('#update-dialog').open);
  assert.equal(ui.pending.length,0);
});

test('a server-side manual upgrade requirement links to that release and never shows a completed bar', async () => {
  const ui = panel();
  ui.updates.start(true);
  await ui.reply({...state,job:task});
  await ui.progress({...task,phase:'manual',percent:100});
  assert.equal(ui.$('#update-progress').hidden,true);
  assert.equal(ui.$('#update-install').hidden,true);
  assert.match(ui.$('#update-phase').textContent,/manual update/);
  assert.equal(ui.$('#update-release').href,repository+'/releases/tag/'+state.latest);
  assert.equal(ui.pending.length + ui.storage.size,0);
});

test('saving the automatic check dismisses the previous notice before the next notification appears', async () => {
  const ui = panel();
  const current = {...state,latest:state.current,available:false};
  ui.updates.start(true);
  ui.updates.settings();
  await ui.reply(current);
  ui.button.click();
  await ui.reply(current);
  const notice = ui.$('#update-notice');
  assert.equal(notice.hidden,false);
  const auto = ui.$('#updates-auto');
  auto.checked = false;
  auto.dispatchEvent(new Event('change'));
  assert.equal(notice.hidden,true);
  await ui.reply({...current,automatic:false});
  ui.button.click();
  await ui.reply(current);
  assert.equal(notice.hidden,false);
  ui.updates.dismissNotice();
  assert.equal(notice.hidden,true);
});

test('a successful update displays the installed version in settings while awaiting reload', async () => {
  const ui = panel();
  ui.updates.start(true);
  ui.updates.settings();
  await ui.reply({...state,job:task});
  const current = ui.$('#updates-version').querySelector('strong');
  assert.equal(current.textContent,state.current);
  await ui.progress({...task,phase:'done',percent:100});
  await ui.updates.refresh();
  assert.equal(current.textContent,task.version);
  assert.equal(ui.$('#updates-checked').textContent,'Version '+task.version+' is installed.');
  assert.equal(ui.$('#updates-auto').checked,true);
  assert.equal(ui.button['data-available'],false);
  assert.equal(ui.requests.length,1);
});
