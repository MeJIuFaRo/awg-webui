import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const source=readFileSync(new URL('../web/app.js',import.meta.url),'utf8');
const tips=source.slice(source.indexOf('function showLoginTips('),source.indexOf('async function start('));
const request=source.slice(source.indexOf('function localizedError('),source.indexOf('function bytes('));

function panel({role='administrator',language='RU',hidden=false,fail=false,updating=false}={}) {
  const account={id:'a1',role,loginTipsHidden:hidden};
  const state={account}, modal=new EventTarget(), checkbox={checked:false};
  const updateDialog=Object.assign(new EventTarget(),{open:updating});
  const requests=new AbortController(), location={hash:'#overview'};
  const calls=[], dialogs=[], errors=[];
  const open=runInNewContext(request+tips+'showLoginTips',{
    state,modal,requests,location,AbortSignal,
    isAdmin:()=>state.account?.role==='administrator',
    tr:(ru,en)=>language==='EN'?en:ru,icon:name=>name,
    $:selector=>selector==='#update-dialog'?updateDialog:checkbox,
    showModal(title,description,content,submit,primary,danger,secondary) {
      modal.open=true;
      dialogs.push({title,content,submit,primary,secondary});
    },
    toast:(text,error)=>errors.push({text,error}),
    async fetch(path,options) {
      calls.push({path,options});
      if (fail) throw new Error('offline');
      return {ok:true,status:200,json:async()=>({hidden:true})};
    }
  });
  open(account);
  return {state,dialogs,calls,errors,checkbox,location,updateDialog,requests,
    async close(){modal.open=false;modal.dispatchEvent(new Event('close'));await settle();}
  };
}

test('only an explicit successful administrator login can open the tips',()=>{
  assert.match(source,/await start\(account\);\s+showLoginTips\(account\);/);
  assert.doesNotMatch(source.slice(source.indexOf('async function start(')),/showLoginTips\(/);
  assert.equal(panel({role:'moderator'}).dialogs.length,0);
  assert.equal(panel({hidden:true}).dialogs.length,0);
  const ui=panel();
  assert.equal(ui.dialogs.length,1);
  const dialog=ui.dialogs[0];
  assert.match(dialog.content,/Cloudflare WARP/);
  assert.match(dialog.content,/Relay · Amnezia Cascade/);
  assert.match(dialog.content,/в стране, из которой подключается большинство пользователей/);
  assert.match(dialog.content,/sakuga-checkbox.*Больше не показывать/);
  assert.equal(dialog.primary,'Открыть настройки');
  assert.equal(dialog.secondary,'Понятно');
});

test('opening Settings and closing without opting out do not change preferences',async()=>{
  const ui=panel({language:'EN'});
  const dialog=ui.dialogs[0];
  assert.match(dialog.content,/Don’t show again/);
  assert.match(dialog.content,/the country most of your users connect from/);
  assert.equal(dialog.primary,'Open settings');
  dialog.submit();
  await ui.close();
  assert.equal(ui.location.hash,'settings');
  assert.equal(ui.calls.length,0);
});

test('a checked dismissal saves only once and is bound to the signed-in account',async()=>{
  const ui=panel();
  ui.checkbox.checked=true;
  await ui.close();
  await ui.close();
  assert.equal(ui.calls.length,1);
  const {path,options}=ui.calls[0];
  assert.equal(path,'/api/v1/login-tips');
  assert.equal(options.method,'PUT');
  assert.equal(options.headers['X-AWG-Account'],'a1');
  assert.equal(options.headers['X-AWG'],'1');
  assert.deepEqual(JSON.parse(options.body),{hidden:true});
  assert.equal(ui.state.account.loginTipsHidden,true);
});

test('failure leaves tips enabled, and closing an expired session never opts out another admin',async()=>{
  const ui=panel({fail:true});
  ui.checkbox.checked=true;
  await ui.close();
  assert.equal(ui.state.account.loginTipsHidden,false);
  assert.equal(ui.errors[0].error,true);
  const switched=panel();
  switched.checkbox.checked=true;
  switched.state.account={id:'a2',role:'administrator'};
  await switched.close();
  assert.equal(switched.calls.length,0);
});

test('a resumed update takes precedence, with no deferred dialog after logout',()=>{
  for (const expired of [false,true]) {
    const ui=panel({updating:true});
    assert.equal(ui.dialogs.length,0);
    if(expired)ui.requests.abort();
    ui.updateDialog.open=false;
    ui.updateDialog.dispatchEvent(new Event('close'));
    assert.equal(ui.dialogs.length,expired?0:1);
  }
});
