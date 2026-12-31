import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/relay.js',import.meta.url),'utf8');
const target = {targetIP:'10.0.0.8',targetPort:51111};
const fingerprint = 'SHA256:'+'A'.repeat(43);
const relay = {...target, id:'1'.repeat(32), name:'Entry', endpoint:'public.example',port:62000,
  username:'root',sshHost:'entry.example',sshPort:22,fingerprint,state:'active'};
const esc = value => String(value ?? '').replaceAll('<','&lt;').replaceAll('"','&quot;');
function deferred() {
  let resolve;
  const promise = new Promise(done=>{resolve=done;});
  return {promise,resolve};
}

class Element extends EventTarget {
  children = new Map();
  isConnected = true;
  querySelector(selector) {
    if (!this.children.has(selector)) this.children.set(selector,new Element());
    return this.children.get(selector);
  }
  closest(selector) { return this.querySelector(selector); }
  setAttribute(name,value) { this[name] = value; }
  hasAttribute(name) { return Object.hasOwn(this,name); }
  removeAttribute(name) { delete this[name]; }
  focus() {this.focused = true;}
  click() {this.dispatchEvent(new Event('click'));}
  change(value) {this.value = value; this.dispatchEvent(new Event('change'));}
}

// Keep disabled controls out of FormData and model replacement of the SSH
// credential fields. The real provider of each control is in web/vendor/.
class FormData extends Map {
  constructor(form) {
    super();
    for (const [name,field] of Object.entries(form.elements)) {
      if (!field.disabled) this.set(name,field.value);
    }
  }
}
function controls(form, markup) {
  const names = [];
  for (const [tag,name] of markup.matchAll(/<[^<>]+ name="(\w+)"[^>]*>/g)) {
    const field = form.elements[name] = new Element();
    field.value = tag.match(/ value="([^"]*)"/)?.[1] || '';
    field.inp = {};
    names.push(name);
  }
  return names;
}

async function panel({english=false,admin=true,protocol='https:',entries=[],vpn=target}={}) {
  const page = new AbortController(), window = new EventTarget(), dialog = new Element();
  const view = new Element(), root = view.querySelector('#relay-settings'), list = root.querySelector('#relay-list');
  const calls = [], notices = [], replies = [];
  let form, submit, rows = entries;
  window.AWGI18n = {tr:(ru,en)=>english ? en : ru};
  runInNewContext(source,{window,location:{protocol},document:{querySelector:()=>dialog},
    AbortSignal,FormData,TextEncoder,AWGFields:{bind(){}}});
  dialog.close = () => {
    dialog.open = form.isConnected = false;
    dialog.dispatchEvent(new Event('close'));
  };
  window.AWGRelays.mount({
    view, admin, signal:page.signal, esc, icon:()=>'', reportError:assert.fail,
    toast:(message,error)=>notices.push({message,error}),
    async api(path,method,body) {
      calls.push({path,method,body:structuredClone(body)});
      if (method === 'GET') return {...vpn,relays:rows};
      const response = replies.shift();
      if (response instanceof Error) throw response;
      return response;
    },
    showModal(title,description,content,callback) {
      if (form) form.isConnected = false;
      submit = callback;
      dialog.open = true;
      dialog.innerHTML = title+description+content;
      form = new Element();
      form.elements = {};
      dialog.children.set('form',form);
      controls(form,content);
      const owner = form, secrets = form.querySelector('#relay-secrets');
      let names = [];
      Object.defineProperty(secrets,'innerHTML',{set:markup=>{names = controls(owner,markup);}});
      secrets.querySelectorAll = () => names.map(name=>owner.elements[name]);
      secrets.replaceChildren = () => {
        for (const name of names) delete owner.elements[name];
        names = [];
      };
    }
  });
  await settle();
  return {
    page,window,root,dialog,calls,replies,list,notices,relays:window.AWGRelays,
    get fields(){return form.elements;}, set rows(value){rows = value;},
    add() {root.querySelector('#relay-add').click();},
    verify(checked=true) {
      form.elements.verified.checked = checked;
      form.elements.verified.dispatchEvent(new Event('change'));
    },
    open(action) {
      const button = list.closest('[data-relay]');
      button.dataset = {relay:action};
      button.closest('.relay-row').dataset = {id:relay.id};
      list.click();
    },
    async submit() {
      const active = form;
      if (await submit(form) !== false && active.isConnected) dialog.close();
    }
  };
}

