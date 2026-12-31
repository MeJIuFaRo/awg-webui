/* AWG WebUI — same-origin API, no build step or external dependencies. */
(() => {
'use strict';
const $ = (s, root=document) => root.querySelector(s);
const $$ = (s, root=document) => [...root.querySelectorAll(s)];
const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const icon = name => `<svg aria-hidden="true"><use href="#i-${name}"/></svg>`;
const view = $('#view'), modal = $('#modal');
const motion = window.AWGMotion;
const state = {account:null,status:null,dns:null,page:'overview',dnsTab:'lists',timer:null,search:'',busy:null,client:null};
const {tr,locale} = window.AWGI18n;
const updates = AWGUpdates.create({api,toast,reportError,when,reload:()=>uiRefresh.installed()});
const titles = {
  get overview(){return tr('Обзор','Overview');},
  get clients(){return tr('Клиенты','Clients');},
  get dns(){return tr('DNS-фильтр','DNS filter');},
  get backup(){return tr('Резервные копии','Backups');},
  get events(){return tr('События','Events');},
  get settings(){return tr('Настройки','Settings');}
};
const roles = {
  get administrator(){return tr('Администратор','Administrator');},
  get moderator(){return tr('Модератор','Moderator');}
};

function translateShell() {
  document.title = tr('AWG · Панель управления','AWG · Control panel');
  for(const picker of $$('.language-picker')){
    picker.value = AWGI18n.language;
    picker.setAttribute('label',tr('Язык панели','Panel language'));
    for (const button of picker.shadowRoot.querySelectorAll('button')) {
      const ru = button.textContent === 'RU';
      button.lang = ru ? 'ru' : 'en';
      button.setAttribute('aria-label',ru ? 'Русский' : 'English');
    }
  }
  $('.sidebar .brand').setAttribute('aria-label', 'AWG, '+titles.overview);
  $('.nav-caption').textContent = tr('РАБОЧЕЕ ПРОСТРАНСТВО','WORKSPACE');
  for(const nav of $$('.navigation,.mobile-nav')) {
    nav.setAttribute('aria-label',tr('Основное меню','Main menu'));
    const mobile=nav.classList.contains('mobile-nav');
    for(const link of $$('[data-nav]',nav)){
      const page=link.dataset.nav;
      $('span',link).textContent = mobile && page==='backup' ? tr('Копии','Backups')
        : mobile && page==='dns' ? 'DNS' : titles[page];
    }
  }
  $('#logout span').textContent = tr('Выйти из панели','Sign out');
  $('.breadcrumb').textContent = tr('ПАНЕЛЬ УПРАВЛЕНИЯ','CONTROL PANEL');
  $('#top-title').textContent = titles[state.page];
  if(state.account) $('#session-role').textContent = roles[state.account.role];
  $('#scale-slider').setAttribute('label',tr('Масштаб панели','Panel zoom'));
  for (const [id,label] of [
    ['theme',tr('Переключить тему','Switch theme')],
    ['mobile-logout',tr('Выйти','Sign out')]
  ]) {
    const button=document.getElementById(id);
    button.title=label;
    button.setAttribute('aria-label',label);
  }
  $('#offline').textContent=tr('Не удалось обновить состояние. Показываем последние полученные данные.','Could not refresh the status. Showing the last available data.');
  $('.workspace-footer span:last-child').firstChild.textContent=tr('СОЗДАНО ДЛЯ СПОКОЙСТВИЯ ','BUILT FOR PEACE OF MIND ');
}

function translateLogin() {
  const form=$('#login-form');
  if(!form)return;
  const error=$('.form-error',form);
  if(error.describe)error.textContent=error.describe();
  $('.login-card h1').textContent=tr('С возвращением','Welcome back');
  $('.login-card>p').textContent=form.hasAttribute('data-password-changed')
    ? tr('Пароль изменён. Войдите с новым паролем.','Password changed. Sign in with your new password.')
    : tr('Войдите, чтобы управлять своей приватной сетью.','Sign in to manage your private network.');
  for(const [id,label] of [['username',tr('Имя пользователя','Username')],['password',tr('Пароль','Password')]]) {
    $('label[for="'+id+'"]',form).textContent=label;
    $('#'+id,form).inp.setAttribute('aria-label',label);
  }
  $('button span',form).textContent=tr('Войти в панель','Sign in');
  $('.login-footer b').textContent=tr('ВАША СЕТЬ. ВАШИ ПРАВИЛА.','YOUR NETWORK. YOUR RULES.');
}

let languagePreference;
function applyLanguage(value) {
  const field=$('#account-language');
  if(field)field.value=value || AWGI18n.defaultLanguage;
  if(!AWGI18n.select(value))return;
  const restoreFocus=field && document.activeElement===field;
  translateShell();
  updates.localize();
  if(!$('#login').hidden) {
    translateLogin();
    return;
  }
  if(!state.status || $('#app').hidden)return;
  updateChrome();
  pageScope.abort();
  pageScope=new AbortController();
  if(state.page==='settings'){
    renderSettings({localize:true});
    if(restoreFocus)$('#account-language').focus({preventScroll:true});
  }
  else if(state.page==='dns'){
    if($('#dns-check-form'))renderDNS({keepQuery:true});
    else {
      const retry=!!$('[data-action="reload-dns"]');
      renderDNSLoading();
      if(retry)loadDNS();
    }
  } else render();
}
function bindLanguage(account) {
  languagePreference=AWGI18n.preference(account.language, async language=>{
    const result=await api('/language','PUT',{language},AbortSignal.timeout(10000));
    if(result.language!==language)throw new Error(tr('Сервер не подтвердил язык','The server did not confirm the language'));
    sessionChannel?.postMessage('language');
  }, applyLanguage, ()=>{
    toast(tr('Не удалось сохранить язык. Попробуйте ещё раз.','Could not save your language. Try again.'),true);
  });
  applyLanguage(languagePreference.value);
}
function chooseLanguage(event) {
  languagePreference?.change(event.detail.value);
}
$('#login-language').addEventListener('change',event=>applyLanguage(event.detail.value));
$('#language').addEventListener('change',chooseLanguage);
translateShell();

const isAdmin = () => state.account?.role === 'administrator';
const sessionChannel = 'BroadcastChannel' in window ? new BroadcastChannel('awg-session') : null;
let requests = new AbortController();
const uiRefresh = AWGRefresh.create({
  signedIn:()=>!!state.status,
  language:()=>AWGI18n.language,
  dnsTab:()=>state.dnsTab,
  editing:hasDraft,
  busy:()=>locked || writes>0 || languagePreference?.saving || updates.installing ||
    $('#update-dialog').open || $('awg-speed')?.running || $('#backup-export')?.disabled ||
    $('#dns-sort')?.drag || $('#login-form [type=submit]')?.disabled,
  notify:()=>toast(tr('Интерфейс обновится, когда вы завершите работу с формой.',
    'The interface will refresh when you finish editing.'))
});
let restored=uiRefresh.restore;
if(restored?.dnsTab==='rules' && location.hash==='#dns')state.dnsTab='rules';

function hasDraft(){
  if($('#native-admin-warning',modal) || $('.native-admin-result',modal))return false;
  const login=$('#login-form');
  if(login && (login.username.value || login.password.value))return true;
  const tips=$('[name=hideLoginTips]',modal);
  return !!((modal.open && (!tips || tips.checked)) || $('#dns-check-form')?.hasAttribute('data-edited') ||
    $('#backup-file[data-selected]') || $('#restore-host')?.checked || $('#restore-accounts')?.checked);
}

function toast(message,error=false){updates.dismissNotice();const n=document.createElement('div');n.className=`toast${error?' error':''}`;n.textContent=message;$('#toasts').append(n);motion.notice(n,error);}
function reportError(error){if(error.name!=='AbortError')toast(error.message,true);}
// A sign-in error can remain visible while the user changes languages.
function localizedError(describe) {
  return Object.assign(new Error(describe()), {describe});
}
let writes=0, locked=false;
async function api(path,method='GET',body,scope){
  if(locked && path!=='/login' && path!=='/logout')throw new DOMException('Locked','AbortError');
  if(method!=='GET')writes++;
  try {return await sendAPI(path,method,body,scope);}
  finally {if(method!=='GET')writes--;}
}
async function sendAPI(path,method,body,scope){
  if (!isAdmin() && (path.startsWith('/dns') || path.startsWith('/backup') || path.startsWith('/accounts') ||
      path.startsWith('/settings/') || path.startsWith('/time/') || path.startsWith('/updates') || path.startsWith('/relays') ||
      path === '/restart' || path === '/login-tips' || path === '/native-admin' || (path === '/warp' && method !== 'GET'))) {
    throw new Error(tr('Недостаточно прав','Insufficient permissions'));
  }
  const signal = scope ? AbortSignal.any([requests.signal,scope]) : requests.signal;
  const actor=state.account;
  const options={method,signal,credentials:'same-origin',headers:{Accept:'application/json'}};
  if(path==='/settings/certificate' || path==='/native-admin' || path.startsWith('/relays')){
    // A redirect must never forward SSH credentials or an uploaded private key.
    Object.assign(options,{mode:'same-origin',redirect:'error',cache:'no-store'});
  }
  if(method!=='GET'){options.headers['X-AWG']='1';options.headers['Content-Type']='application/json';options.body=JSON.stringify(body??{});}
  if(path==='/language' || path==='/login-tips')options.headers['X-AWG-Account']=state.account.id;
  let response;
  try{response=await fetch(`/api/v1${path}`,options);}catch{signal.throwIfAborted();throw localizedError(()=>tr('Нет связи с сервером','Unable to reach the server'));}
  let data={};try{data=await response.json();}catch{}
  // A response (including a 401) from the previous login must never affect the new session.
  signal.throwIfAborted();
  if(path!=='/login' && ((locked && path!=='/logout') || actor!==state.account))throw new DOMException('Stale session','AbortError');
  if(path==='/login' || path==='/session' || path==='/status' || response.status===401){
    uiRefresh.observe(response.headers.get('X-AWG-UI-Build') || data?.uiBuild);
  }
  if(response.status===401&&path!=='/login'){
    if(path==='/logout')return; // An expired session already has no access.
    sessionExpired();
    throw new DOMException(tr('Войдите снова и повторите действие.','Sign in again and retry.'),'AbortError');
  }
  if(!response.ok){
    if(path==='/settings/certificate'){
      throw localizedError(()=>AWGCertificate.error(data?.error));
    }
    if(path.startsWith('/relays') || path==='/relay-options' ||
       (path.endsWith('/profile') && typeof data?.error==='string' && data.error.startsWith('relay_'))){
      throw localizedError(()=>AWGRelays.error(data?.error));
    }
    if(path.startsWith('/updates')){
      throw Object.assign(localizedError(()=>AWGUpdates.error(data.error)),{code:data.error});
    }
    throw localizedError(()=>typeof data.error==='string'?AWGI18n.error(data.error):tr(`Ошибка сервера (${response.status})`,`Server error (${response.status})`));
  }
  return data;
}
function bytes(n,perSecond=false){
  n=Number(n);
  if(!Number.isFinite(n)||n<0)return '—';
  const units=tr(['Б','КБ','МБ','ГБ','ТБ','ПБ'],['B','KB','MB','GB','TB','PB']);
  let i=0;
  while(n>=1024&&i<units.length-1){n/=1024;i++;}
  const value=n.toLocaleString(locale(),{maximumFractionDigits:n>=100||i===0?0:n>=10?1:2});
  return value+' '+units[i]+(perSecond?tr('/с','/s'):'');
}
function number(n){return Number(n||0).toLocaleString(locale());}
function duration(sec){
  sec=Number(sec)||0;
  if(sec<=0)return '—';
  const d=Math.floor(sec/86400),h=Math.floor(sec%86400/3600),m=Math.floor(sec%3600/60);
  const days=tr('д','d'), hours=tr('ч','h'), minutes=tr('мин','min');
  return d?d+' '+days+' '+h+' '+hours:h?h+' '+hours+' '+m+' '+minutes:Math.max(m,1)+' '+minutes;
}
function when(sec){return sec?AWGClock.format(Number(sec)*1000,{day:'2-digit',month:'short',year:'numeric',hour:'2-digit',minute:'2-digit'}):tr('Нет данных','No data');}
function updated(date){return date?AWGClock.format(new Date(date),{day:'2-digit',month:'short',hour:'2-digit',minute:'2-digit'}):tr('ещё не обновлялся','not updated yet');}
function online(c){const t=Number(c.handshake)||0;return !!c.enabled&&t>0&&AWGClock.now()/1000-t<180;}
function isIP(value){const s=String(value||'').trim();if(/^\d+\.\d+\.\d+\.\d+$/.test(s))return s.split('.').every(part=>part.length<=3&&(part==='0'||part[0]!=='0')&&Number(part)<=255);if(!s.includes(':'))return false;try{return new URL(`http://[${s}]/`).hostname.startsWith('[');}catch{return false;}}
function asUpstream(value){return isIP(value)?`udp://${value.includes(':')?`[${value}]`:value}`:value;}
function statusText(c){return !c.enabled?tr('Отключён','Disabled'):online(c)?tr('В сети','Online'):tr('Не в сети','Offline');}
function initials(name){return String(name||'?').trim().slice(0,2).toLocaleUpperCase(locale());}
function toggleHTML(label,checked,action,id=''){return `<span class="toggle-slot"><sakuga-toggle label="${esc(label)}" ${checked?'checked':''} data-action="${esc(action)}" data-id="${esc(id)}"></sakuga-toggle></span>`;}
function metric(label,value,caption,ico){return `<article class="card metric-card"><div class="metric-top"><span class="metric-label">${label}</span><span class="metric-icon">${icon(ico)}</span></div><div class="metric-value">${value}</div><div class="metric-caption">${caption}</div></article>`;}
function head(eyebrow,title,subtitle,actions=''){return `<div class="page-head"><div><div class="eyebrow">${eyebrow}</div><h1>${title}</h1><p>${subtitle}</p></div>${actions?`<div class="head-actions">${actions}</div>`:''}</div>`;}
function primary(action,label,ico='plus'){return `<sakuga-button data-action="${action}">${ico?`${icon(ico)} `:''}${label}</sakuga-button>`;}
function setTheme(theme){document.documentElement.dataset.theme=theme;try{localStorage.setItem('awg-theme',theme);}catch{}$('#theme use').setAttribute('href',theme==='dark'?'#i-sun':'#i-moon');}
try{setTheme(localStorage.getItem('awg-theme')||(matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light'));}catch{setTheme('light');}
$('#theme').addEventListener('click',()=>setTheme(document.documentElement.dataset.theme==='dark'?'light':'dark'));

const adminLinks = '[data-nav="dns"],[data-nav="backup"]';
let pageScope = new AbortController();
let clockVersion = 0, clockTimer;
function applyClock(status) {
  clockVersion++;
  AWGClock.apply(status);
  if (state.page==='settings') updateSettings();
}
async function refreshClock() {
  const version = clockVersion;
  try {
    const time = await api('/time','GET',undefined,AbortSignal.timeout(4000));
    if (clockVersion===version) applyClock(time);
  } catch (e) {
    // A collector restart must not block client management or sign-in.
    if (e.name==='AbortError') return;
  }
}
function eventContext(){
  return {view,head,api,icon,esc,showModal,toast,reportError,signal:pageScope.signal,applyClock,admin:isAdmin(),
    composeProject:state.status?.composeProject};
}

function clearSession(keepPage=false){
  AWGNativeAdmin.close();
  locked=false;
  const language=keepPage ? AWGI18n.language : restored?.language;
  if(state.account && !keepPage){
    history.replaceState(null,'','#overview');
    state.dnsTab='lists';
  }
  restored=null;
  pageScope.abort();
  clearInterval(clockTimer);
  clockVersion++;
  AWGClock.reset();
  requests.abort();
  updates.stop();
  requests = new AbortController();
  statusVersion++;
  warpVersion++;
  warpInfo = profile = null;
  warpBusy = false;
  state.account = state.busy = null;
  languagePreference=null;
  state.page = 'overview';
  state.client = null;
  state.search = '';
  view.replaceChildren();
  clearInterval(state.timer);state.timer=null;state.status=null;state.dns=null;AWGTraffic.reset();
  if(modal.open)modal.close();
  modal.replaceChildren();
  $('#app').hidden=$('#offline').hidden=true;
  for(const el of $$(adminLinks))el.hidden=true;
  for(const el of $$('#session-name,#session-role,#top-health,#nav-count,#toasts,#login'))el.replaceChildren();
  applyLanguage(language || '');
}
function sameUser(a,b){
  return a.id===b.id && a.role===b.role && a.username===b.username;
}
function sessionExpired(){
  if(locked)return;
  if(state.account && state.status && uiRefresh.pending && hasDraft()){
    showLogin(()=>tr('Панель обновлена. Войдите в ту же учётную запись, чтобы продолжить редактирование.',
      'The panel was updated. Sign in to the same account to continue editing.'),{resumeDraft:true});
    return;
  }
  showLogin(state.account?()=>tr('Сессия завершена. Войдите снова.','Your session has ended. Sign in again.'):undefined,
    {keepPage:!!state.account});
}
function showLogin(describe,{passwordChanged=false,resumeDraft=false,keepPage=false}={}){
  AWGNativeAdmin.close();
  const prior=resumeDraft ? state.account : null;
  if(resumeDraft)locked=true;
  else clearSession(keepPage);
  $('#loading').hidden=true;$('#login').hidden=false;
  $('#login').innerHTML=`<div class="login-card">
    <div class="brand"><span class="brand-mark"><span></span><i></i></span><span class="brand-copy"><strong>AWG<span>.</span></strong><small>CONTROL PLANE</small></span></div>
    <h1></h1><p></p>
    <form id="login-form" class="form-grid">
      <div class="field"><label for="username"></label><sakuga-input id="username" name="username" autocomplete="username" required autofocus></sakuga-input></div>
      <div class="field"><label for="password"></label><sakuga-input id="password" name="password" type="password" autocomplete="current-password" required></sakuga-input></div>
      <div class="form-error" role="alert"></div>
      <button class="button full" type="submit"><span></span> ${icon('chevron')}</button>
    </form>
  </div><div class="login-footer"><span>✳</span> &nbsp;<b></b></div>`;
  if(resumeDraft){
    // Keep an unfinished form only in the inert page, behind the sign-in
    // dialog. Never re-send its contents or expose them to a different user.
    const gate=document.createElement('dialog');
    gate.id='draft-login';
    gate.setAttribute('aria-labelledby','draft-title');
    gate.append(...$('#login').childNodes);
    $('h1',gate).id='draft-title';
    const discard=document.createElement('button');
    discard.className='text-link';
    discard.type='button';
    discard.textContent=tr('Выйти без сохранения','Discard changes and sign out');
    discard.addEventListener('click',()=>discardDraft(gate,discard));
    $('.login-card',gate).append(discard);
    gate.addEventListener('cancel',e=>e.preventDefault());
    $('#login').append(gate);
    gate.showModal();
  }
  $('#login-form').toggleAttribute('data-password-changed',passwordChanged);
  $('.form-error',$('#login-form')).describe=describe;
  translateLogin();
  AWGFields.bind($('#login-form'));
  motion.enter($('.login-card'),12);
  $('#login-form').addEventListener('submit',async e=>{
    e.preventDefault();
    const form=e.currentTarget,button=$('button',form),error=$('.form-error',form);
    if(button.disabled)return;
    button.disabled=true;error.textContent='';error.describe=undefined;
    try{
      const account=await api('/login','POST',{username:form.username.value,password:form.password.value});
      form.password.value='';
      sessionChannel?.postMessage('changed');
      if(prior && sameUser(prior,account)){
        state.account=account;
        locked=false;
        $('#draft-login').close();
        $('#login').replaceChildren();
        $('#login').hidden=true;
        return;
      }
      if(prior)clearSession();
      await start(account);
      showLoginTips(account);
    }catch(err){
      if(form.isConnected){error.describe=err.describe;error.textContent=err.message;motion.result(error,true);}
    }finally{button.disabled=false;}
  });
}
// Only an explicit sign-in reaches this point. Restoring a session in this
// or another tab must not open another dialog.
function showLoginTips(account) {
  if (state.account!==account || !isAdmin() || account.loginTipsHidden || modal.open) return;
  const updateDialog=$('#update-dialog');
  if (updateDialog.open) {
    updateDialog.addEventListener('close',()=>showLoginTips(account),{once:true,signal:requests.signal});
    return;
  }
  showModal(tr('Рекомендации по подключению','Connection tips'),'',`
    <div class="login-tips">
      <section>
        <span class="tip-icon">${icon('shield')}</span>
        <div><h3>Cloudflare WARP</h3>
          <p>${tr('Настоятельно рекомендуем включить WARP в настройках. Когда трафик идёт через WARP, сайты видят IP-адрес Cloudflare вместо IP-адреса вашего сервера.',
            'We strongly recommend enabling WARP in Settings. For traffic routed through WARP, websites see a Cloudflare IP address instead of your server’s IP address.')}</p>
        </div>
      </section>
      <section>
        <span class="tip-icon">${icon('globe')}</span>
        <div><h3>Relay · Amnezia Cascade</h3>
          <p>${tr('Для более надёжного подключения к серверу рекомендуем добавить Relay в настройках и выбрать его в профиле клиента. Лучше разместить Relay в стране, из которой подключается большинство пользователей.',
            'For a more reliable connection to your server, add a relay in Settings and select it in the client’s connection profile. Choose a relay server in the country most of your users connect from.')}</p>
        </div>
      </section>
    </div>
    <sakuga-checkbox class="checkbox-label" name="hideLoginTips">${tr('Больше не показывать','Don’t show again')}</sakuga-checkbox>`,
    ()=>{location.hash='settings';},tr('Открыть настройки','Open settings'),false,tr('Понятно','Got it'));

  const checkbox=$('[name=hideLoginTips]',modal);
  // Both buttons, the close icon and Escape honour the same choice.
  modal.addEventListener('close',async()=>{
    if (!checkbox.checked || state.account!==account || !isAdmin()) return;
    try {
      const saved=await api('/login-tips','PUT',{hidden:true},AbortSignal.timeout(10000));
      if (saved.hidden!==true) throw new Error();
      account.loginTipsHidden=true;
    } catch {
      if (state.account===account) toast(tr('Не удалось сохранить выбор. При следующем входе рекомендации появятся снова.',
        'Could not save your preference. You’ll see these tips the next time you sign in.'),true);
    }
  },{once:true,signal:requests.signal});
}
async function start(account){
  $('#loading').hidden=false;$('#login').hidden=true;
  try{
    account ??= await api('/session');
    if(!account.id || !account.username || !Object.hasOwn(roles,account.role))throw localizedError(()=>tr('Не удалось определить уровень доступа','Could not determine your access level'));
    state.account=account;
    restored=null;
    bindLanguage(account);
    const {signal}=requests;
    const [status]=await Promise.all([api('/status'),refreshClock()]);
    signal.throwIfAborted();
    state.status=status;
    $('#login').replaceChildren();
    $('#session-name').textContent=account.username;
    $('#session-role').textContent=roles[account.role];
    for(const el of $$(adminLinks))el.hidden=!isAdmin();
    $('#loading').hidden=true;
    $('#app').hidden=false;
    updates.start(isAdmin());
    updateChrome();
    navigate();
    state.timer=setInterval(poll,6000);
    clockTimer=setInterval(()=>{refreshClock();updates.refresh();},60000);
  }catch(err){if(err.name!=='AbortError')showLogin(err.describe ?? (()=>err.message));}
}
// All tabs share the same cookie. Re-read the identity instead of trusting a message payload.
async function syncSession(){
  if(locked)return;
  const actor=state.account;
  if(actor && hasDraft()){
    try {
      const current=await api('/session');
      if(sameUser(actor,current))return;
    } catch {
      // An unavailable server cannot confirm who now owns the shared cookie.
      // Lock the draft until sign-in rather than clearing it on a transient 502.
      if(!locked && actor===state.account && hasDraft()){
        showLogin(()=>tr('Не удалось проверить сеанс. Войдите снова, чтобы продолжить редактирование.',
          'Could not verify the session. Sign in again to continue editing.'),{resumeDraft:true});
      }
    }
    if(locked || actor!==state.account)return;
  }
  clearSession();
  start();
}
sessionChannel?.addEventListener('message',async event=>{
  if(event.data!=='language')return syncSession();
  const preference=languagePreference;
  if(!preference || preference.saving)return;
  const previous=preference.value;
  try{
    const account=await api('/session');
    if(languagePreference!==preference || preference.saving || preference.value!==previous)return;
    if(account.id!==state.account.id)return syncSession();
    bindLanguage(account);
  }catch(error){reportError(error);}
});
window.addEventListener('pageshow',event=>{if(event.persisted)syncSession();});
let statusVersion = 0;
async function poll() {
  if (!state.status) return false;
  if (state.busy) return state.busy;
  const version = statusVersion;
  const {signal} = requests;
  state.busy = (async () => {
    try {
      const data = await api('/status');
      if (version !== statusVersion || !state.status) return false;
      state.status = data;
      $('#offline').hidden = true;
      updateChrome();
      if (state.page === 'overview') { updateOverview(); AWGTraffic.refresh(api); }
      if (state.page === 'clients') {
        updateClientStats();
        if (state.client && $('#peer-detail')) AWGTraffic.refresh(api);
      }
      if (state.page === 'settings') updateSettings();
      return true;
    } catch {
      if (!signal.aborted && !$('#app').hidden) $('#offline').hidden = false;
      return false;
    } finally { if (!signal.aborted) state.busy = null; }
  })();
  return state.busy;
}
function updateChrome(){const s=state.status;if(!s)return;$('#nav-count').textContent=number((s.clients||[]).length);const h=$('#top-health');h.innerHTML=`<span class="status-dot ${s.healthy?'good':'bad'}"></span><span>${s.healthy?tr('Сервер работает','Server online'):tr('Нет соединения','Disconnected')}</span>`;}
function navigate() {
  if (!state.status || locked) return;
  pageScope.abort();
  pageScope=new AbortController();
  const [page, query] = location.hash.slice(1).split('?');
  const previous = state.client;
  state.page = Object.hasOwn(titles, page) ? page : 'overview';
  if (['dns','backup'].includes(state.page) && !isAdmin()) {
    state.page = 'overview';
    history.replaceState(null,'','#overview');
  }
  state.client = state.page === 'clients' ? new URLSearchParams(query).get('client') || null : null;
  if (previous !== state.client) AWGTraffic.reset(state.client);
  $$('[data-nav]').forEach(n => n.classList.toggle('active', n.dataset.nav === state.page));
  $('#top-title').textContent = titles[state.page];
  if (state.page === 'dns') { renderDNSLoading(); loadDNS(); } else render();
  window.scrollTo(0,0);
  if (state.client) $('.peer-back').focus({preventScroll:true});
  if (previous && state.page === 'clients' && !state.client) {
    const link = $$('.peer-link').find(el => el.dataset.client === previous);
    (link || $('#client-search')).focus({preventScroll:true});
    link?.scrollIntoView({block:'nearest'});
  }
  motion.enter(view,10);
}
window.addEventListener('hashchange',navigate);
function render(){
  if(!state.status)return;
  if(state.page==='overview')renderOverview();
  if(state.page==='clients')renderClients();
  if(state.page==='settings')renderSettings();
  if(state.page==='events') AWGEvents.render(eventContext());
  if(state.page==='backup' && isAdmin()){
    window.AWGBackup.render({
      view,head,icon,esc,showModal,toast,reportError,signal:requests.signal,
      unauthorized(build){uiRefresh.observe(build);sessionExpired();},
      expire(){sessionChannel?.postMessage('changed');showLogin(()=>tr('Войдите в панель заново.','Please sign in again.'));},
      async onRestored(){state.dns=null;AWGTraffic.reset();await reloadStatus();}
    });
  }
}

function trafficPanel(peer=false) {
  return `<section class="card panel traffic-panel">
      <div class="panel-head">
        <div><h2>${peer?tr('Трафик клиента','Client traffic'):tr('Трафик в реальном времени','Live traffic')}</h2><p>${peer?tr('Со стороны VPN-сервера · каждые 6 секунд','As seen by the VPN server · every 6 seconds'):tr('Скорость VPN на сервере · обновление каждые 6 секунд','VPN speed on the server · updated every 6 seconds')}</p></div>
        <div class="chart-legend">
          <div><span><i class="legend-dot"></i>${tr('Приём','Receive')}</span><strong id="rate-rx">—</strong></div>
          <div><span><i class="legend-dot pink"></i>${tr('Передача','Send')}</span><strong id="rate-tx">—</strong></div>
        </div>
      </div>
      ${AWGTraffic.controls()}
      <div class="chart-caption"><span class="chart-unit" aria-hidden="true">${tr('Мбит/с','Mbps')}</span><span id="chart-note"></span></div>
      <div class="chart-layout">
        <div class="chart-scale" id="chart-scale" aria-hidden="true"></div>
        <div class="chart-wrap" tabindex="0" role="group" aria-label="${tr('История трафика. Стрелки влево и вправо для просмотра измерений','Traffic history. Use the left and right arrow keys to inspect measurements')}">
          <svg class="traffic-chart" viewBox="0 0 600 200" preserveAspectRatio="none" role="img" aria-label="${tr('Скорость приёма и передачи VPN в Мбит/с','VPN receive and send rates in Mbps')}">
            <path class="chart-grid" d="M0 0H600M0 50H600M0 100H600M0 150H600M0 200H600"/>
            <path class="chart-grid chart-vertical" id="chart-vertical"/>
            <path class="chart-area" id="chart-area"/><path class="chart-rx" id="chart-rx"/><path class="chart-tx" id="chart-tx"/>
          </svg>
          <i class="chart-point" id="point-rx" hidden></i><i class="chart-point" id="point-tx" hidden></i>
          <div id="chart-marker" hidden></div>
          <div id="chart-tooltip" role="status" hidden></div>
          <div class="chart-empty" id="chart-empty">${tr('Собираем первые измерения…','Collecting the first samples…')}</div>
        </div>
        <div class="chart-axis" id="chart-axis"></div>
      </div>
      <div class="chart-foot">
        <div><small>↓ ${tr('Получено всего','Total received')}</small><strong id="traffic-rx">—</strong></div>
        <div><small>↑ ${tr('Отправлено всего','Total sent')}</small><strong id="traffic-tx">—</strong></div>
        <div><small>${tr('Сумма скоростей','Combined speed')}</small><strong id="traffic-rate">—</strong></div>
      </div>
    </section>`;
}
function renderOverview(){
  view.innerHTML=head(tr('ВАША ПРИВАТНАЯ СЕТЬ','YOUR PRIVATE NETWORK'),tr('Всё под контролем','Network overview'),tr('Обзор состояния сети и активности в одном месте.','Monitor network status and activity in one place.'),primary('create-client',tr('Добавить клиента','Add client')))+`
    <div class="cards summary-grid" id="summary"></div>
    <div class="overview-grid">${trafficPanel()}
    <section class="card panel signal-card"><div class="panel-head"><div><h2>${tr('Состояние сервера','Server status')}</h2><p>${tr('Ваша точка доступа','Your access point')}</p></div><span class="tiny-label">LIVE</span></div><div class="status-orb">${icon('shield')}</div><div class="connection-title" id="connection-title">—</div><div class="connection-sub" id="connection-sub">—</div><div class="detail-list" id="connection-details"></div></section></div>`;
  updateOverview();AWGTraffic.mount();AWGTraffic.refresh(api);
}
function updateOverview(){const s=state.status;if(!s||!$('#summary'))return;const clients=s.clients||[],active=clients.filter(online).length;$('#summary').innerHTML=metric(tr('Состояние','Status'),s.healthy?tr('В сети','Online'):tr('Недоступен','Unavailable'),`<span class="status-dot ${s.healthy?'good':'bad'}"></span> ${s.healthy?tr('Сервер отвечает','Server responding'):tr('Проверьте сервер','Check the server')}`,'activity')+metric(tr('Клиенты','Clients'),number(clients.length),`<span class="up">${number(active)} ${tr('в сети','online')}</span> · ${tr('всего '+number(clients.length),number(clients.length)+' total')}`,'users')+metric(tr('Получено','Received'),bytes(s.rx),tr('Входящий трафик','Incoming traffic'),'arrow-down')+metric(tr('Отправлено','Sent'),bytes(s.tx),tr('Исходящий трафик','Outgoing traffic'),'arrow-up');
  $('#traffic-rx').textContent=bytes(s.rx);$('#traffic-tx').textContent=bytes(s.tx);$('#connection-title').textContent=s.healthy?tr('Соединение активно','Connected'):tr('Нет соединения','Disconnected');$('#connection-sub').textContent=s.healthy?tr('Сервер готов к работе','Server ready'):tr('Проверьте состояние сервера','Check server status');$('#connection-details').innerHTML=`<div class="detail-row"><span>${tr('Адрес','Address')}</span><strong>${esc(s.host||'—')}${s.port?':'+esc(s.port):''}</strong></div><div class="detail-row"><span>${tr('Время работы','Uptime')}</span><strong>${duration(s.uptime)}</strong></div><div class="detail-row"><span>${tr('Версия','Version')}</span><strong>${esc(s.version||'—')}</strong></div>`;}
function peerBadge(c) {
  return `<span class="peer-badge ${online(c)?'connected':c.enabled?'':'disabled'}">
    <i class="status-dot ${online(c)?'good':''}"></i>${statusText(c)}</span>`;
}

function adminProfileBadge(c) {
  return c.adminProfile ? `<span class="peer-admin" title="${tr('Административный профиль AmneziaVPN','AmneziaVPN admin profile')}">admin</span>` : '';
}

function peerName(c) {
  return `<span class="peer-name"><strong>${esc(c.name)}</strong><small>${esc(c.ip || '—')}</small>${adminProfileBadge(c)}</span>`;
}

function syncPeerName(container,c) {
  const name = $('.peer-name',container);
  if (!!$('.peer-admin',name) !== !!c.adminProfile) {
    name.outerHTML = peerName(c);
    return;
  }
  $('strong',name).textContent = c.name;
  $('small',name).textContent = c.ip || '—';
}

function peerLink(c) {
  return `<div class="peer-row">
  <a class="peer-link" draggable="false" href="#clients?client=${encodeURIComponent(c.id)}" data-client="${esc(c.id)}">
    <span class="avatar" aria-hidden="true">${esc(initials(c.name))}</span>
    ${peerName(c)}
    ${peerBadge(c)}
    <span class="peer-volume"><span>${icon('arrow-down')}<span class="sr-only">${tr('Получено','Received')}</span><span class="peer-rx">${bytes(c.rx)}</span></span>
      <span>${icon('arrow-up')}<span class="sr-only">${tr('Отправлено','Sent')}</span><span class="peer-tx">${bytes(c.tx)}</span></span></span>
    ${icon('chevron')}
  </a>
  <button type="button" class="peer-menu-trigger" data-client="${esc(c.id)}" aria-expanded="false"
    aria-controls="peer-menu" aria-label="${tr('Действия · ','Actions · ')}${esc(c.name)}">${icon('more')}</button>
  </div>`;
}

function peerAction(id, name, symbol, label) {
  const variant = name === 'profile' ? '' : name === 'delete-client' ? 'secondary remove-peer' : 'secondary';
  return `<button type="button" class="button ${variant}" data-action="${name}" data-id="${esc(id)}">${icon(symbol)}${label}</button>`;
}

function peerSwitches(c, compact = false) {
  return switches().map(([key,label,description]) => `<div class="toggle-group">
    <div class="peer-setting"><strong>${label}</strong>${compact?'':`<span>${description}</span>`}<b></b></div>
    ${toggleHTML(label+' · '+c.name,key==='warp'?c.warp!==false:c[key],'client-'+key,c.id)}
  </div>`).join('');
}

function openPeerMenu(trigger, keyboard) {
  const menu = $('#peer-menu');
  const c = clientById(trigger.dataset.client);
  if (!menu || !c) return;
  if (menu.anchor === trigger) { menu.close({restore:true}); return; }
  menu.close({immediate:true});
  menu.innerHTML = `
    <a class="peer-menu-title" href="#clients?client=${encodeURIComponent(c.id)}">
      <span class="avatar" aria-hidden="true"></span>
      ${peerName(c)}${icon('chevron')}
    </a>
    ${peerAction(c.id,'profile','qr',tr('Профиль подключения','Connection profile'))}
    ${peerAction(c.id,'edit-client','edit',tr('Переименовать','Rename'))}
    <div class="peer-menu-switches">${peerSwitches(c,true)}</div>
    ${peerAction(c.id,'delete-client','trash',tr('Удалить клиента','Delete client'))}`;
  syncPeerMenu(menu,c);
  menu.open(trigger, keyboard);
}

function syncPeerMenu(menu, c) {
  $('[data-action="profile"]',menu).hidden=!!c.externalKey;
  menu.setAttribute('aria-label',tr('Действия · ','Actions · ')+c.name);
  $('.peer-menu-title',menu).setAttribute('aria-label',tr('Открыть карточку · ','View client · ')+c.name+(c.adminProfile?' · admin':''));
  $('.avatar',menu).textContent = initials(c.name);
  syncPeerName(menu,c);
  syncPeerSwitches(menu,c);
}

function renderClients() {
  if (state.client) { renderPeer(); return; }
  view.innerHTML = head(tr('УПРАВЛЕНИЕ ДОСТУПОМ','ACCESS CONTROL'), tr('Клиенты','Clients'), tr('Выберите устройство, чтобы посмотреть трафик и изменить настройки.','Select a device to view traffic and change its settings.'), primary('create-client',tr('Добавить клиента','Add client'))) + `
    <div class="stats-strip peer-stats">
      <div class="card compact-metric"><small>${tr('Всего','Total')}</small><strong id="peers-total"></strong></div>
      <div class="card compact-metric"><small>${tr('В сети','Online')}</small><strong id="peers-online"></strong></div>
      <div class="card compact-metric"><small>${tr('DNS-фильтр','DNS filter')}</small><strong id="peers-filtered"></strong></div>
    </div>
    <sakuga-pull-refresh>
      <div class="peer-toolbar" slot="toolbar">
        <div class="search-wrap">${icon('search')}<sakuga-input id="client-search" type="search" placeholder="${tr('Поиск по имени или IP','Search by name or IP')}" value="${esc(state.search)}" aria-label="${tr('Поиск клиентов','Search clients')}"></sakuga-input></div>
        <span class="tiny-label" id="client-found" role="status"></span>
      </div>
      <div id="client-list"></div>
    </sakuga-pull-refresh>
    <sakuga-popover id="peer-menu" role="group" hidden></sakuga-popover>`;
  const list = $('#client-list');
  list.addEventListener('click', e => {
    const trigger = e.target.closest('.peer-menu-trigger');
    if (trigger) openPeerMenu(trigger, e.detail===0);
  });
  list.addEventListener('keydown', e => {
    if (e.key!=='ArrowDown' || !e.target.matches('.peer-menu-trigger')) return;
    e.preventDefault();
    // The opening keystroke must not advance past the first menu item.
    e.stopPropagation();
    openPeerMenu(e.target, true);
  });
  $('#peer-menu').addEventListener('click', e => {
    if (e.target.closest('button[data-action],a[href]')) {
      e.currentTarget.close({restore:true, immediate:true});
    }
  });
  AWGFields.bind($('.search-wrap'));
  $('#client-search').addEventListener('input', e => {
    state.search = e.target.value;
    renderClientRows();
  });
  const feed = $('sakuga-pull-refresh');
  feed.addEventListener('refresh', async () => {
    const ok = await poll();
    if (feed.isConnected) feed.complete(ok);
  });
  updateClientStats();
}

function renderClientRows() {
  const q = state.search.trim().toLocaleLowerCase(locale());
  const all = state.status.clients || [];
  const filtered = all.filter(c => `${c.name} ${c.ip} ${c.endpointIp || ''}${c.adminProfile?' admin':''}`.toLocaleLowerCase(locale()).includes(q));
  const found = `${number(filtered.length)} ${tr('из','of')} ${number(all.length)}`;
  if ($('#client-found').textContent !== found) $('#client-found').textContent = found;
  const root = $('#client-list');
  const menu = $('#peer-menu');
  // Keep the link under the pointer (or keyboard focus) while counters tick.
  const rows = $$('.peer-link', root);
  if (filtered.length && rows.length === filtered.length &&
      filtered.every((c,i) => rows[i].dataset.client === String(c.id))) {
    filtered.forEach((c,i) => {
      const link = rows[i];
      const trigger = link.nextElementSibling;
      trigger.setAttribute('aria-label',tr('Действия · ','Actions · ')+c.name);
      if (menu.anchor === trigger) syncPeerMenu(menu,c);
      $('.avatar',link).textContent = initials(c.name);
      syncPeerName(link,c);
      const badge = $('.peer-badge',link);
      if (badge.textContent.trim() !== statusText(c)) badge.outerHTML = peerBadge(c);
      $('.peer-rx',link).textContent = bytes(c.rx);
      $('.peer-tx',link).textContent = bytes(c.tx);
    });
    return;
  }
  menu.close({immediate:true,restore:true});
  const focused = document.activeElement?.dataset.client;
  const markup = filtered.length ? filtered.map(peerLink).join('') :
    `<div class="empty"><strong>${q?tr('Ничего не найдено','No matches'):tr('Клиентов пока нет','No clients yet')}</strong>${q?tr('Попробуйте изменить запрос.','Try another search.'):tr('Создайте профиль, чтобы подключить устройство.','Create a profile to connect a device.')}</div>`;
  root.innerHTML = markup;
  if (focused) ($$('.peer-link',root).find(n => n.dataset.client === focused) || $('#client-search')).focus({preventScroll:true});
}

const switches = () => [
  ['enabled', 'VPN', tr('Доступ к сети','Network access'), tr('Включён','Enabled'), tr('Отключён','Disabled')],
  ['filter', tr('DNS-фильтр','DNS filter'), tr('Блокировка доменов','Domain blocking'), tr('Включена','Enabled'), tr('Отключена','Disabled')],
  ['warp', 'WARP', tr('Выход в интернет','Internet access'), tr('Разрешён','Allowed'), tr('Напрямую','Direct')]
];
const backToClients = () => `<a class="peer-back text-link" href="#clients">${icon('chevron')}${tr('Все клиенты','All clients')}</a>`;

function renderPeer() {
  const c = clientById(state.client);
  if (!c) {
    view.innerHTML = backToClients() + `<section class="card empty"><strong>${tr('Клиент не найден','Client not found')}</strong>${tr('Возможно, профиль был удалён.','The profile may have been deleted.')}</section>`;
    return;
  }
  view.innerHTML = backToClients() + `
    <article id="peer-detail">
      <div class="peer-head">
        <div class="peer-title"><span class="avatar" aria-hidden="true"></span>
          <div><h1></h1><div id="peer-status"></div></div>
        </div>
      </div>
      <dl class="card peer-network">
        <div><dt>${icon('globe')}<span id="peer-endpoint-label">${tr('Внешний IP','Public IP')}</span></dt><dd id="peer-endpoint"></dd></div>
        <div><dt>${icon('shield')}${tr('IP в VPN','VPN IP')}</dt><dd id="peer-ip"></dd></div>
        <div><dt>${icon('clock')}${tr('Последнее рукопожатие','Last handshake')}</dt><dd id="peer-handshake"></dd></div>
      </dl>
      <div class="peer-layout">
        ${trafficPanel(true)}
        <section class="card panel peer-controls">
          <h2>${tr('Настройки клиента','Client settings')}</h2>
          ${peerSwitches(c)}
          <p>${tr('WARP действует, когда он включён на сервере.','WARP only works when enabled on the server.')}</p>
          <span class="sr-only" id="peer-feedback" role="status"></span>
        </section>
      </div>
      <p class="notice" id="peer-external-key" hidden>${tr('Закрытый ключ остался в AmneziaVPN. Для выдачи нового профиля через панель обновите ключи. Прежний профиль перестанет работать.',
        'The private key is in AmneziaVPN. Rotate keys to issue a new profile in this panel. The previous profile will stop working.')}</p>
      <div class="peer-actions">
        ${peerAction(c.id,'profile','qr',tr('Профиль подключения','Connection profile'))}
        ${peerAction(c.id,'edit-client','edit',tr('Переименовать','Rename'))}
        ${peerAction(c.id,'rotate-client','refresh',tr('Обновить ключи','Rotate keys'))}
        ${peerAction(c.id,'delete-client','trash',tr('Удалить клиента','Delete client'))}
      </div>
    </article>`;
  updateClientStats();
  AWGTraffic.mount();
  AWGTraffic.refresh(api);
}

function updateClientStats() {
  if (!state.status || state.page !== 'clients') return;
  if (!state.client) {
    const all = state.status.clients || [];
    $('#peers-total').textContent = number(all.length);
    $('#peers-online').textContent = number(all.filter(online).length);
    $('#peers-filtered').textContent = number(all.filter(c => c.filter).length);
    renderClientRows();
    return;
  }
  const c = clientById(state.client);
  if (!c || !$('#peer-detail')) {
    if (!!c !== !!$('#peer-detail')) {
      AWGTraffic.reset(state.client);
      renderPeer();
    }
    return;
  }
  $('.peer-title h1').textContent = c.name;
  $('#peer-external-key').hidden=!c.externalKey;
  $('#peer-detail [data-action="profile"]').hidden=!!c.externalKey;
  $('.peer-title .avatar').textContent = initials(c.name);
  $('#peer-status').innerHTML = peerBadge(c) + adminProfileBadge(c);
  $('#peer-ip').textContent = c.ip || '—';
  $('#peer-handshake').textContent = when(c.handshake);
  const endpoint = c.enabled && c.handshake && c.endpointIp;
  const label = endpoint && !c.endpointPublic ? tr('IP подключения (непубличный)','Connection IP (private)') : tr('Внешний IP','Public IP');
  $('.peer-network').classList.toggle('long-endpoint', !!endpoint && (endpoint.includes(':') || !c.endpointPublic));
  $('#peer-endpoint-label').textContent = endpoint && !online(c) ? tr(c.endpointPublic?'Последний внешний IP':'Последний IP подключения (непубличный)', c.endpointPublic ? 'Last public IP' : 'Last connection IP (private)') : label;
  $('#peer-endpoint').textContent = endpoint || tr('Нет данных','No data');
  $('#traffic-rx').textContent = bytes(c.rx);
  $('#traffic-tx').textContent = bytes(c.tx);
  syncPeerSwitches($('#peer-detail'),c);
}

function syncPeerSwitches(root,c) {
  for (const [key,label,,on,off] of switches()) {
    const el = $('[data-action="client-'+key+'"]',root);
    if (el.disabled) continue;
    const value = key==='warp' ? c.warp!==false : !!c[key];
    if (el.checked !== value) el.checked = value;
    el.setAttribute('label',label+' · '+c.name);
    el.closest('.toggle-group').querySelector('b').textContent = value ? on : off;
  }
}

function showModal(title,description,content,onSubmit,submit=tr('Сохранить','Save'),danger=false,secondary=tr('Отмена','Cancel')){
  profile=null;
  modal.classList.remove('profile-modal','profile-zoom');
  modal.innerHTML=`<div class="modal-inner"><div class="modal-head"><div><h2 id="modal-title">${esc(title)}</h2>${description?`<p>${esc(description)}</p>`:''}</div><button class="icon-button" type="button" data-action="close-modal" aria-label="${tr('Закрыть','Close')}">${icon('close')}</button></div><form id="modal-form" class="form-grid">${content}<div class="form-error" id="modal-error" role="alert"></div><div class="form-actions"><sakuga-button type="button" variant="secondary" data-action="close-modal">${esc(secondary)}</sakuga-button>${submit?`<sakuga-button type="submit" class="${danger?'danger':''}">${esc(submit)}</sakuga-button>`:''}</div></form></div>`;
  AWGFields.bind(modal);
  if(!modal.open)modal.showModal();motion.openDialog();const form=$('#modal-form',modal);form.addEventListener('submit',async e=>{e.preventDefault();const button=$('[type=submit]',form),err=$('.form-error',form);if(!button||button.disabled||!form.isConnected)return;button.disabled=true;err.textContent='';try{const result=await onSubmit(form);if(result!==false&&modal.open&&form.isConnected)modal.close();}catch(ex){err.textContent=ex.message;motion.result(err,true);}finally{button.disabled=false;}});
}
function confirmAction(title,description,body,action,submit=tr('Продолжить','Continue')){showModal(title,description,`<div class="notice">${esc(body)}</div>`,action,submit,true);}
function clientById(id){return (state.status?.clients||[]).find(c=>String(c.id)===String(id));}
async function reloadStatus(){const s=await api('/status');statusVersion++;state.status=s;updateChrome();return s;}
function createClient(){showModal(tr('Новый клиент','New client'),tr('Создайте отдельный профиль для устройства.','Create a separate profile for this device.'),`<div class="field"><label for="client-name">${tr('Название устройства','Device name')}</label><sakuga-input id="client-name" name="name" required maxlength="100" placeholder="${tr('Например, Мой ноутбук','e.g. My laptop')}" autofocus></sakuga-input><small>${tr('Это имя видно только в панели.','This name is only visible in the panel.')}</small></div>`,async form=>{const name=form.elements.name.value.trim();if(!name)throw new Error(tr('Укажите название клиента','Enter a client name'));const result=await api('/clients','POST',{name});await reloadStatus();if(state.page==='clients')renderClients();if(state.page==='overview')updateOverview();toast(tr('Клиент создан','Client created'));if(result.id){await showProfile(result.id,{newClient:true});return false;}},tr('Создать клиента','Create client'));}
function editClient(id){const c=clientById(id);if(!c)return;showModal(tr('Название клиента','Client name'),tr('Изменение не влияет на существующее подключение.','Renaming this client keeps the current connection active.'),`<div class="field"><label for="client-name">${tr('Название устройства','Device name')}</label><sakuga-input id="client-name" name="name" value="${esc(c.name)}" maxlength="100" required autofocus></sakuga-input></div>`,async f=>{const name=f.elements.name.value.trim();if(!name)throw new Error(tr('Укажите название клиента','Enter a client name'));await api(`/clients/${encodeURIComponent(id)}`,'PATCH',{name});await reloadStatus();if(state.page==='clients')renderClients();toast(tr('Название обновлено','Client renamed'));});}
function deleteClient(id){const c=clientById(id);if(!c)return;confirmAction(tr('Удалить клиента?','Delete client?'),c.name,tr('Профиль и доступ этого устройства будут удалены.','This will delete the profile and revoke access for this device.'),async()=>{await api(`/clients/${encodeURIComponent(id)}`,'DELETE',{});await reloadStatus();if(state.page==='clients' && state.client===id)location.replace('#clients');else if(state.page==='clients')updateClientStats();if(state.page==='overview')updateOverview();toast(tr('Клиент удалён','Client deleted'));},tr('Удалить','Delete'));}
function rotateClient(id){const c=clientById(id);if(!c)return;confirmAction(tr('Обновить ключи?','Rotate keys?'),c.name,tr('Текущий профиль перестанет работать. После обновления установите новый профиль на устройство.','The current profile will stop working. Install the new profile on the device after rotating the keys.'),async()=>{await api(`/clients/${encodeURIComponent(id)}/rotate`,'POST',{});await reloadStatus();updateClientStats();toast(tr('Ключи обновлены','Keys rotated'));await showProfile(id);return false;},tr('Обновить ключи','Rotate keys'));}
// Native disabled buttons may lose focus while a PATCH is pending. Do not
// take the focus back if the user moved on to another control.
function lockSwitch(el) {
  const focused = document.activeElement===el;
  el.disabled=true;
  return () => {
    el.disabled=false;
    if(focused && el.isConnected && document.activeElement===document.body) el.focus({preventScroll:true});
  };
}
async function toggleClient(el) {
  const id=el.dataset.id,c=clientById(id);
  if (!c) return;
  const field={'client-enabled':'enabled','client-filter':'filter','client-warp':'warp'}[el.dataset.action];
  if (!field) return;
  const old=field==='warp'?c.warp!==false:!!c[field],next=el.checked;
  const unlock=lockSwitch(el);
  try {
    await api('/clients/'+encodeURIComponent(id),'PATCH',{[field]:next});
    statusVersion++;
    const current=clientById(id);
    if(current) {
      current[field]=next;
      if(field==='enabled' && !next) {
        current.handshake=0;
        delete current.endpointIp;
      }
    }
    const feedback = $('#peer-feedback');
    if (feedback && state.client === id) feedback.textContent = el.getAttribute('label') + tr(' — настройка сохранена',' — setting saved');
  }catch(e){el.checked=old;reportError(e);}
  finally{unlock();updateClientStats();}
}
let profile=null;
async function showProfile(id, {newClient=false}={}) {
  const c=clientById(id);
  if(!c) return;
  if(c.externalKey)return toast(tr('Закрытый ключ клиента хранится в AmneziaVPN','The client private key is in AmneziaVPN'),true);
  showModal(tr('Профиль подключения','Connection profile'),c.name,`<div class="notice">${tr('Получаем профиль…','Loading profile…')}</div>`,null,'');
  const pending=$('.notice',modal);
  try {
    const path='/clients/'+encodeURIComponent(id)+'/profile';
    // On first issue, resolve the route before displaying a QR code or link.
    // The server lists active relays in creation order for the current AWG port.
    const options=newClient ? await AWGRelays.options(api) : undefined;
    if(!modal.open || !pending.isConnected) return;
    const relayId=options?.relays[0]?.id || '';
    const data=await api(path,'POST',relayId ? {relayId} : {});
    if(!modal.open || !pending.isConnected) return;
    const current={...data,name:c.name,tab:'conf',qrIndex:0,path,relayId,options};
    profile=current;
    renderProfile();
    if(newClient)return;
    // Older servers have no relay directory. A slow or failed lookup must
    // never block the original profile or replace a later client's dialog.
    AWGRelays.options(api).then(options=>{
      if(!modal.open || profile!==current)return;
      current.options=options;
      bindProfileRelay();
    });
  } catch(e) {
    if(modal.open && pending.isConnected) { pending.textContent=e.message; motion.result(pending,true); }
  }
}
function bindProfileRelay(){
  const current=profile;
  const slot=$('.profile-relay',modal);
  if(!current?.options || !slot)return;
  AWGRelays.picker(slot,current.options,current.relayId,esc,async relayId=>{
    const data=await api(current.path,'POST',relayId?{relayId}:{});
    if(!modal.open || !slot.isConnected || profile!==current)return;
    if(!data?.config || !data.url)throw new Error(tr('Не удалось получить профиль.','Could not load the profile.'));
    profile={...data,path:current.path,name:current.name,tab:current.tab,qrIndex:0,options:current.options,relayId};
    renderProfile();
    $('#profile-relay',modal)?.focus({preventScroll:true});
  });
}
function validQR(src){return typeof src==='string'&&/^data:image\/png;base64,[A-Za-z0-9+/=\r\n]+$/.test(src);}
function renderProfile(){
  if(!profile||!modal.open)return;modal.classList.add('profile-modal');
  const isConf=profile.tab==='conf',value=isConf?profile.config:profile.url,images=(isConf?[profile.qr]:(Array.isArray(profile.vpnQR)?profile.vpnQR:[])).filter(validQR);
  profile.qrIndex=Math.max(0,Math.min(profile.qrIndex||0,images.length-1));
  const current=images[profile.qrIndex],multi=!isConf&&images.length>1,prev=profile.qrIndex===0?'disabled':'',next=profile.qrIndex===images.length-1?'disabled':'';
  const pages=multi?`<div class="qr-pages"><button class="button secondary" data-action="qr-prev" ${prev}>← ${tr('Назад','Back')}</button><strong aria-live="polite">${profile.qrIndex+1} / ${images.length}</strong><button class="button secondary" data-action="qr-next" ${next}>${tr('Далее','Next')} →</button></div>`:'';
  const zoomPages=multi?`<div class="qr-zoom-pages"><button class="icon-button" data-action="qr-prev" ${prev} aria-label="${tr('Предыдущий QR-код','Previous QR code')}">←</button><strong aria-live="polite">${profile.qrIndex+1} / ${images.length}</strong><button class="icon-button" data-action="qr-next" ${next} aria-label="${tr('Следующий QR-код','Next QR code')}">→</button></div>`:'';
  const hint=isConf?tr('Отсканируйте QR-код или скачайте конфигурацию.','Scan the QR code or download the configuration.'):multi?tr('Сканируйте коды по порядку или откройте ссылку в совместимом приложении.','Scan the codes in order or open the link in a compatible app.'):tr('Отсканируйте QR-код или откройте ссылку в совместимом приложении.','Scan the QR code or open the link in a compatible app.');
  modal.innerHTML=`<div class="modal-inner profile-layout">
    <div class="qr-zoom-bar"><button class="button secondary" data-action="qr-zoom-close">✕ ${tr('Закрыть','Close')}</button>${zoomPages}</div>
    <div class="profile-display"><div class="profile-qr">${current?`<button class="profile-qr-action" type="button" data-action="qr-zoom" aria-label="${tr('Увеличить QR-код','Enlarge QR code')}"><img src="${current}" alt="${tr('QR-код профиля','Profile QR code')} ${profile.qrIndex+1} ${tr('из','of')} ${images.length}"><span class="qr-expand-hint">⛶ ${tr('Увеличить QR-код','Enlarge QR code')}</span></button>`:`<div class="notice profile-qr-placeholder">${isConf?tr('QR-код недоступен. Скачайте .conf или перейдите к vpn://.','QR code unavailable. Download the .conf file or switch to vpn://.'):tr('QR-код недоступен.','QR code unavailable.')}</div>`}</div></div>
    <div class="profile-info">
      <div class="modal-head"><div><h2 id="modal-title">${tr('Профиль подключения','Connection profile')}</h2><p>${esc(profile.name)} · ${tr('используйте только на доверенном устройстве','use only on a trusted device')}</p></div><button class="icon-button" data-action="close-modal" aria-label="${tr('Закрыть','Close')}">${icon('close')}</button></div>
      <div class="profile-relay field" hidden></div>
      <div class="tabs-line"><button class="button ${isConf?'subtle':'secondary'}" data-action="profile-conf">${tr('Файл .conf','.conf file')}</button><button class="button ${!isConf?'subtle':'secondary'}" data-action="profile-vpn">${tr('Ссылка vpn://','vpn:// link')}</button></div>
      <p class="help">${hint}</p>${pages}
      <sakuga-copy class="profile-data" label="${isConf?tr('Копировать конфигурацию','Copy configuration'):tr('Копировать ссылку vpn://','Copy vpn:// link')}"></sakuga-copy>
      ${isConf?`<div class="button-row"><button type="button" class="button" data-action="download-profile">${icon('download')} ${tr('Скачать .conf','Download .conf')}</button></div>`:''}
    </div>
  </div>`;
  $('sakuga-copy',modal).value = value || '';
  bindProfileRelay();
  motion.profile(modal.classList.contains('profile-zoom'));
}
function profileZoom(on){if(!modal.open||!profile)return;modal.classList.toggle('profile-zoom',on);motion.profile(on);requestAnimationFrame(()=>$(on?'[data-action="qr-zoom-close"]':'[data-action="qr-zoom"]',modal)?.focus({preventScroll:true}));}
modal.addEventListener('cancel',e=>{if(modal.classList.contains('profile-zoom')){e.preventDefault();profileZoom(false);}});

function downloadProfile(){const name=String(profile.name||'awg').replace(/[^a-zA-Z0-9а-яА-ЯёЁ_.-]+/g,'_').slice(0,80)||'awg';const url=URL.createObjectURL(new Blob([profile.config||''],{type:'text/plain;charset=utf-8'}));const a=document.createElement('a');a.href=url;a.download=`${name}.conf`;document.body.append(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);motion.result($('[data-action="download-profile"]'));}
modal.addEventListener('close',()=>{if(modal.open)return;profile=null;modal.innerHTML='';modal.classList.remove('profile-modal','profile-zoom');});

function dnsHead(subtitle){
  return head(tr('ЗАЩИТА И МАРШРУТИЗАЦИЯ','PROTECTION AND ROUTING'),tr('DNS-фильтр','DNS filter'),subtitle);
}
function renderDNSLoading(){
  view.innerHTML=dnsHead(tr('Управляйте списками блокировки и маршрутами запросов.','Manage blocklists and DNS routes.'))+
    `<div class="card empty">${tr('Загружаем настройки DNS…','Loading DNS settings…')}</div>`;
}
async function loadDNS(){
  try{
    state.dns=await api('/dns');
    if(state.page==='dns')renderDNS();
  }catch(e){
    if(e.name!=='AbortError'&&state.page==='dns'){
      view.innerHTML=dnsHead(tr('Управляйте списками блокировки и маршрутами запросов.','Manage blocklists and DNS routes.'))+
        `<div class="card empty"><strong>${tr('Не удалось загрузить DNS','Could not load DNS settings')}</strong>${esc(e.message)}<p><button class="button secondary" data-action="reload-dns">${tr('Повторить','Retry')}</button></p></div>`;
    }
  }
}
function dnsTimePicker(time) {
  const [hours,minutes]=time.split(':');
  return `<form class="dns-clock" id="dns-clock" aria-labelledby="dns-clock-title">
    <strong id="dns-clock-title">${tr('Время обновления','Update time')}</strong>
    <div class="dns-clock-fields">
      <div><small>${tr('Часы','Hours')}</small><sakuga-stepper name="hours" min="0" max="23" value="${esc(hours)}"></sakuga-stepper></div>
      <b aria-hidden="true">:</b>
      <div><small>${tr('Минуты','Minutes')}</small><sakuga-stepper name="minutes" min="0" max="59" value="${esc(minutes)}"></sakuga-stepper></div>
    </div>
    <input id="update-time" name="updateTime" type="hidden" value="${esc(time)}">
    <output role="status">${tr('По времени сервера','Server time')} · ${esc(AWGClock.defaultZone())}</output>
  </form>`;
}

function setupDNSClock(){
  const form=$('#dns-clock'), field=form.elements.updateTime, status=$('output',form);
  const [hours,minutes]=$$('sakuga-stepper',form);
  for(const [el,label,unit] of [[hours,tr('Часы','Hours'),tr('часы','hours')],[minutes,tr('Минуты','Minutes'),tr('минуты','minutes')]]){
    const root=el.shadowRoot;
    $('[role=spinbutton]',root).setAttribute('aria-label',label);
    for(const [selector,verb] of [['.inc',tr('Увеличить','Increase')],['.dec',tr('Уменьшить','Decrease')]]){
      const button=$(selector,root);
      button.setAttribute('aria-label',verb+' '+unit);
      button.part.add('cap');
    }
    for(const name of ['readout','br','num']){
      for(const node of $$('.'+name,root))node.part.add(name);
    }
  }
  let saved=field.value, writing=false;
  form.addEventListener('submit',e=>e.preventDefault());
  form.addEventListener('change',async()=>{
    field.value=[hours.value,minutes.value].map(n=>String(n).padStart(2,'0')).join(':');
    if(writing)return;
    writing=true;
    try{
      // Coalesce rapid presses. An older response must never undo a later step.
      while(field.value!==saved){
        const updateTime=field.value;
        status.removeAttribute('data-error');
        status.textContent=tr('Сохраняем…','Saving…');
        try{
          const data=await api('/dns','PATCH',{updateTime});
          if(data.updateTime!==updateTime)throw new Error(tr('Сервер не подтвердил новое время','The server did not confirm the new time'));
          saved=updateTime;
          if(state.dns)state.dns.updateTime=saved;
        }catch(error){
          if(error.name==='AbortError')return;
          if(field.value!==updateTime)continue;
          field.value=saved;
          [hours.value,minutes.value]=saved.split(':');
          status.setAttribute('data-error','');
          status.textContent=tr('Не удалось сохранить время','Could not save the update time');
          return;
        }
      }
      status.textContent=tr('Сохранено','Saved')+' · '+AWGClock.defaultZone();
    }finally{writing=false;}
  });
}

// Keep the two canvas-backed controls across DNS list re-renders.
let maintenance;
const maintenanceIdle=()=>tr('Удерживайте кнопку около секунды','Hold the button for about one second');
const maintenanceWorking=()=>tr('Выполняется…','Working…');
let maintenanceNote=maintenanceIdle;
function setupDNSMaintenance(){
  const slot=$('#dns-maintenance');
  const controls=[
    ['dns-clear-cache','/dns/cache/clear',tr('Очистить кэш DNS','Clear DNS cache'),
      ()=>tr('Кэш очищен','Cache cleared'),()=>tr('Кэш ответов AWG DNS очищен','AWG DNS response cache cleared')],
    ['dns-reset-stats','/dns/stats/reset',tr('Сбросить счётчики','Reset counters'),
      ()=>tr('Счётчики сброшены','Counters reset'),()=>tr('Счётчики запросов и блокировок сброшены','Query and block counters reset')]
  ];
  if(maintenance){
    slot.replaceWith(maintenance);
  }else{
    maintenance=slot;
    slot.innerHTML=`<div class="panel-head"><div><h2></h2><p role="status"></p></div></div>
      ${controls.map(([id])=>`<sakuga-hold-button id="${id}"></sakuga-hold-button>`).join('')}`;
    for(const [id,path,,done,message] of controls)setupDNSHold($('#'+id),path,done,message);
    const cancel=()=>{
      for(const el of $$('sakuga-hold-button',slot))if(el.holding)el.reset();
    };
    window.addEventListener('blur',cancel);
    document.addEventListener('visibilitychange',()=>{if(document.hidden)cancel();});
  }
  $('h2',maintenance).textContent=tr('Кэш и статистика','Cache and statistics');
  $('[role=status]',maintenance).textContent=maintenanceNote();
  for(const [id,,label,done] of controls){
    const el=$('#'+id,maintenance),btn=$('button[part=button]',el.shadowRoot);
    if(el.holding)el.reset();
    const working=maintenanceWorking();
    el.setAttribute('label',label);
    el.setAttribute('done-label',working);
    el.baseLabel=label;
    el.doneLabel=el.done&&!el.hasAttribute('aria-busy')?done():working;
    el.txt.textContent=el.done?el.doneLabel:label;
    btn.setAttribute('aria-label',label);
    btn.setAttribute('aria-description',tr('Удерживайте кнопку, пробел или Enter около секунды','Hold the button, Space, or Enter for about one second'));
  }
}

function setupDNSHold(el,path,done,message){
  const root=el.shadowRoot, btn=$('button[part=button]',root);
  $('.demo-btn',root).remove();
  $('.chk',root).part.add('check');
  let key='';
  const cancel=()=>{key='';if(el.holding)el.reset();};
  // Replace the demo shortcut with a real, cancellable keyboard hold.
  btn.addEventListener('keydown',e=>{
    if(e.key==='Escape'){cancel();return;}
    if(e.key!==' ' && e.key!=='Enter')return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if(e.repeat || el.done || el.holding)return;
    key=e.key;
    el.holding=true;
    el.sfxDone={};
  },true);
  btn.addEventListener('keyup',e=>{if(key===e.key)cancel();});
  btn.addEventListener('blur',cancel);
  btn.addEventListener('lostpointercapture',cancel);
  btn.addEventListener('pointerdown',e=>{
    if(el.done || el.holding || !e.isPrimary || e.button!==0)e.stopImmediatePropagation();
  },true);
  btn.addEventListener('pointermove',e=>{
    if(!el.holding || key || !btn.hasPointerCapture(e.pointerId))return;
    const b=btn.getBoundingClientRect();
    if(e.clientX<b.left || e.clientX>b.right || e.clientY<b.top || e.clientY>b.bottom)cancel();
  });
  el.addEventListener('confirm',async()=>{
    key='';
    if(!el.isConnected || !isAdmin() || state.page!=='dns' || el.hasAttribute('aria-busy'))return;
    el.setAttribute('aria-busy','true');
    btn.setAttribute('aria-disabled','true');
    const note=$('[role=status]',maintenance);
    note.removeAttribute('data-error');
    maintenanceNote=maintenanceWorking;
    note.textContent=maintenanceNote();
    const reset=()=>{
      el.reset();
      el.doneLabel=el.getAttribute('done-label');
      btn.removeAttribute('aria-disabled');
    };
    try{
      const data=await api(path,'POST',{});
      if(state.dns && path==='/dns/stats/reset'){
        for(const name of ['queries','blocked']){
          state.dns[name]=data[name];
          const metric=$('#dns-'+name);
          if(metric)metric.textContent=number(data[name]);
        }
      }
      el.doneLabel=done();
      el.txt.textContent=el.doneLabel;
      maintenanceNote=message;
      note.textContent=maintenanceNote();
      window.SakugaFX.later(1600,reset);
    }catch(error){
      reset();
      if(error.name!=='AbortError'){
        note.setAttribute('data-error','');
        maintenanceNote=error.describe ?? (()=>error.message);
        note.textContent=maintenanceNote();
      }
    }finally{el.removeAttribute('aria-busy');}
    if(maintenanceNote===message){
      window.SakugaFX.later(3500,()=>{
        if(maintenanceNote===message){
          maintenanceNote=maintenanceIdle;
          note.textContent=maintenanceNote();
        }
      });
    }
  });
}

function renderDNS({keepQuery=false}={}){
  const d=state.dns;
  if(!d||state.page!=='dns')return;
  const query=keepQuery && $('#dns-check-form');
  const lists=d.lists||[],rules=d.rules||[];
  const filterLabel=tr('DNS-фильтрация','DNS filtering');
  view.innerHTML=dnsHead(tr('Контроль запросов и правила для вашей сети.','Manage DNS queries and rules for your network.'))+`
    <div class="stats-strip">
      <div class="card compact-metric"><small>${tr('ВСЕГО ЗАПРОСОВ','TOTAL QUERIES')}</small><strong id="dns-queries">${number(d.queries)}</strong></div>
      <div class="card compact-metric"><small>${tr('ЗАБЛОКИРОВАНО','BLOCKED')}</small><strong id="dns-blocked">${number(d.blocked)}</strong></div>
      <div class="card compact-metric"><small>${tr('СПИСКОВ АКТИВНО','ACTIVE BLOCKLISTS')}</small><strong>${number(lists.filter(x=>x.enabled).length)} / ${number(lists.length)}</strong></div>
    </div>
    <div class="dns-layout">
      <div class="dns-main">
        <section class="card panel">
          <sakuga-tabs id="dns-tabs" label="${tr('Разделы DNS','DNS sections')}" selected="${state.dnsTab==='lists'?0:1}">
            <option value="lists">${tr('Списки блокировки','Blocklists')} (${number(lists.length)})</option>
            <option value="rules">${tr('Маршруты DNS','DNS routes')} (${number(rules.length)})</option>
          </sakuga-tabs>
          <div id="dns-content" role="tabpanel"></div>
        </section>
        <section class="card panel">
          <div class="panel-head"><div><h2>${tr('Проверить запрос','Check a DNS query')}</h2><p>${tr('Узнайте, как DNS обработает домен для конкретного клиента','See how DNS handles a domain for a specific client')}</p></div>${icon('search')}</div>
          <form id="dns-check-form" class="form-grid">
            <div class="field"><label for="check-ip">${tr('IP клиента','Client IP')}</label><sakuga-input id="check-ip" name="ip" placeholder="${tr('IP-адрес клиента','Client IP address')}" required></sakuga-input></div>
            <div class="field"><label for="check-domain">${tr('Домен','Domain')}</label><sakuga-input id="check-domain" name="domain" placeholder="example.com" required></sakuga-input></div>
            <div class="field"><label for="check-type">${tr('Тип запроса','Query type')}</label><select id="check-type" name="type"><option>A</option><option>AAAA</option><option>TXT</option><option>MX</option><option>CNAME</option><option>NS</option></select></div>
            <sakuga-toast class="dns-action" id="dns-check"><button class="button secondary" type="submit">${icon('search')} ${tr('Проверить','Check')}</button></sakuga-toast><div id="check-result" aria-live="polite"></div>
          </form>
        </section>
      </div>
      <aside class="dns-side">
        <section class="card panel">
          <div class="panel-head"><div><h2>${tr('Настройки фильтра','Filter settings')}</h2><p>${tr('Действуют для клиентов с включённым DNS-фильтром','Applies to clients with DNS filtering enabled')}</p></div></div>
          <div class="switch-line"><div><strong>${filterLabel}</strong><small>${tr('Блокировать домены из списков','Block domains on the lists')}</small></div>${toggleHTML(filterLabel,d.enabled,'dns-enabled')}</div>
          <div class="switch-line"><div><strong>${tr('Автообновление','Automatic updates')}</strong><small>${tr('Для списков по URL','For blocklists loaded from a URL')}</small></div>${toggleHTML(tr('Автообновление списков','Update blocklists automatically'),d.autoUpdate,'dns-auto')}</div>
          ${dnsTimePicker(d.updateTime||'04:30')}
        </section>
        <section class="card panel" id="dns-maintenance"></section>
        <section class="card panel"><div class="panel-head"><div><h2>${tr('Как это работает','How it works')}</h2><p>${tr('Чистый и предсказуемый DNS','Clear and predictable DNS')}</p></div>${icon('shield')}</div>
          <div class="notice">${tr('Первый подходящий маршрут сверху вниз имеет приоритет над блокировкой. Если все его резолверы недоступны, вернётся SERVFAIL. Без маршрута действуют списки блокировки и общий резолвер.','The first matching route in the list takes priority over blocking. If all of its resolvers are unavailable, DNS returns SERVFAIL. When no route matches, DNS uses the blocklists and the default resolver.')}</div>
        </section>
      </aside>
    </div>`;
  setupDNSTabs();
  setupDNSAction($('#dns-check'));
  renderDNSContent();
  const form=$('#dns-check-form');
  if(query){
    for(const key of ['ip','domain','type'])form.elements[key].value=query.elements[key].value;
    if(query.answer){
      form.answer=query.answer;
      $('#check-result').innerHTML=dnsResult(form.answer);
    }
  }else $('#check-ip').value=(state.status.clients||[]).map(c=>String(c.ip||'').split('/')[0]).find(isIP)||'';
  AWGFields.bind(form);
  const edited=()=>form.setAttribute('data-edited','');
  form.addEventListener('input',edited);
  form.addEventListener('change',edited);
  if(query?.hasAttribute('data-edited'))edited();
  setupDNSClock();
  setupDNSMaintenance();
  $('#dns-check-form').addEventListener('submit',checkDNS);
}
function dnsImportOptions(){
  return {api,esc,showModal,motion,toast,onSaved(data){state.dns=data;renderDNS();}};
}
function editList(item=null){
  window.AWGDNSImport.editList(item,dnsImportOptions());
}

// Use real form buttons as the light-DOM triggers. The component owns the
// status message, close button and effects, including keyboard activation.
function setupDNSAction(el){
  const root=el.shadowRoot;
  root.prepend(document.createElement('slot'));
  $('.x',root).setAttribute('aria-label',tr('Закрыть уведомление','Dismiss notification'));
  $('.ic',root).part.add('icon');
  $('.msg',root).part.add('message');
}

function dnsFeedback(el,text,error=false){
  if(!el?.isConnected)return;
  updates.dismissNotice();
  for(const other of $$('sakuga-toast.dns-action'))if(other!==el)other.hide();
  el.toggleAttribute('data-error',error);
  $('.ic svg',el.shadowRoot).style.display=error?'none':'';
  el.show(text);
}

async function refreshDNSLists(button){
  if(button.disabled)return;
  const label=$('span',button);
  button.disabled=true;
  label.textContent=tr('Обновляем…','Refreshing…');
  try{
    const data=await api('/dns/refresh','POST',{});
    if(!button.isConnected)return;
    const remote=(data.lists||[]).filter(item=>item.url);
    const failed=remote.filter(item=>item.error);
    state.dns=data;
    renderDNSContent();
    const next=$('#dns-refresh');
    if(failed.length)dnsFeedback(next,tr(`Ошибок обновления: ${number(failed.length)}`,`Refresh errors: ${number(failed.length)}`),true);
    else dnsFeedback(next,remote.length?tr('Списки обновлены','Blocklists refreshed'):tr('Нет списков по URL','No blocklists loaded from a URL'));
  }catch(error){
    if(error.name!=='AbortError')dnsFeedback(button.closest('sakuga-toast'),error.message,true);
  }finally{
    button.disabled=false;
    label.textContent=tr('Обновить','Refresh');
  }
}

function setupDNSTabs(){
  const tabs=$('#dns-tabs');
  tabs.addEventListener('change',event=>{
    if(!isAdmin()||!tabs.isConnected)return;
    state.dnsTab=event.detail.value;
    renderDNSContent();
  });
}

function renderDNSContent(){
  const root=$('#dns-content');
  if(!root || !state.dns || !isAdmin())return;
  const d=state.dns,isLists=state.dnsTab==='lists',rows=isLists?(d.lists||[]):(d.rules||[]);
  const title=isLists?tr('Списки блокировки','Blocklists'):tr('Маршруты DNS','DNS routes');
  root.setAttribute('aria-label',title);
  root.innerHTML=`<div class="panel-head">
    <div><h2>${title}</h2><p>${isLists?tr('Источники рекламных доменов, которые следует блокировать','Sources of advertising domains to block'):tr('Резолверы для отдельных доменов','Resolvers for specific domains')}</p></div>
    <div class="head-actions">${isLists?`
      <sakuga-toast id="dns-refresh" class="dns-action"><button type="button" class="button secondary" data-action="refresh-all" title="${tr('Обновить все списки по URL','Refresh all blocklists loaded from a URL')}">${icon('refresh')} <span>${tr('Обновить','Refresh')}</span></button></sakuga-toast>`:`
      <button type="button" class="button secondary" data-action="import-rules" title="${tr('Импортировать маршруты из файла или по URL','Import routes from a file or URL')}">${icon('download')} ${tr('Импорт','Import')}</button>`}
      <button type="button" class="button" data-action="${isLists?'add-list':'add-rule'}">${icon('plus')} ${tr('Добавить','Add')}</button>
    </div>
  </div>
  ${rows.length?`<p class="sort-instruction">${tr('Перетаскивайте за ручку ⠿ или меняйте порядок стрелками на клавиатуре и кнопками.','Drag the handle ⠿ or use the arrow keys or buttons to reorder.')}</p>
    <sakuga-sortable id="dns-sort" role="list" aria-label="${tr('Порядок DNS','DNS entry order')}"></sakuga-sortable>`:
    `<div class="empty"><strong>${isLists?tr('Списков пока нет','No blocklists yet'):tr('Маршрутов пока нет','No routes yet')}</strong>${isLists?tr('Добавьте URL, файл или свой список доменов.','Add a URL, a file, or your own list of domains.'):tr('Добавьте маршрут вручную или импортируйте из файла или по URL.','Add a route manually or import routes from a file or URL.')}</div>`}`;
  if(isLists)setupDNSAction($('#dns-refresh'));
  const tabs=$('#dns-tabs');
  for(const tab of $$('[role=tab]',tabs.shadowRoot)){
    tab.part.toggle('active',tab.dataset.value===state.dnsTab);
  }
  motion.enter(root);
  const sort=$('#dns-sort');
  if(!sort)return;
  sort.entries=rows.map(item=>{
    const listSource=item.error?`${tr('Ошибка','Error')}: ${window.AWGI18n.error(item.error)}`:item.url||tr('Ручной список','Manual blocklist');
    const count=isLists?number(item.count):'';
    const details=isLists
      ? `${listSource} · ${tr(`${count} доменов`,`Domains: ${count}`)} · ${updated(item.updated)}`
      : `${item.subdomains?tr('Включая поддомены','Including subdomains')+' · ':''}${(item.upstreams||[]).join(', ')||tr('Нет резолверов','No resolvers')}`;
    return {id:item.id,name:isLists?item.name:item.domain,details,error:!!item.error,enabled:item.enabled,refresh:isLists&&!!item.url};
  });
  sort.addEventListener('rowaction',e=>dnsRowAction(e.detail));
  sort.addEventListener('reorder',async e=>{
    const previous=state.dns,ids=e.detail.items;
    sort.style.pointerEvents='none';
    try{
      if(isLists)state.dns=await api('/dns/order','PUT',{ids});
      else{
        const byId=new Map((previous.rules||[]).map(r=>[String(r.id),r]));
        state.dns=await api('/dns/rules','PUT',{rules:ids.map(id=>byId.get(String(id))).filter(Boolean)});
      }
      toast(tr('Порядок сохранён','Order saved'));
    }catch(ex){
      if(!sort.isConnected)return;
      state.dns=previous;
      renderDNSContent();
      reportError(ex);
    }finally{sort.style.pointerEvents='';}
  });
}
async function dnsRowAction({id,action}){
  const isLists=state.dnsTab==='lists',items=isLists?state.dns.lists:state.dns.rules;
  const item=(items||[]).find(x=>String(x.id)===String(id));
  if(!item)return;
  if(action==='edit'){
    isLists?editList(item):editRule(item);
    return;
  }
  if(action==='delete'){
    confirmAction(isLists?tr('Удалить список?','Delete blocklist?'):tr('Удалить маршрут?','Delete route?'),isLists?item.name:item.domain,
      isLists?tr('Список перестанет участвовать в фильтрации.','The list will no longer be used for filtering.'):
        tr('Запросы больше не будут направляться по этому правилу.','Queries will no longer be routed by this rule.'),async()=>{
        if(isLists)state.dns=await api(`/dns/lists/${encodeURIComponent(id)}`,'DELETE',{});
        else state.dns=await api('/dns/rules','PUT',{rules:state.dns.rules.filter(x=>String(x.id)!==String(id))});
        renderDNS();
        toast(tr('Удалено','Deleted'));
      },tr('Удалить','Delete'));
    return;
  }
  try{
    if(action==='refresh')state.dns=await api('/dns/refresh','POST',{id});
    if(action==='toggle'){
      if(isLists)state.dns=await api(`/dns/lists/${encodeURIComponent(id)}`,'PATCH',{enabled:!item.enabled});
      else state.dns=await api('/dns/rules','PUT',{rules:state.dns.rules.map(x=>String(x.id)===String(id)?{...x,enabled:!x.enabled}:x)});
    }
    renderDNS();
    const failed=action==='refresh'&&(state.dns.lists||[]).find(x=>String(x.id)===String(id))?.error;
    if(failed)toast(`${tr('Ошибка обновления','Refresh failed')}: ${window.AWGI18n.error(failed)}`,true);
    else toast(action==='refresh'?tr('Список обновлён','Blocklist refreshed'):tr('Настройка сохранена','Setting saved'));
  }catch(e){reportError(e);}
}
async function toggleDNS(el){const field=el.dataset.action==='dns-enabled'?'enabled':'autoUpdate',old=!!state.dns[field],next=el.checked;const unlock=lockSwitch(el);try{state.dns=await api('/dns','PATCH',{[field]:next});toast(tr('Настройка сохранена','Setting saved'));}catch(e){el.checked=old;reportError(e);}finally{unlock();}}
function dnsResult(r) {
  const failed = r.rcode==='SERVFAIL';
  const title = r.blocked ? tr('Запрос заблокирован','Query blocked') : failed ? tr('Не удалось получить ответ','Could not get a response') : tr('Запрос обработан','Query processed');
  const filtered = r.filtered && r.blocked && r.list && !r.rule && !r.blockedCname;
  const lines = [tr('Фильтрация','Filtering')+': '+(filtered?tr('да','yes'):tr('нет','no'))];
  if (r.blockedCname) lines.push(tr('Заблокирован CNAME','Blocked CNAME')+': '+r.blockedCname);
  if (r.blocked && r.list) lines.push(tr('Список блокировки','Blocklist')+': '+r.list);
  if (r.rule) {
    if (r.upstream) lines.push(tr('Перенаправлено на','Routed to')+': '+r.upstream);
    lines.push(tr('Маршрут DNS','DNS route')+': '+r.rule);
  } else if (r.upstream) lines.push(tr('Резолвер','Resolver')+': '+r.upstream);
  lines.push(tr('Ответ','Response')+': '+((r.answers||[]).join(', ') || r.rcode || tr('нет данных','no data')));
  const elapsed=r.ms==null?'—':Number(r.ms).toLocaleString(locale());
  lines.push(tr('Время','Time')+': '+elapsed+' '+tr('мс','ms')+' · '+(r.cached?tr('из кеша','cached'):tr('не из кеша','uncached')));
  return '<div class="result-box"><strong>'+title+'</strong><br>'+lines.map(esc).join('<br>')+'</div>';
}
async function checkDNS(e) {
  e.preventDefault();
  const f=e.currentTarget, button=$('[type=submit]',f), out=$('#check-result');
  const notice=$('#dns-check',f);
  if(button.disabled)return;
  button.disabled=true;
  f.answer=null;
  out.replaceChildren();
  try {
    const ip=f.elements.ip.value.trim();
    if(!isIP(ip)) throw new Error(tr('Укажите корректный IP-адрес клиента','Enter a valid client IP address'));
    const query={ip,domain:f.elements.domain.value.trim(),type:f.elements.type.value};
    const r=await api('/dns/check','POST',query);
    if(!f.isConnected)return;
    if(Object.entries(query).some(([key,value])=>f.elements[key].value.trim()!==value))return;
    f.removeAttribute('data-edited');
    f.answer=r;
    out.innerHTML=dnsResult(r);
    const failed=r.rcode==='SERVFAIL';
    dnsFeedback(notice,failed?tr('Сбой резолвера','Resolver failure'):r.blocked?tr('Запрос заблокирован','Query blocked'):tr('Запрос проверен','Query checked'),failed);
    motion.result(out.firstElementChild,r.rcode==='SERVFAIL');
  } catch(ex) {
    if(!f.isConnected || ex.name==='AbortError')return;
    dnsFeedback(notice,tr('Ошибка проверки','Query check failed'),true);
    out.innerHTML='<div class="form-error" role="alert">'+esc(ex.message)+'</div>';
    motion.result(out.firstElementChild,true);
  } finally { button.disabled=false; }
}

function editRule(item=null){
  const editing=!!item;
  showModal(editing?tr('Изменить маршрут','Edit route'):tr('Новый маршрут','New route'),tr('Для первого совпавшего правила используется указанный резолвер.','DNS uses the resolvers in the first matching rule.'),`
    <div class="field"><label for="rule-domain">${tr('Домен','Domain')}</label><sakuga-input id="rule-domain" name="domain" value="${esc(item?.domain||'')}" placeholder="example.com" required></sakuga-input><small>${tr('Шаблон *.example.com совпадает только с поддоменами.','The *.example.com pattern matches subdomains only.')}</small></div>
    <sakuga-checkbox class="checkbox-label" name="subdomains" ${item?.subdomains?'checked':''}>${tr('Включая поддомены','Include subdomains')}</sakuga-checkbox>
    <div class="field"><label for="rule-upstreams">${tr('Резолверы','Resolvers')}</label><sakuga-input multiline id="rule-upstreams" name="upstreams" required placeholder="1.1.1.1\nudp://8.8.8.8:53\ntcp://9.9.9.9:53\ntls://dns.google?bootstrap=8.8.8.8\nhttps://cloudflare-dns.com/dns-query\nquic://dns.adguard-dns.com">${esc((item?.upstreams||[]).join('\n'))}</sakuga-input><small>${tr('До 6 адресов, каждый с новой строки. udp:// и tcp:// принимают IP; tls://, https:// и quic:// — IP или домен. Для bootstrap можно добавить ?bootstrap=1.1.1.1.','Enter up to 6 addresses, one per line. Use IP addresses with udp:// and tcp://. Use an IP address or domain with tls://, https://, and quic://. To set a bootstrap resolver, append ?bootstrap=1.1.1.1.')}</small></div><sakuga-checkbox class="checkbox-label" name="enabled" ${!editing||item.enabled?'checked':''}>${tr('Правило включено','Rule enabled')}</sakuga-checkbox>`,async f=>{
      const domain=f.elements.domain.value.trim(),upstreams=f.elements.upstreams.value.split(/\r?\n/).map(x=>asUpstream(x.trim())).filter(Boolean);
      if(!domain||!upstreams.length)throw new Error(tr('Укажите домен и хотя бы один резолвер','Enter a domain and at least one resolver'));
      if(upstreams.length>6)throw new Error(tr('Можно указать не более 6 резолверов','Enter no more than 6 resolvers'));
      const rule={id:item?.id||'',domain,subdomains:f.elements.subdomains.checked,upstreams,enabled:f.elements.enabled.checked};
      const rules=editing?state.dns.rules.map(x=>String(x.id)===String(item.id)?rule:x):[...(state.dns.rules||[]),rule];
      state.dns=await api('/dns/rules','PUT',{rules});
      renderDNS();
      toast(editing?tr('Маршрут сохранён','Route saved'):tr('Маршрут добавлен','Route added'));
    },editing?tr('Сохранить','Save'):tr('Добавить','Add'));
}

let warpBusy = false;
let warpVersion = 0;
let warpInfo = null;
function mountWarp(){
  const card=$('#warp-card');
  warpInfo=null;
  card.innerHTML=`<div class="panel-head"><div><h2>Cloudflare WARP</h2><p>${tr('Автоматический выбор выхода для VPN','Automatic VPN egress selection')}</p></div>
    ${isAdmin()?toggleHTML(tr('Включить WARP на сервере','Enable WARP on the server'),false,'server-warp','server'):icon('globe')}</div>
    <div class="warp-path" aria-label="${tr('Приоритет подключения','Connection priority')}">
      <span data-route="wgcf">wgcf</span><i>→</i><span data-route="masque">MASQUE</span><i>→</i><span data-route="direct">${tr('Напрямую','Direct')}</span>
    </div>
    <div class="detail-list" id="warp-connection" aria-live="polite"></div>
    <p class="warp-hint">${tr('Управляйте исключениями в разделе «Клиенты». Если оба туннеля недоступны, трафик пойдёт через IP сервера.','Manage exceptions in Clients. If neither tunnel is available, traffic exits through the server IP address.')}</p>`;
  const toggle=card.querySelector('sakuga-toggle');
  if(!toggle)return;
  toggle.disabled=true;
  toggle.addEventListener('change',()=>{
    if(!isAdmin()||!warpInfo||warpBusy)return;
    const next=toggle.checked;
    if(next&&!warpInfo.consent){
      toggle.checked=false;
      const terms=`<a href="https://www.cloudflare.com/application/terms/" target="_blank" rel="noopener noreferrer">${tr('условия Cloudflare','Cloudflare terms')}</a>`;
      showModal(tr('Включить Cloudflare WARP?','Enable Cloudflare WARP?'),tr('Первая регистрация','First-time registration'), `
        <div class="notice">${tr('Сначала подключится wgcf. Если он недоступен, шлюз попробует MASQUE. Каждый способ регистрируется в Cloudflare при первом использовании. Во время переключения возможен прямой выход через IP сервера.','The gateway tries wgcf first and falls back to MASQUE if needed. Each method registers with Cloudflare on first use. While switching, traffic may exit directly through the server IP address.')}</div>
        <sakuga-checkbox class="checkbox-label" name="accept" required><span>${tr(`Я принимаю ${terms} для обеих регистраций.`,`I accept the ${terms} for both registrations.`)}</span></sakuga-checkbox>`,
        async form=>{if(!form.elements.accept.checked)throw new Error(tr('Подтвердите согласие с условиями Cloudflare','Confirm that you accept the Cloudflare terms'));await changeWarp(true,true);},
        tr('Зарегистрировать и включить','Register and enable'));
    }else changeWarp(next,false).catch(reportError);
  });
}
function displayWarp(data){
  const card=$('#warp-card');if(!card)return;
  const toggle=card.querySelector('sakuga-toggle');
  if(toggle){
    warpInfo=data;
    if(toggle.checked!==data.enabled)toggle.checked=data.enabled;
    toggle.disabled=warpBusy;
  }
  card.querySelectorAll('[data-route]').forEach(n=>n.classList.toggle('selected',data.active===n.dataset.route));
  const exits={wgcf:'wgcf',masque:'MASQUE',direct:tr('Прямой выход','Direct egress')};
  const gatewayLabels={
    off:tr('Выключен','Off'),connecting:tr('Подключение…','Connecting…'),connected:tr('Подключён','Connected'),
    error:tr('Ошибка','Error'),unavailable:tr('Нет связи','Unavailable')
  };
  const gateways=['wgcf','masque'].map(key=>{
    const g=data[key]||{};
    return `<div class="detail-row"><span>${exits[key]}</span><strong class="${g.healthy?'good-text':''}">${esc(gatewayLabels[g.state]||'—')}</strong></div>`+
     (isAdmin()&&g.error&&data.enabled?`<div class="warp-error">${esc(window.AWGI18n.error(g.error))}</div>`:'');
  });
  $('#warp-connection').innerHTML=`<div class="detail-row"><span>${tr('Состояние','Status')}</span><strong>${data.enabled?tr('Включён','Enabled'):tr('Выключен','Disabled')}</strong></div>
   <div class="detail-row"><span>${tr('Текущий выход','Current egress')}</span><strong>${esc(exits[data.active]||'—')}</strong></div>`+gateways.join('')+
   (isAdmin()&&data.error?'<div class="warp-error">'+esc(window.AWGI18n.error(data.error))+'</div>':'');
}
async function refreshWarp(){
  const card=$('#warp-card');if(!card||warpBusy)return;
  const version=++warpVersion;
  try{const data=await api('/warp');if(version===warpVersion&&card.isConnected)displayWarp(data);}
  catch{if(card.isConnected&&version===warpVersion){$('#warp-connection').textContent=tr('Статус WARP временно недоступен','WARP status is temporarily unavailable');const toggle=card.querySelector('sakuga-toggle');if(toggle)toggle.disabled=true;}}
}
async function changeWarp(enabled,accept){
  if(!isAdmin()||warpBusy)return;
  const card=$('#warp-card'),toggle=card.querySelector('sakuga-toggle');
  const version=++warpVersion;
  warpBusy=true;const unlock=lockSwitch(toggle);
  try{
    const data=await api('/warp','PUT',{enabled,accept});
    if(card.isConnected)displayWarp(data);
    toast(data.enabled?tr('WARP включён. Проверяем туннели…','WARP enabled. Checking tunnels…'):tr('Выбран прямой выход','Direct egress selected'));
  }catch(e){toggle.checked=warpInfo?.enabled??false;throw e;}
  finally{unlock();if(version===warpVersion){warpBusy=false;refreshWarp();}}
}

function accountRow(account, own=false){
  const name=esc(account.username);
  return `<div class="account-row">
    <span class="avatar" aria-hidden="true">${esc(initials(account.username))}</span>
    <div class="account-label"><strong>${name}</strong>${own&&isAdmin()?`<span>${tr('Вы','You')}</span>`:''}
      <small>${esc(roles[account.role])}</small>
    </div>
    ${own?`<div class="account-language">
      <label for="account-language">${tr('Язык панели','Panel language')}</label>
      <sakuga-select id="account-language" value="${AWGI18n.language}">
        <option value="RU">Русский</option>
        <option value="EN">English</option>
      </sakuga-select>
    </div>`:''}
    ${own?`<button type="button" class="button secondary" data-action="change-password">${icon('lock')}${tr('Сменить пароль','Change password')}</button>`:
      `<button type="button" class="button secondary" data-action="reset-password" aria-label="${tr(`Сбросить пароль для ${name}`,`Reset password for ${name}`)}">${tr('Сбросить пароль','Reset password')}</button>`}
  </div>`;
}

function accountPanel(){
  return `<section class="card panel settings-card account-panel" aria-labelledby="accounts-title">
    <div class="panel-head">
      <h2 id="accounts-title">${isAdmin()?tr('Учётные записи панели','Panel accounts'):tr('Моя учётная запись','My account')}</h2>
      ${isAdmin()?`<button type="button" class="button" data-action="create-account">${icon('plus')}${tr('Создать учётную запись','Create account')}</button>`:''}
    </div>
    ${accountRow(state.account,true)}
    ${isAdmin()?'<div id="other-accounts"></div>':''}
  </section>`;
}

async function loadAccounts(){
  const list=$('#other-accounts');
  if(!isAdmin() || !list)return;
  list.innerHTML=`<p class="help" role="status">${tr('Загружаем список…','Loading accounts…')}</p>`;
  const pending=list.firstElementChild;
  try{
    const {accounts}=await api('/accounts');
    if(!pending.isConnected)return;
    const others=accounts.filter(account=>account.id!==state.account.id);
    list.innerHTML=others.map(account=>accountRow(account)).join('');
    $$('[data-action="reset-password"]',list).forEach((button,index)=>{
      button.addEventListener('click',()=>editPassword(others[index]));
    });
  }catch(error){
    if(!pending.isConnected)return;
    list.innerHTML=`<div class="account-row"><div class="form-error" role="alert">${esc(error.message)}</div>
      <button type="button" class="button secondary" data-action="reload-accounts">${tr('Повторить','Retry')}</button></div>`;
    $('button',list).addEventListener('click',loadAccounts);
  }
}

function passwordFields(autofocus=false){
  return `<div class="field"><label for="new-password">${tr('Новый пароль','New password')}</label>
      <sakuga-input id="new-password" name="password" type="password" autocomplete="new-password" minlength="8" aria-describedby="password-help modal-error" required ${autofocus?'autofocus':''}></sakuga-input>
      <small id="password-help">${tr('От 8 до 256 символов.','8–256 characters.')}</small>
    </div>
    <div class="field"><label for="repeat-password">${tr('Повторите новый пароль','Repeat new password')}</label>
      <sakuga-input id="repeat-password" name="repeatPassword" type="password" autocomplete="new-password" minlength="8" aria-describedby="modal-error" required></sakuga-input>
    </div>`;
}

function newPassword(form){
  const {password,repeatPassword}=form.elements;
  const length=[...password.value].length;
  if(length<8 || length>256){
    password.focus();
    throw new Error(tr('В пароле должно быть от 8 до 256 символов.','The password must be 8–256 characters long.'));
  }
  if(/^\p{White_Space}+$/u.test(password.value) || password.value.includes('\0')){
    password.focus();
    throw new Error(tr('Пароль не может состоять только из пробелов или содержать нулевой символ.','The password cannot consist only of whitespace or contain a null character.'));
  }
  if(password.value!==repeatPassword.value){
    repeatPassword.focus();
    throw new Error(tr('Пароли не совпадают.','The passwords do not match.'));
  }
  return password.value;
}

function createAccount(){
  if(!isAdmin())return;
  showModal(tr('Новая учётная запись','New account'),tr('Доступ к веб-панели','Web panel access'),`
    <div class="field"><label for="account-username">${tr('Имя пользователя','Username')}</label>
      <sakuga-input id="account-username" name="username" autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby="username-help modal-error" required autofocus></sakuga-input>
      <small id="username-help">${tr('До 64 символов. Допустимы буквы, цифры, точка, дефис и подчёркивание.','Up to 64 characters. Use letters, digits, periods, hyphens, or underscores.')}</small>
    </div>
    <div class="field"><label for="account-role">${tr('Уровень доступа','Access level')}</label>
      <sakuga-select id="account-role" name="role" placeholder="${tr('Выберите уровень доступа','Select an access level')}" aria-describedby="role-help" required>
        <option value="administrator">${roles.administrator}</option>
        <option value="moderator">${roles.moderator}</option>
      </sakuga-select>
      <small id="role-help">${tr('Администратор управляет всей панелью. Модератор управляет VPN-клиентами, просматривает состояние сервера и измеряет скорость.','Administrators manage the entire panel. Moderators manage VPN clients, view server status, and run speed tests.')}</small>
    </div>${passwordFields()}`,async form=>{
    const username=form.elements.username.value;
    const role=form.elements.role.value;
    if(!/^[\p{L}\p{Nd}._-]{1,64}$/u.test(username)){
      form.elements.username.focus();
      throw new Error(tr('Проверьте длину имени и допустимые символы.','Check the username length and allowed characters.'));
    }
    if(!Object.hasOwn(roles,role))throw new Error(tr('Выберите уровень доступа.','Select an access level.'));
    await api('/accounts','POST',{username,role,password:newPassword(form)});
    toast(tr('Учётная запись создана','Account created'));
    loadAccounts();
  },tr('Создать','Create'));
}

function editPassword(account){
  const own=account.id===state.account.id;
  if(!own && !isAdmin())return;
  const title=own?tr('Сменить пароль','Change password'):tr('Сбросить пароль','Reset password');
  const notice=own?tr('Вам потребуется снова войти на всех устройствах.','You will need to sign in again on all devices.'):
    tr('Все сеансы пользователя будут завершены.','The user will be signed out of all sessions.');
  showModal(title,`${account.username} · ${notice}`,`
    <input type="hidden" name="username" autocomplete="username" value="${esc(account.username)}">
    ${own?`<div class="field"><label for="current-password">${tr('Текущий пароль','Current password')}</label>
      <sakuga-input id="current-password" name="currentPassword" type="password" autocomplete="current-password" aria-describedby="modal-error" required autofocus></sakuga-input>
    </div>`:''}${passwordFields(!own)}`,async form=>{
    const password=newPassword(form);
    if(own){
      await api('/password','PUT',{currentPassword:form.elements.currentPassword.value,password});
      sessionChannel?.postMessage('changed');
      showLogin(undefined,{passwordChanged:true});
      $('#username').focus();
    }else{
      await api(`/accounts/${encodeURIComponent(account.id)}/password`,'PUT',{password});
      toast(tr(`Пароль пользователя ${account.username} сброшен`,`Password reset for ${account.username}`));
    }
  },title,!own);
}

function renderSettings({localize=false}={}){
  const speed=localize?$('.settings-grid > awg-speed',view):null;
  const management=`<section class="card panel settings-card">
    <div class="panel-head"><div><h2>${tr('Управление сервером','Server management')}</h2><p>${tr('Журнал, время панели и подключение','Event log, panel time, and connection')}</p></div>${icon('settings')}</div>
    <div id="server-preferences"></div>
    <div class="notice">${tr('Перезапуск может ненадолго прервать активные подключения.','Restarting may briefly interrupt active connections.')}</div>
    <div class="button-row" style="margin-top:16px"><button class="button secondary" data-action="restart">${icon('refresh')} ${tr('Перезапустить AWG','Restart AWG')}</button></div>
  </section>`;
  const html=head(tr('ИНФОРМАЦИЯ О СЕРВЕРЕ','SERVER INFORMATION'),tr('Настройки','Settings'),
    tr('Параметры подключения и состояние панели.','Connection settings and panel status.'))+`
    <div class="settings-grid">
      ${accountPanel()}
      <awg-speed></awg-speed>
      <section class="card panel settings-card" id="warp-card"></section>
      ${isAdmin()?'<section class="card panel settings-card" id="relay-settings" aria-labelledby="relay-title"></section>':''}
      ${isAdmin()?'<section class="card panel settings-card" id="native-admin-settings"></section>':''}
      <section class="card panel settings-card">
        <div class="panel-head"><div><h2>${tr('Параметры сети','Network settings')}</h2><p>${tr('Текущая конфигурация сервера','Current server configuration')}</p></div>${icon('globe')}</div>
        <div class="detail-list" id="network-settings"></div>
      </section>
      <section class="card panel settings-card">
        <div class="panel-head"><div><h2>${tr('Безопасность панели','Panel security')}</h2><p>${tr('TLS и доступ к управлению','TLS and management access')}</p></div>${icon('lock')}</div>
        <div class="detail-list" id="tls-settings"></div>
        ${isAdmin() && state.status.certificateManagement !== false?'<div id="certificate-settings"></div>':''}
      </section>
      ${isAdmin()?management:`<section class="card panel settings-card">
        <div class="panel-head"><div><h2>${tr('Личные настройки','Personal settings')}</h2><p>${tr('Время в интерфейсе','Time display')}</p></div>${icon('clock')}</div>
        <div id="server-preferences"></div>
      </section>`}
      <section class="card panel settings-card">
        <div class="panel-head"><div><h2>${tr('О панели','About')}</h2><p>${tr('Состояние и версия','Status and version')}</p></div><span class="server-badge"><span class="status-dot good"></span> AWG</span></div>
        <div class="detail-list" id="about-settings"></div>
        <div id="settings-updates"></div>
      </section>
    </div>`;
  if(speed){
    // Keep the active speed test connected while replacing its siblings.
    const template=document.createElement('template');
    template.innerHTML=html;
    const [heading,nextGrid]=template.content.children;
    const [account,,...cards]=nextGrid.children;
    $('.page-head',view).replaceWith(heading);
    for(const card of [...speed.parentElement.children])if(card!==speed)card.remove();
    speed.before(account);
    speed.after(...cards);
    speed.localize();
  }else view.innerHTML=html;
  $('[data-action="change-password"]').addEventListener('click',()=>editPassword(state.account));
  $('#account-language').addEventListener('change',chooseLanguage);
  AWGEvents.settings(eventContext());
  updates.settings();
  if(isAdmin()){
    $('[data-action="create-account"]').addEventListener('click',createAccount);
    AWGCertificate.mount({...eventContext(),refreshStatus:poll});
    AWGRelays.mount(eventContext());
    AWGNativeAdmin.mount({...eventContext(),serverHost:state.status.host});
    loadAccounts();
  }
  mountWarp();
  updateSettings();
}
function updateSettings(){
  const s=state.status;if(!s||!$('#network-settings'))return;
  refreshWarp();
  const dns=Array.isArray(s.dns)?s.dns.join(', '):s.dns;
  $('#network-settings').innerHTML=`
    <div class="detail-row"><span>${tr('Адрес сервера','Server address')}</span><strong>${esc(s.host||'—')}</strong></div>
    <div class="detail-row"><span>${tr('Порт','Port')}</span><strong>${esc(s.port||'—')}</strong></div>
    <div class="detail-row"><span>${tr('Подсеть','Subnet')}</span><strong>${esc(s.subnet||'—')}</strong></div>
    <div class="detail-row"><span>MTU</span><strong>${esc(s.mtu||'—')}</strong></div>
    <div class="detail-row"><span>DNS</span><strong>${esc(dns||'—')}</strong></div>`;
  const https=location.protocol==='https:';
  const publicHost=s.panelHost||s.host||'—';
  const certificateLabels={trusted:tr('Доверенный','Trusted'),self_signed:tr('Самоподписанный','Self-signed'),untrusted:tr('Недоверенный','Untrusted')};
  const certificate=s.certStaging?tr('Тестовый (staging)','Staging certificate'):certificateLabels[s.certStatus]||tr('Нет данных','No data');
  $('#tls-settings').innerHTML=`
    <div class="detail-row"><span>${tr('Текущее соединение','Current connection')}</span><strong>${https?'HTTPS':'HTTP'} · ${esc(location.hostname)}</strong></div>
    <div class="detail-row"><span>${tr('Внешний адрес панели','Public panel address')}</span><strong>${esc(publicHost)}</strong></div>
    <div class="detail-row"><span>${tr('Внешний сертификат','Public certificate')}</span><strong>${esc(certificate)}</strong></div>
    <div class="detail-row"><span>${tr('Срок внешнего сертификата','Public certificate expiry')}</span><strong>${when(s.expires)}</strong></div>`;
  $('#about-settings').innerHTML=`
    <div class="detail-row"><span>${tr('Версия AmneziaWG','AmneziaWG version')}</span><strong>${esc(s.version||'—')}</strong></div>
    <div class="detail-row"><span>${tr('Время работы','Uptime')}</span><strong>${duration(s.uptime)}</strong></div>
    <div class="detail-row"><span>${tr('Статус','Status')}</span><strong class="${s.healthy?'good-text':''}">${s.healthy?tr('Работает','Operational'):tr('Недоступен','Unavailable')}</strong></div>`;
}
function restart(){
  confirmAction(tr('Перезапустить AWG?','Restart AWG?'),
    tr('Действие может ненадолго прервать соединения.','This may briefly interrupt connections.'),
    tr('Активные клиенты переподключатся после запуска сервера.','Active clients will reconnect after the server starts.'),async()=>{
      await api('/restart','POST',{});
      toast(tr('Команда перезапуска отправлена','Restart command sent'));
      await poll();
    },tr('Перезапустить','Restart'));
}
async function discardDraft(gate,discard){
  const submit=$('[type=submit]',gate),error=$('.form-error',gate);
  if(submit.disabled || discard.disabled)return;
  submit.disabled=discard.disabled=true;
  try{
    await api('/logout','POST',{},AbortSignal.timeout(10000));
    sessionChannel?.postMessage('changed');
    showLogin(undefined,{keepPage:true});
  }catch(err){
    if(!gate.isConnected)return;
    error.describe=()=>tr('Не удалось завершить сеанс. Повторите выход.','Could not sign out. Please try again.');
    error.textContent=error.describe();
  }finally{submit.disabled=discard.disabled=false;}
}
async function logout(){
  try{
    await api('/logout','POST',{});
    sessionChannel?.postMessage('changed');
    showLogin();
  }catch(e){reportError(e);}
}
$('#logout').addEventListener('click',logout);$('#mobile-logout').addEventListener('click',logout);

document.addEventListener('change',e=>{const el=e.target;if(el.matches?.('sakuga-toggle[data-action]')){if(el.dataset.action.startsWith('client-'))toggleClient(el);if(isAdmin()&&el.dataset.action.startsWith('dns-'))toggleDNS(el);}});
document.addEventListener('click',e=>{const action=e.target.closest?.('[data-action]')?.dataset.action;if(!profile)return;if(action==='qr-zoom')profileZoom(true);if(action==='qr-zoom-close')profileZoom(false);if(action==='profile-conf'||action==='profile-vpn')profile.qrIndex=0;if(action==='qr-prev'||action==='qr-next'){profile.qrIndex+=action==='qr-next'?1:-1;renderProfile();if(modal.classList.contains('profile-zoom'))$('[data-action="qr-zoom-close"]',modal)?.focus({preventScroll:true});}});
document.addEventListener('click',async e=>{const el=e.target.closest?.('[data-action]');if(!el||!state.status)return;
  const action=el.dataset.action,id=el.dataset.id;
  if(!isAdmin() && ['reload-dns','add-list','add-rule','import-rules','refresh-all','restart'].includes(action))return;
  switch(action){case 'close-modal':modal.close();break;case 'create-client':createClient();break;case 'edit-client':editClient(id);break;case 'delete-client':deleteClient(id);break;case 'rotate-client':rotateClient(id);break;case 'profile':await showProfile(id);break;case 'profile-conf':if(profile){profile.tab='conf';renderProfile();}break;case 'profile-vpn':if(profile){profile.tab='vpn';renderProfile();}break;case 'download-profile':if(profile)downloadProfile();break;case 'reload-dns':renderDNSLoading();await loadDNS();break;
    case 'add-list':editList();break;
    case 'add-rule':editRule();break;
    case 'import-rules':window.AWGDNSImport.importRoutes(dnsImportOptions());break;
    case 'refresh-all':await refreshDNSLists(el);break;
    case 'restart':restart();break;
  }
});
start();
})();
