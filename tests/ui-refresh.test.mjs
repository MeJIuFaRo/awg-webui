import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

const source=readFileSync(new URL('../web/ui-refresh.js',import.meta.url),'utf8');
const app=readFileSync(new URL('../web/app.js',import.meta.url),'utf8');
const A='a'.repeat(64), B='b'.repeat(64);
function panel({current=A,storage=new Map()}={}){
  const document=Object.assign(new EventTarget(),{hidden:false,
    querySelector:()=>current?{content:current}:null});
  const window=new EventTarget();
  const queue=new Map();
  let serial=0;
  const state={build:current,editing:false,busy:false,signedIn:true,notices:0,
    reloads:0,probes:0,storage,document,window};
  runInNewContext(source,{
    window,document,AbortSignal,
    sessionStorage:{getItem:k=>storage.get(k),setItem:(k,v)=>storage.set(k,v),removeItem:k=>storage.delete(k)},
    location:{reload:()=>state.reloads++},
    setTimeout(fn){queue.set(++serial,fn);return serial;},
    setInterval(){assert.fail('build detection must not start a dedicated polling timer');},
    async fetch(path,options){
      state.probes++;
      state.request={path,method:options.method,credentials:options.credentials,cache:options.cache};
      if(state.offline)throw new Error('offline');
      if(state.onProbe)state.onProbe();
      return {ok:true,headers:new Map([['X-AWG-UI-Build',state.build]])};
    }
  });
  state.controller=window.AWGRefresh.create({
    signedIn:()=>state.signedIn, editing:()=>state.editing, busy:()=>state.busy,
    notify:()=>state.notices++, language:()=>'RU', dnsTab:()=>'rules'
  });
  state.step=async()=>{
    const jobs=Array.from(queue.values());queue.clear();
    for (const job of jobs) await job();
  };
  state.change=id=>{state.build=id;state.controller.observe(id);};
  return state;
}

test('no UI changes cause no reload or extra requests during status polling',async()=>{
  const p=panel();
  for (const id of [A,null,'',123,'v0.9.9',B.slice(1)])p.controller.observe(id);
  await p.step();
  assert.equal(p.reloads+p.probes,0);
  const dev=panel({current:''});
  dev.change(B);await dev.step();
  assert.equal(dev.reloads+dev.probes,0);
});

test('a changed build reloads exactly once, restoring only non-secret presentation settings',async()=>{
  const p=panel();p.change(B);p.change(B);
  await p.step();await p.step();
  assert.deepEqual(p.request,{path:'/health',method:'HEAD',credentials:'omit',cache:'no-store'});
  assert.equal(p.reloads,1);
  const stored=JSON.parse(p.storage.get('awg-ui-reload'));
  assert.deepEqual(Object.keys(stored).sort(),['at','dnsTab','from','language','to']);
  const next=panel({current:B,storage:p.storage});
  assert.equal(next.controller.restore.language,'RU');
  assert.equal(next.controller.restore.dnsTab,'rules');
  assert.equal(next.storage.size,0);
});

test('a draft, an in-flight write or a form opened during the final probe defers the switch',async()=>{
  const p=panel();
  p.editing=true;p.change(B);
  await p.step();await p.step();
  assert.equal(p.notices,1);assert.equal(p.probes,0);
  p.editing=false;p.busy=true;await p.step();
  assert.equal(p.reloads+p.probes,0);
  p.busy=false;p.onProbe=()=>{p.editing=true;};
  await p.step();assert.equal(p.reloads,0);
  p.onProbe=null;p.editing=false;await p.step();
  assert.equal(p.reloads,1);
});

test('the last check survives a restart and suppresses rollback and stale HTML loops',async()=>{
  const p=panel();
  p.change(B);p.offline=true;await p.step();
  assert.equal(p.reloads,0);
  p.build=A;p.offline=false;await p.step();
  assert.equal(p.controller.pending,false);
  assert.equal(p.reloads,0);
  p.change(B);await p.step();assert.equal(p.reloads,1);
  const stale=panel({current:A,storage:p.storage});
  stale.change(B);await stale.step();assert.equal(stale.reloads,0);
});

test('a guest stays idle until returning to the tab, then checks only once',async()=>{
  const p=panel();
  p.signedIn=false;p.build=B;
  p.window.dispatchEvent(new Event('online'));
  p.document.hidden=true;
  p.document.dispatchEvent(new Event('visibilitychange'));
  await new Promise(resolve=>setImmediate(resolve));
  await p.step();assert.equal(p.probes,0);
  p.document.hidden=false;
  p.document.dispatchEvent(new Event('visibilitychange'));
  await new Promise(resolve=>setImmediate(resolve));
  await p.step();assert.equal(p.reloads,1);assert.equal(p.probes,1);
});