test('only administrators on HTTPS load relay details, unknown errors are never echoed', async () => {
  const moderator = await panel({admin:false}), http = await panel({protocol:'http:',english:true});
  assert.equal(moderator.calls.length+http.calls.length,0);
  assert.equal(moderator.root.innerHTML,undefined);
  assert.match(http.root.querySelector('[role=status]').textContent,/HTTPS/);
  assert.match(moderator.relays.error('relay_host_key_changed'),/Отпечаток|отпечаток/);
  assert.match(http.relays.error('relay_ssh_auth'),/sign-in failed/);
  assert.match(moderator.relays.error('relay_no_free_port'),/нет свободных UDP-портов.*30000–49999/);
  assert.match(http.relays.error('relay_no_free_port'),/No free UDP ports.*30000–49999/);
  assert.match(moderator.relays.error('relay_target_dns'),/нет подходящей A-записи/);
  assert.match(http.relays.error('relay_target_dns'),/no usable A record/);
  assert.doesNotMatch(moderator.relays.error('unexpected secret text'),/secret/);
});

test('new relay leaves the UDP port automatic and displays the port assigned by the server',async () => {
  const ui = await panel();
  ui.add();
  ui.fields.name.value = 'Entry';
  ui.fields.sshHost.value = 'entry.example';
  assert.equal(ui.fields.targetIP.value,target.targetIP);
  assert.equal(ui.fields.port.value,'');
  assert.match(ui.dialog.innerHTML,/<label for="relay-sshHost">Сервер Relay SSH<\/label>/);
  assert.match(ui.dialog.innerHTML,/<sakuga-input id="relay-port"[^>]+placeholder="Авто"/);
  assert.match(ui.dialog.innerHTML,/30000–49999/);
  assert.equal(ui.fields.password,undefined);
  ui.replies.push({fingerprint});
  await ui.submit();
  assert.deepEqual(ui.calls.at(-1),{path:'/relays/fingerprint',method:'POST',body:{sshHost:'entry.example',sshPort:22}});
  assert.ok(ui.dialog.innerHTML.includes(fingerprint));
  assert.match(ui.dialog.innerHTML,/независимый канал/);
  assert.match(ui.dialog.innerHTML,/entry\.example:Авто/);
  assert.equal(ui.fields.password,undefined);
  await ui.submit();
  assert.equal(ui.calls.length,2);
  ui.verify();
  const password = ui.fields.password;
  password.value = ' erase me ';
  ui.verify(false);
  assert.equal(password.value,'');
  ui.verify();
  ui.fields.password.value = ' pass ';
  assert.equal(ui.fields.sudoPassword.disabled,true);
  const assigned = {...relay,port:41023};
  ui.rows = [assigned];
  ui.replies.push({relay:assigned});
  await ui.submit();
  assert.deepEqual(ui.calls[2],{path:'/relays',method:'POST',body:{
    ...target,name:'Entry',sshHost:'entry.example',sshPort:22,endpoint:'entry.example',
    username:'root',fingerprint,auth:'password',password:' pass '
  }});
  assert.equal(ui.calls.at(-1).method,'GET');
  assert.match(ui.list.innerHTML,/public\.example:41023/);
  assert.match(ui.list.innerHTML,/10\.0\.0\.8:51111<\/span>/);
  assert.deepEqual(ui.notices,[{message:'Entry · Relay установлен · UDP 41023',error:false}]);
  assert.doesNotMatch(ui.list.innerHTML,/ pass |data-relay="forget"/);
  assert.equal(ui.dialog.open,false);
});

