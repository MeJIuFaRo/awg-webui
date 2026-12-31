import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/backup.js', import.meta.url), 'utf8');

function backups() {
  class Element extends EventTarget {
    children = new Map();
    part = new Set();
    querySelector(selector) {
      if (!this.children.has(selector)) this.children.set(selector, new Element());
      return this.children.get(selector);
    }
    setAttribute() {}
    remove() {}
  }

  const session = new AbortController();
  const requests = [], downloads = [], blobs = [], errors = [];
  let root, english = false;
  const view = {
    querySelector:() => root,
    set innerHTML(_) {
      root?.dispose();
      root = new Element();
      root.querySelector('#backup-file').shadowRoot = new Element();
    }
  };
  const window = {AWGI18n:{
    tr:(ru,en) => english ? en : ru,
    error:message => english ? 'Translated ' + message : message
  }};
  runInNewContext(source,{
    window, AbortSignal, AbortController, DOMException, HTMLElement:class {}, customElements:{define(){}},
    AWGFields:{bind(){}},
    document:{
      body:{append(){}},
      createElement(tag) {
        assert.equal(tag,'a');
        return {click(){downloads.push(this.download);},remove(){}};
      }
    },
    URL:{createObjectURL(blob){blobs.push(blob);return 'blob:archive';}},
    setTimeout(){},
    fetch(path, {signal}) {
      return new Promise(resolve => requests.push({path,signal,resolve}));
    }
  });
  const builds=[];
  const ctx = {view,head:() => '',icon:() => '',signal:session.signal,
    reportError:e=>{if(e.name!=='AbortError')errors.push(e.message);},
    unauthorized:id=>builds.push(id),expire:()=>assert.fail('unexpected account replacement')};
  const save = () => root.querySelector('#backup-export');
  function render(lang) {
    english = lang === 'en';
    window.AWGBackup.render(ctx);
  }
  render('ru');
  return {
    render, save, requests, downloads, blobs, errors, builds,
    start:() => save().dispatchEvent(new Event('click')),
    leave() {root.dispose(); root = null;},
    expire:() => session.abort()
  };
}

test('a 401 during backup sends the build ID to the same draft guard as other requests',async()=>{
  const panel=backups();
  panel.start();
  const id='b'.repeat(64);
  panel.requests[0].resolve({status:401,headers:new Map([['X-AWG-UI-Build',id]])});
  await settle();
  assert.deepEqual(panel.builds,[id]);
  assert.deepEqual(panel.downloads,[]);
  assert.deepEqual(panel.errors,[]);
});

test('switching languages during backup export downloads the same response once', async () => {
  const panel = backups();
  panel.start();
  const [request] = panel.requests;
  assert.equal(request.path,'/api/v1/backup/export');
  let readBlob;
  request.resolve({status:200,ok:true,blob:() => new Promise(resolve => {readBlob = resolve;})});
  await settle();
  panel.render('en');
  panel.render('ru');
  panel.render('en');
  assert.equal(request.signal.aborted,false);
  assert.equal(panel.save().disabled,true);
  assert.equal(panel.save().querySelector('span').textContent,'Preparing archive…');
  panel.start();
  const archive = new Blob(['archive'],{type:'application/x-tar'});
  readBlob(archive);
  await settle();
  assert.equal(panel.requests.length,1);
  assert.equal(panel.downloads.length,1);
  assert.deepEqual(panel.blobs,[archive]);
  assert.match(panel.downloads[0],/^awg-backup-.*Z\.tar$/);
  assert.deepEqual(panel.errors,[]);
  assert.equal(panel.save().disabled,false);
  assert.equal(panel.save().querySelector('span').textContent,'Download .tar archive');
});

test('leaving backups or expiring the session cancels the transferred export', async () => {
  for (const cancel of ['leave','expire']) {
    const panel = backups();
    panel.start();
    const [request] = panel.requests;
    panel.render('en');
    panel[cancel]();
    assert.equal(request.signal.aborted,true);
    request.resolve({status:200,ok:true,blob:async () => new Blob(['archive'],{type:'application/x-tar'})});
    await settle();
    assert.deepEqual(panel.downloads,[]);
    assert.deepEqual(panel.errors,[]);
  }
});

test('the current language reports an export failure just once',async () => {
  const panel = backups();
  panel.start();
  const [request] = panel.requests;
  panel.render('en');
  request.resolve({status:503,ok:false,json:async () => ({error:'archive error'})});
  await settle();
  assert.deepEqual(panel.errors,['Translated archive error']);
  assert.deepEqual(panel.downloads,[]);
  assert.equal(panel.save().disabled,false);
});