test('returning to the sign-in form protects entered credentials, and rechecks before reload',async()=>{
  const p=panel();
  p.signedIn=false;p.build=B;p.editing=true;
  p.window.dispatchEvent(Object.assign(new Event('pageshow'),{persisted:true}));
  await new Promise(resolve=>setImmediate(resolve));
  await p.step();await p.step();
  assert.equal(p.probes,1);assert.equal(p.reloads,0);
  p.editing=false;
  await p.step();assert.equal(p.reloads,1);assert.equal(p.probes,2);
});

test('login and status use the response build without adding a network request',async()=>{
  const calls=[],seen=[];
  const api=runInNewContext(app.slice(app.indexOf('function localizedError('),app.indexOf('function bytes('))+'api',{
    state:{account:null},isAdmin:()=>false,requests:new AbortController(),AbortSignal,
    uiRefresh:{observe:id=>seen.push(id)},
    async fetch(path){
      calls.push(path);
      const login=path.endsWith('/login');
      return {ok:true,status:200,headers:new Map(login?[['X-AWG-UI-Build',A]]:[]),
        json:async()=>login?{ok:true}:{uiBuild:B}};
    }
  });
  await api('/login','POST',{});
  assert.deepEqual(seen,[A]);
  await api('/status');
  assert.deepEqual(seen,[A,B]);
  assert.deepEqual(calls,['/api/v1/login','/api/v1/status']);
});

test('discard signs out while locked, accepts expiration and keeps the gate on network failure',async()=>{
  for(const status of [200,401,502,0]){
    const calls=[],button={},discard={},error={};
    const ctx={state:{account:{}},isAdmin:()=>true,AbortSignal,requests:new AbortController(),
      tr:ru=>ru,uiRefresh:{observe(){}},$:selector=>selector==='[type=submit]'?button:error,
      sessionChannel:{postMessage:value=>calls.push(value)},showLogin:()=>calls.push('login'),
      async fetch(path,options){
        calls.push([path,options.method,options.headers['X-AWG']]);
        if(!status)throw new Error('offline');
        return {ok:status===200,status,headers:new Map(),json:async()=>({})};
      }};
    const run=runInNewContext(app.slice(app.indexOf('function localizedError('),app.indexOf('function bytes('))+
      app.slice(app.indexOf('async function discardDraft('),app.indexOf('async function logout('))+
      'locked=true;discardDraft',ctx);
    await run({isConnected:true},discard);
    assert.deepEqual(calls.shift(),['/api/v1/logout','POST','1']);
    if(status===200||status===401)assert.deepEqual(calls,['changed','login']);
    else {assert.deepEqual(calls,[]);assert.ok(error.textContent);}
    assert.equal(discard.disabled,false);
    assert.equal(button.disabled,false);
  }
});

test('installer completion can refresh an unchanged build but never interrupts editing',async()=>{
  const p=panel();
  p.editing=true;p.controller.installed();
  await p.step();assert.equal(p.reloads,0);
  p.editing=false;await p.step();assert.equal(p.reloads,1);
});

test('a late DNS response does not release a newer draft for automatic reload',async()=>{
  const button={},result={replaceChildren(){}};
  const form={elements:{ip:{value:'10.0.0.2'},type:{value:'A'},domain:{value:'first.example'}},
    isConnected:true,edited:true,removeAttribute(){this.edited=false;}};
  const check=runInNewContext(app.slice(app.indexOf('async function checkDNS('),app.indexOf('function editRule('))+'checkDNS',{
    $:selector=>selector==='[type=submit]'?button:result,
    isIP:()=>true,api:async()=>({rcode:'NOERROR'}),dnsFeedback(){},motion:{result(){}},
    tr:ru=>ru,dnsResult:()=>'',esc:s=>s
  });
  const submit=()=>check({preventDefault(){},currentTarget:form});
  const first=submit();
  form.elements.domain.value='second.example';
  await first;
  assert.equal(form.edited,true);
  assert.equal(button.disabled,false);
  await submit();
  assert.equal(form.edited,false);
});

test('a tab change keeps a same-user draft, locks it on connection failure and clears it for a different identity',async()=>{
  const actor={id:'a',role:'administrator',username:'alice'};
  for(const [reply,expected] of [[actor,[]],[null,['lock']],[{...actor,id:'b'},['clear','start']]]){
    const calls=[];
    const ctx={state:{account:actor},locked:false,hasDraft:()=>true,
      api:async()=>{if(!reply)throw new Error('offline');return reply;},
      showLogin:(_,options)=>{ctx.locked=options.resumeDraft;calls.push('lock');},
      clearSession:()=>calls.push('clear'),start:()=>calls.push('start')};
    await runInNewContext(app.slice(app.indexOf('function sameUser('),app.indexOf('function sessionExpired('))+
      app.slice(app.indexOf('async function syncSession('),app.indexOf("sessionChannel?.addEventListener('message'"))+
      'syncSession()',ctx);
    assert.deepEqual(calls,expected);
  }
});