test('new relay uses the supplied VPN hostname by default and shows the submitted name and resolved IPv4', async () => {
  const ui = await panel({vpn:{...target,targetHost:'vpn.example'}});
  ui.add();
  assert.equal(ui.fields.targetIP.value,'vpn.example');
  assert.match(ui.dialog.innerHTML,/<label for="relay-targetIP">Адрес VPN-сервера<\/label>/);
  assert.match(ui.dialog.innerHTML,/<sakuga-input id="relay-targetIP"[^>]+maxlength="253"[^>]+required>/);
  assert.match(ui.dialog.innerHTML,/определит и сохранит IPv4 домена для пересылки/);
  ui.fields.name.value = 'Entry';
  ui.fields.sshHost.value = 'entry.example';
  const submittedHost = ['A'.repeat(63),'b'.repeat(63),'c'.repeat(63),'d'.repeat(60),''].join('.');
  assert.equal(submittedHost.length,253);
  ui.fields.targetIP.value = submittedHost;
  ui.replies.push({fingerprint});
  await ui.submit();
  assert.ok(ui.dialog.innerHTML.includes(`${submittedHost}:51111</span>`));
  assert.doesNotMatch(ui.dialog.innerHTML,/10\.0\.0\.8/);
  ui.verify();
  ui.fields.password.value = 'test';
  const saved = {...relay,targetHost:submittedHost.slice(0,-1).toLowerCase()};
  ui.rows = [saved];
  ui.replies.push({relay:saved});
  await ui.submit();
  assert.equal(ui.calls[2].body.targetIP,submittedHost);
  assert.ok(!Object.hasOwn(ui.calls[2].body,'targetHost'));
  const savedTarget = `${saved.targetHost}:51111 (10.0.0.8)`;
  assert.ok(ui.list.innerHTML.includes(savedTarget));
  ui.open('check');
  assert.ok(ui.dialog.innerHTML.includes(savedTarget));
});

test('manual UDP ports can use the full range and reject zero', async () => {
  const ui = await panel({english:true});
  ui.add();
  ui.fields.name.value = 'Entry';
  ui.fields.sshHost.value = 'entry.example';
  assert.match(ui.dialog.innerHTML,/<label for="relay-sshHost">Relay SSH server<\/label>/);
  assert.match(ui.dialog.innerHTML,/<label for="relay-targetIP">VPN server address<\/label>/);
  assert.match(ui.dialog.innerHTML,/<sakuga-input id="relay-port"[^>]+placeholder="Auto"/);
  ui.fields.port.value = '0';
  await assert.rejects(ui.submit(),/Enter a port between 1 and 65535/);
  assert.equal(ui.fields.port.focused,true);
  assert.equal(ui.calls.length,1);
  ui.fields.port.value = '65535';
  ui.replies.push({fingerprint});
  await ui.submit();
  assert.match(ui.dialog.innerHTML,/entry\.example:65535/);
  ui.verify();
  ui.fields.password.value = 'test';
  ui.replies.push({relay:{...relay,port:65535}});
  await ui.submit();
  assert.equal(ui.calls[2].body.port,65535);
  assert.equal(ui.calls[2].body.sshPort,22);
});

test('a pending automatic port is shown in Relay recovery until the server confirms the assignment', async () => {
  const ui = await panel({entries:[{...relay,port:0,state:'pending'}]});
  assert.match(ui.list.innerHTML,/public\.example:Авто/);
  for (const action of ['check','apply','remove']) {
    assert.ok(ui.list.innerHTML.includes(`data-relay="${action}"`));
    ui.open(action);
    assert.match(ui.dialog.innerHTML,/public\.example:Авто/);
    ui.dialog.close();
  }
  ui.open('check');
  ui.verify();
  ui.fields.password.value = 'test';
  ui.rows = [{...relay,port:44900}];
  ui.replies.push({state:'active',port:44900});
  await ui.submit();
  assert.deepEqual(ui.notices,[{message:'Entry · Relay активен · UDP 44900',error:false}]);
  assert.match(ui.list.innerHTML,/public\.example:44900/);
});

test('reject invalid inputs and malformed or stale fingerprint responses before showing secrets', async () => {
  const ui = await panel();
  ui.add();
  ui.fields.name.value = 'Entry';
  ui.fields.sshHost.value = 'https://entry.example';
  await assert.rejects(ui.submit(),/IPv4/);
  ui.fields.sshHost.value = 'entry.example';
  const tooLongHost = ['a'.repeat(63),'b'.repeat(63),'c'.repeat(63),'d'.repeat(62)].join('.');
  for (const address of ['', '10.0.0.256', 'vpn', 'vpn.123', 'vpn.LOCALHOST.', 'https://vpn.example', 'vpn.example:51111', tooLongHost]) {
    ui.fields.targetIP.value = address;
    await assert.rejects(ui.submit(),/IPv4 или домен VPN-сервера/);
  }
  ui.fields.targetIP.value = target.targetIP;
  ui.fields.sshPort.value = '65536';
  await assert.rejects(ui.submit(),/65535/);
  assert.equal(ui.calls.length,1);
  ui.fields.sshPort.value = '2200';
  ui.replies.push({fingerprint:'invalid'});
  await assert.rejects(ui.submit(),/Relay/);
  assert.equal(ui.fields.verified,undefined);
  const result = deferred();
  ui.replies.push(result.promise);
  const pending = ui.submit();
  ui.dialog.close();
  result.resolve({fingerprint});
  await pending;
  assert.equal(ui.dialog.open,false);
  assert.equal(ui.fields.verified,undefined);
});

test('check with a different login, key, passphrase and sudo wipes old and failed credentials', async () => {
  const ui = await panel({entries:[relay],english:true});
  ui.open('check');
  ui.verify();
  ui.fields.username.value = 'operator';
  ui.fields.username.dispatchEvent(new Event('input'));
  const password = ui.fields.password;
  password.value = 'discard';
  ui.fields.method.change('key');
  assert.equal(password.value,'');
  const {privateKey,passphrase,sudoPassword} = ui.fields;
  privateKey.value = 'line 1\nline 2\n';
  passphrase.value = ' key pass ';
  sudoPassword.value = 'sudo';
  ui.rows = [{...relay,state:'pending'}];
  ui.replies.push(new Error('SSH timed out'));
  await assert.rejects(ui.submit(),/timed out/);
  assert.deepEqual(ui.calls[1],{path:`/relays/${relay.id}/check`,method:'POST',body:{
    username:'operator',auth:'key',privateKey:'line 1\nline 2\n',passphrase:' key pass ',sudoPassword:'sudo'
  }});
  assert.equal(ui.calls.at(-1).method,'GET');
  assert.match(ui.list.innerHTML,/Check required/);
  for (const field of [privateKey,passphrase,sudoPassword,ui.fields.privateKey]) assert.equal(field.value,'');
  const again = ui.fields.privateKey;
  again.value = 'discard';
  ui.page.abort();
  assert.equal(ui.dialog.open,false);
  assert.equal(again.value,'');
});

test('apply reads the key file once, rejects oversized files and discards a late read on cancellation', async () => {
  const ui = await panel({entries:[{...relay,state:'pending'}]});
  ui.open('apply');
  ui.verify();
  ui.fields.method.change('file');
  ui.fields.keyFile.value = {size:32769,text:assert.fail};
  await assert.rejects(ui.submit(),/32 КиБ/);
  const read = deferred();
  ui.fields.keyFile.value = {size:5,text:()=>read.promise};
  const submit = ui.submit();
  ui.dialog.close();
  read.resolve('old');
  await submit;
  assert.equal(ui.calls.length,1);
  ui.open('apply');
  ui.verify();
  ui.fields.method.change('file');
  ui.fields.keyFile.value = new File(['test key'],'id_test');
  ui.replies.push({state:'active'});
  await ui.submit();
  assert.deepEqual(ui.calls[1],{path:`/relays/${relay.id}/apply`,method:'POST',body:{auth:'key',username:'root',privateKey:'test key'}});
});

test('forget requires a pending record or failed removal and never sends credentials', async () => {
  const ui = await panel({entries:[relay]});
  ui.open('forget');
  assert.ok(!ui.dialog.open);
  ui.open('remove');
  assert.match(ui.dialog.innerHTML,/новые подключения через этот порт будут недоступны/);
  assert.match(ui.dialog.innerHTML,/UDP-сеансы могут сохраниться/);
  ui.verify();
  ui.fields.password.value = 'secret';
  ui.replies.push(new Error('unavailable'));
  await assert.rejects(ui.submit(),/unavailable/);
  assert.equal(ui.calls[1].path,`/relays/${relay.id}/remove`);
  ui.dialog.close();
  assert.match(ui.list.innerHTML,/data-relay="forget"/);
  ui.open('forget');
  assert.match(ui.dialog.innerHTML,/останутся на сервере/);
  assert.equal(ui.fields.password,undefined);
  ui.replies.push({state:'forgotten'});
  ui.rows = [];
  await ui.submit();
  assert.deepEqual(ui.calls[3],{path:`/relays/${relay.id}/forget`,method:'POST',body:{}});
  assert.equal(ui.list.innerHTML,'');
});

// Run the actual profile rendering and API callback with a minimal shared
// dialog. Replacing the dialog disconnects all old response targets.
const app = readFileSync(new URL('../web/app.js',import.meta.url),'utf8');
test('relay API forbids moderator administration, redirects and raw SSH error output',async () => {
  const {relays} = await panel({english:true});
  let admin = false;
  const calls = [];
  const api = runInNewContext(app.slice(app.indexOf('function localizedError('),app.indexOf('function bytes('))+'api', {
    AWGRelays:relays, state:{},requests:new AbortController(),isAdmin:()=>admin,tr:(ru,en)=>en,
    async fetch(path,options) {
      calls.push({path,options});
      return {ok:path.endsWith('relay-options'),status:400,json:async()=>({error:'secret SSH output'})};
    }
  });
  await assert.rejects(api('/relays'),/Insufficient permissions/);
  await assert.rejects(api('/relays/123/check','POST',{}),/Insufficient permissions/);
  assert.equal(calls.length,0);
  await api('/relay-options');
  assert.equal(calls[0].path,'/api/v1/relay-options');
  admin = true;
  await assert.rejects(api('/relays','POST',{auth:'password',password:'test'}),/Could not confirm the relay status/);
  const {options} = calls[1];
  assert.equal(options.mode,'same-origin');
  assert.equal(options.redirect,'error');
  assert.equal(options.cache,'no-store');
  assert.equal(options.headers['X-AWG'],'1');
});

const profileCode = app.slice(app.indexOf('let profile=null;'),app.indexOf('function profileZoom('));
const png = value => 'data:image/png;base64,'+value;
const direct = {config:'original',url:'vpn://original',qr:png('AA'),vpnQR:[png('BB'),png('CC')]};
const forwarded = {config:'forwarded',url:'vpn://forwarded',qr:png('DD'),vpnQR:[png('EE')]};

async function profile(options,{newClient=false,initial=direct}={}) {
  const {relays} = await panel({admin:false,english:true});
  const modal = new Element(), calls = [], responses = newClient ? [options,initial] : [initial,options];
  modal.classList = {add(){},contains:()=>false};
  let html;
  Object.defineProperty(modal,'innerHTML',{
    get:()=>html,
    set:value=>{
      html = value;
      for (const child of modal.children.values()) child.isConnected = false;
      modal.children.clear();
    }
  });
  const $ = (selector,root=modal) => root.querySelector(selector);
  const ops = runInNewContext(profileCode+`
    ({open:showProfile, tab(name){profile.tab=name; renderProfile();}, next(){profile.qrIndex++; renderProfile();}})
  `,{
    $, esc, modal, AWGRelays:relays, icon:()=>'',tr:(ru,en)=>en,
    motion:{profile(){},result:assert.fail},
    clientById:()=>({name:'Phone'}),
    showModal(title,description,content){modal.open = true;modal.innerHTML = content;},
    async api(path,method,body) {
      calls.push({path,method,body:structuredClone(body)});
      const result = responses.shift();
      if (result instanceof Error) throw result;
      return result;
    }
  });
  await ops.open('client/1',newClient ? {newClient} : undefined);
  await settle();
  return {
    calls,responses,ops,modal,
    get slot(){return $('.profile-relay');},
    get copy(){return $('sakuga-copy').value;},
    async change(value) {this.slot.querySelector('sakuga-select').change(value); await settle();}
  };
}

test('moderator profile updates both export formats and all QR frames, switching back sends the default body',async () => {
  const ui = await profile({relays:[{id:relay.id,name:'<relay>',endpoint:relay.endpoint,port:relay.port}]});
  const path = '/clients/client%2F1/profile';
  assert.deepEqual(ui.calls,[{path,method:'POST',body:{}},{path:'/relay-options',method:'GET',body:undefined}]);
  assert.match(ui.slot.innerHTML,/Direct/);
  assert.match(ui.slot.innerHTML,/&lt;relay> · public\.example:62000/);
  assert.doesNotMatch(ui.slot.innerHTML,/<relay>|SSH|Cascade/);
  assert.equal(ui.copy,direct.config);
  ui.ops.tab('vpn');
  ui.ops.next();
  assert.ok(ui.modal.innerHTML.includes(png('CC')));
  ui.responses.push(forwarded,direct);
  await ui.change(relay.id);
  assert.deepEqual(ui.calls.at(-1),{path,method:'POST',body:{relayId:relay.id}});
  assert.equal(ui.copy,forwarded.url);
  assert.ok(ui.modal.innerHTML.includes(png('EE')));
  ui.ops.tab('conf');
  assert.equal(ui.copy,forwarded.config);
  assert.ok(ui.modal.innerHTML.includes(png('DD')));
  await ui.change('');
  assert.deepEqual(ui.calls.at(-1).body,{});
  assert.equal(ui.copy,direct.config);
  assert.ok(ui.modal.innerHTML.includes(png('AA')));
});

test('a new client exports through the first active relay even with legacy Cascade configured', async () => {
  const relays = [relay,{...relay,id:'2'.repeat(32),name:'Second relay',port:42601}];
  const ui = await profile({legacy:true,relays},{newClient:true,initial:forwarded});
  const path = '/clients/client%2F1/profile';
  assert.deepEqual(ui.calls,[{path:'/relay-options',method:'GET',body:undefined},
    {path,method:'POST',body:{relayId:relay.id}}]);
  assert.ok(ui.slot.innerHTML.includes(`id="profile-relay" value="${relay.id}"`));
  assert.equal(ui.copy,forwarded.config);
  assert.ok(ui.modal.innerHTML.includes(png('DD')));
  ui.responses.push(direct);
  await ui.change('direct');
  assert.deepEqual(ui.calls.at(-1),{path,method:'POST',body:{relayId:'direct'}});
  assert.equal(ui.copy,direct.config);
});

test('a new client exports the server default when no active relays are available', async () => {
  for (const data of [{relays:[]},{legacy:true,relays:[]},new Error('legacy API')]) {
    const ui = await profile(data,{newClient:true});
    assert.deepEqual(ui.calls,[{path:'/relay-options',method:'GET',body:undefined},
      {path:'/clients/client%2F1/profile',method:'POST',body:{}}]);
    assert.equal(ui.copy,direct.config);
    if (data.legacy) assert.match(ui.slot.innerHTML,/Server default \(Cascade\)/);
    else assert.equal(ui.slot.innerHTML,undefined);
  }
});

test('legacy Cascade offers explicit direct access, errors restore the previous selection and late requests do not replace dialogs',async () => {
  const ui = await profile({legacy:true,relays:[]});
  assert.match(ui.slot.innerHTML,/Server default \(Cascade\)/);
  const delayed = deferred();
  ui.responses.push(new Error('missing'),delayed.promise);
  await ui.change('direct');
  assert.deepEqual(ui.calls.at(-1).body,{relayId:'direct'});
  assert.equal(ui.slot.querySelector('sakuga-select').value,'');
  assert.match(ui.slot.querySelector('[role=alert]').textContent,/previous profile/);
  await ui.change('direct');
  assert.ok(ui.slot.hasAttribute('data-pending'));
  ui.modal.innerHTML = 'a different dialog';
  delayed.resolve(forwarded);
  await settle();
  assert.equal(ui.modal.innerHTML,'a different dialog');
});

test('empty relay directory or unavailable endpoint leaves the original export usable',async () => {
  for (const data of [{relays:[]},new Error('legacy API')]) {
    const ui = await profile(data);
    assert.equal(ui.slot.innerHTML,undefined);
    assert.equal(ui.copy,direct.config);
    assert.ok(ui.modal.innerHTML.includes(direct.qr));
  }
});
