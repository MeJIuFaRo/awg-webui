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
const titles={overview:'Обзор',clients:'Клиенты',dns:'DNS-фильтр',backup:'Резервные копии',events:'События',settings:'Настройки'};
const roles = {administrator:'Администратор', moderator:'Модератор'};
const isAdmin = () => state.account?.role === 'administrator';
const sessionChannel = 'BroadcastChannel' in window ? new BroadcastChannel('awg-session') : null;
let requests = new AbortController();

function toast(message,error=false){const n=document.createElement('div');n.className=`toast${error?' error':''}`;n.textContent=message;$('#toasts').append(n);motion.notice(n,error);}
function reportError(error){if(error.name!=='AbortError')toast(error.message,true);}
async function api(path,method='GET',body,scope){
  if (!isAdmin() && (path.startsWith('/dns') || path.startsWith('/backup') || path.startsWith('/accounts') ||
      path.startsWith('/settings/') || path.startsWith('/time/') ||
      path === '/restart' || (path === '/warp' && method !== 'GET'))) {
    throw new Error('Недостаточно прав');
  }
  const signal = scope ? AbortSignal.any([requests.signal,scope]) : requests.signal;
  const options={method,signal,credentials:'same-origin',headers:{Accept:'application/json'}};
  if(method!=='GET'){options.headers['X-AWG']='1';options.headers['Content-Type']='application/json';options.body=JSON.stringify(body??{});}
  let response;
  try{response=await fetch(`/api/v1${path}`,options);}catch{signal.throwIfAborted();throw new Error('Нет связи с сервером');}
  let data={};try{data=await response.json();}catch{}
  // A response (including a 401) from the previous login must never affect the new session.
  signal.throwIfAborted();
  if(response.status===401&&path!=='/login'){
    showLogin(state.account?'Сессия завершена. Войдите снова.':'');
    signal.throwIfAborted();
  }
  if(!response.ok)throw new Error(typeof data.error==='string'?data.error:`Ошибка сервера (${response.status})`);
  return data;
}
function bytes(n,perSecond=false){n=Number(n);if(!Number.isFinite(n)||n<0)return '—';const units=['Б','КБ','МБ','ГБ','ТБ','ПБ'];let i=0;while(n>=1024&&i<units.length-1){n/=1024;i++;}return `${n>=100||i===0?Math.round(n):n.toFixed(n>=10?1:2).replace(/\.0+$/,'')} ${units[i]}${perSecond?'/с':''}`;}
function number(n){return Number(n||0).toLocaleString('ru-RU');}
function duration(sec){sec=Number(sec)||0;if(sec<=0)return '—';const d=Math.floor(sec/86400),h=Math.floor(sec%86400/3600),m=Math.floor(sec%3600/60);return d?`${d} д ${h} ч`:h?`${h} ч ${m} мин`:`${Math.max(m,1)} мин`;}
function when(sec){return sec?AWGClock.format(Number(sec)*1000,{day:'2-digit',month:'short',year:'numeric',hour:'2-digit',minute:'2-digit'}):'Нет данных';}
function updated(date){return date?AWGClock.format(new Date(date),{day:'2-digit',month:'short',hour:'2-digit',minute:'2-digit'}):'ещё не обновлялся';}
function online(c){const t=Number(c.handshake)||0;return !!c.enabled&&t>0&&AWGClock.now()/1000-t<180;}
function isIP(value){const s=String(value||'').trim();if(/^\d+\.\d+\.\d+\.\d+$/.test(s))return s.split('.').every(part=>part.length<=3&&(part==='0'||part[0]!=='0')&&Number(part)<=255);if(!s.includes(':'))return false;try{return new URL(`http://[${s}]/`).hostname.startsWith('[');}catch{return false;}}
function asUpstream(value){return isIP(value)?`udp://${value.includes(':')?`[${value}]`:value}`:value;}
function statusText(c){return !c.enabled?'Отключён':online(c)?'В сети':'Не в сети';}
function initials(name){return String(name||'?').trim().slice(0,2).toLocaleUpperCase('ru-RU');}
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
  return {view,head,api,icon,esc,showModal,toast,reportError,signal:pageScope.signal,applyClock,admin:isAdmin()};
}

function clearSession(){
  pageScope.abort();
  clearInterval(clockTimer);
  clockVersion++;
  AWGClock.reset();
  requests.abort();
  requests = new AbortController();
  if(state.account)history.replaceState(null,'','#overview');
  statusVersion++;
  warpVersion++;
  warpInfo = profile = null;
  warpBusy = false;
  state.account = state.busy = null;
  state.page = 'overview';
  state.dnsTab = 'lists';
  state.client = null;
  state.search = '';
  view.replaceChildren();
  clearInterval(state.timer);state.timer=null;state.status=null;state.dns=null;AWGTraffic.reset();
  if(modal.open)modal.close();
  modal.replaceChildren();
  $('#app').hidden=$('#offline').hidden=true;
  for(const el of $$(adminLinks))el.hidden=true;
  for(const el of $$('#session-name,#session-role,#top-health,#nav-count,#toasts,#login'))el.replaceChildren();
}
function showLogin(message=''){
  clearSession();
  $('#loading').hidden=true;$('#login').hidden=false;
  $('#login').innerHTML=`<div class="login-card"><div class="brand"><span class="brand-mark"><span></span><i></i></span><span class="brand-copy"><strong>AWG<span>.</span></strong><small>CONTROL PLANE</small></span></div><h1>С возвращением</h1><p>Войдите, чтобы управлять своей приватной сетью.</p><form id="login-form" class="form-grid"><div class="field"><label for="username">Имя пользователя</label><sakuga-input id="username" name="username" autocomplete="username" required autofocus></sakuga-input></div><div class="field"><label for="password">Пароль</label><sakuga-input id="password" name="password" type="password" autocomplete="current-password" required></sakuga-input></div><div class="form-error" role="alert">${esc(message)}</div><button class="button full" type="submit">Войти в панель ${icon('chevron')}</button></form></div><div class="login-footer"><span>✳</span> &nbsp;ВАША СЕТЬ. ВАШИ ПРАВИЛА.</div>`;
  AWGFields.bind($('#login-form'));
  motion.enter($('.login-card'),12);
  $('#login-form').addEventListener('submit',async e=>{
    e.preventDefault();
    const form=e.currentTarget,button=$('button',form),error=$('.form-error',form);
    if(button.disabled)return;
    button.disabled=true;error.textContent='';
    try{
      const account=await api('/login','POST',{username:form.username.value,password:form.password.value});
      form.password.value='';
      sessionChannel?.postMessage('changed');
      await start(account);
    }catch(err){
      if(form.isConnected){error.textContent=err.message;motion.result(error,true);}
    }finally{button.disabled=false;}
  });
}
async function start(account){
  $('#loading').hidden=false;$('#login').hidden=true;
  try{
    account ??= await api('/session');
    if(!account.id || !account.username || !Object.hasOwn(roles,account.role))throw new Error('Не удалось определить уровень доступа');
    state.account=account;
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
    updateChrome();
    navigate();
    state.timer=setInterval(poll,6000);
    clockTimer=setInterval(refreshClock,60000);
  }catch(err){if(err.name!=='AbortError')showLogin(err.message);}
}
// All tabs share the same cookie. Re-read the identity instead of trusting a message payload.
function syncSession(){clearSession();start();}
sessionChannel?.addEventListener('message',syncSession);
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
function updateChrome(){const s=state.status;if(!s)return;$('#nav-count').textContent=number((s.clients||[]).length);const h=$('#top-health');h.innerHTML=`<span class="status-dot ${s.healthy?'good':'bad'}"></span><span>${s.healthy?'Сервер работает':'Нет соединения'}</span>`;}
function navigate() {
  if (!state.status) return;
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
      expire(){sessionChannel?.postMessage('changed');showLogin('Войдите в панель заново.');},
      async onRestored(){state.dns=null;AWGTraffic.reset();await reloadStatus();}
    });
  }
}

function trafficPanel(peer=false) {
  return `<section class="card panel traffic-panel">
      <div class="panel-head">
        <div><h2>${peer?'Трафик клиента':'Трафик в реальном времени'}</h2><p>${peer?'Со стороны VPN-сервера · каждые 6 секунд':'Скорость VPN на сервере · обновление каждые 6 секунд'}</p></div>
        <div class="chart-legend">
          <div><span><i class="legend-dot"></i>Приём</span><strong id="rate-rx">—</strong></div>
          <div><span><i class="legend-dot pink"></i>Передача</span><strong id="rate-tx">—</strong></div>
        </div>
      </div>
      ${AWGTraffic.controls()}
      <div class="chart-caption"><span class="chart-unit" aria-hidden="true">Мбит/с</span><span id="chart-note"></span></div>
      <div class="chart-layout">
        <div class="chart-scale" id="chart-scale" aria-hidden="true"></div>
        <div class="chart-wrap" tabindex="0" role="group" aria-label="История трафика. Стрелки влево и вправо для просмотра измерений">
          <svg class="traffic-chart" viewBox="0 0 600 200" preserveAspectRatio="none" role="img" aria-label="Скорость приёма и передачи VPN в Мбит/с">
            <path class="chart-grid" d="M0 0H600M0 50H600M0 100H600M0 150H600M0 200H600"/>
            <path class="chart-grid chart-vertical" id="chart-vertical"/>
            <path class="chart-area" id="chart-area"/><path class="chart-rx" id="chart-rx"/><path class="chart-tx" id="chart-tx"/>
          </svg>
          <i class="chart-point" id="point-rx" hidden></i><i class="chart-point" id="point-tx" hidden></i>
          <div id="chart-marker" hidden></div>
          <div id="chart-tooltip" role="status" hidden></div>
          <div class="chart-empty" id="chart-empty">Собираем первые измерения…</div>
        </div>
        <div class="chart-axis" id="chart-axis"></div>
      </div>
      <div class="chart-foot">
        <div><small>↓ Получено всего</small><strong id="traffic-rx">—</strong></div>
        <div><small>↑ Отправлено всего</small><strong id="traffic-tx">—</strong></div>
        <div><small>Сумма скоростей</small><strong id="traffic-rate">—</strong></div>
      </div>
    </section>`;
}
function renderOverview(){
  view.innerHTML=head('ВАША ПРИВАТНАЯ СЕТЬ','Всё под контролем','Обзор состояния сети и активности в одном месте.',primary('create-client','Добавить клиента'))+`
    <div class="cards summary-grid" id="summary"></div>
    <div class="overview-grid">${trafficPanel()}
    <section class="card panel signal-card"><div class="panel-head"><div><h2>Состояние сервера</h2><p>Ваша точка доступа</p></div><span class="tiny-label">LIVE</span></div><div class="status-orb">${icon('shield')}</div><div class="connection-title" id="connection-title">—</div><div class="connection-sub" id="connection-sub">—</div><div class="detail-list" id="connection-details"></div></section></div>`;
  updateOverview();AWGTraffic.mount();AWGTraffic.refresh(api);
}
function updateOverview(){const s=state.status;if(!s||!$('#summary'))return;const clients=s.clients||[],active=clients.filter(online).length;$('#summary').innerHTML=metric('Состояние',s.healthy?'В сети':'Недоступен',`<span class="status-dot ${s.healthy?'good':'bad'}"></span> ${s.healthy?'Сервер отвечает':'Проверьте сервер'}`,'activity')+metric('Клиенты',number(clients.length),`<span class="up">${number(active)} в сети</span> · всего ${number(clients.length)}`,'users')+metric('Получено',bytes(s.rx),'Входящий трафик','arrow-down')+metric('Отправлено',bytes(s.tx),'Исходящий трафик','arrow-up');
  $('#traffic-rx').textContent=bytes(s.rx);$('#traffic-tx').textContent=bytes(s.tx);$('#connection-title').textContent=s.healthy?'Соединение активно':'Нет соединения';$('#connection-sub').textContent=s.healthy?'Сервер готов к работе':'Проверьте состояние сервера';$('#connection-details').innerHTML=`<div class="detail-row"><span>Адрес</span><strong>${esc(s.host||'—')}${s.port?':'+esc(s.port):''}</strong></div><div class="detail-row"><span>Время работы</span><strong>${duration(s.uptime)}</strong></div><div class="detail-row"><span>Версия</span><strong>${esc(s.version||'—')}</strong></div>`;}
function peerBadge(c) {
  return `<span class="peer-badge ${online(c)?'connected':c.enabled?'':'disabled'}">
    <i class="status-dot ${online(c)?'good':''}"></i>${statusText(c)}</span>`;
}

function peerLink(c) {
  return `<div class="peer-row">
  <a class="peer-link" draggable="false" href="#clients?client=${encodeURIComponent(c.id)}" data-client="${esc(c.id)}">
    <span class="avatar" aria-hidden="true">${esc(initials(c.name))}</span>
    <span class="peer-name"><strong>${esc(c.name)}</strong><small>${esc(c.ip || '—')}</small></span>
    ${peerBadge(c)}
    <span class="peer-volume"><span>${icon('arrow-down')}<span class="sr-only">Получено</span><span class="peer-rx">${bytes(c.rx)}</span></span>
      <span>${icon('arrow-up')}<span class="sr-only">Отправлено</span><span class="peer-tx">${bytes(c.tx)}</span></span></span>
    ${icon('chevron')}
  </a>
  <button type="button" class="peer-menu-trigger" data-client="${esc(c.id)}" aria-expanded="false"
    aria-controls="peer-menu" aria-label="Действия · ${esc(c.name)}">${icon('more')}</button>
  </div>`;
}

function peerAction(id, name, symbol, label) {
  const variant = name === 'profile' ? '' : name === 'delete-client' ? 'secondary remove-peer' : 'secondary';
  return `<button type="button" class="button ${variant}" data-action="${name}" data-id="${esc(id)}">${icon(symbol)}${label}</button>`;
}

function peerSwitches(c, compact = false) {
  return switches.map(([key,label,description]) => `<div class="toggle-group">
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
      <span class="peer-name"><strong></strong><small></small></span>${icon('chevron')}
    </a>
    ${peerAction(c.id,'profile','qr','Профиль подключения')}
    ${peerAction(c.id,'edit-client','edit','Переименовать')}
    <div class="peer-menu-switches">${peerSwitches(c,true)}</div>
    ${peerAction(c.id,'delete-client','trash','Удалить клиента')}`;
  syncPeerMenu(menu,c);
  menu.open(trigger, keyboard);
}

function syncPeerMenu(menu, c) {
  menu.setAttribute('aria-label','Действия · '+c.name);
  $('.peer-menu-title',menu).setAttribute('aria-label','Открыть карточку · '+c.name);
  $('.avatar',menu).textContent = initials(c.name);
  $('.peer-name strong',menu).textContent = c.name;
  $('.peer-name small',menu).textContent = c.ip || '—';
  syncPeerSwitches(menu,c);
}

function renderClients() {
  if (state.client) { renderPeer(); return; }
  view.innerHTML = head('УПРАВЛЕНИЕ ДОСТУПОМ', 'Клиенты', 'Выберите устройство, чтобы посмотреть трафик и изменить настройки.', primary('create-client','Добавить клиента')) + `
    <div class="stats-strip peer-stats">
      <div class="card compact-metric"><small>Всего</small><strong id="peers-total"></strong></div>
      <div class="card compact-metric"><small>В сети</small><strong id="peers-online"></strong></div>
      <div class="card compact-metric"><small>DNS-фильтр</small><strong id="peers-filtered"></strong></div>
    </div>
    <sakuga-pull-refresh>
      <div class="peer-toolbar" slot="toolbar">
        <div class="search-wrap">${icon('search')}<sakuga-input id="client-search" type="search" placeholder="Поиск по имени или IP" value="${esc(state.search)}" aria-label="Поиск клиентов"></sakuga-input></div>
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
  const q = state.search.trim().toLocaleLowerCase('ru-RU');
  const all = state.status.clients || [];
  const filtered = all.filter(c => `${c.name} ${c.ip} ${c.endpointIp || ''}`.toLocaleLowerCase('ru-RU').includes(q));
  const found = `${number(filtered.length)} из ${number(all.length)}`;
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
      trigger.setAttribute('aria-label','Действия · '+c.name);
      if (menu.anchor === trigger) syncPeerMenu(menu,c);
      $('.avatar',link).textContent = initials(c.name);
      $('.peer-name strong',link).textContent = c.name;
      $('.peer-name small',link).textContent = c.ip || '—';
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
    `<div class="empty"><strong>${q?'Ничего не найдено':'Клиентов пока нет'}</strong>${q?'Попробуйте изменить запрос.':'Создайте профиль, чтобы подключить устройство.'}</div>`;
  root.innerHTML = markup;
  if (focused) ($$('.peer-link',root).find(n => n.dataset.client === focused) || $('#client-search')).focus({preventScroll:true});
}

const switches = [
  ['enabled', 'VPN', 'Доступ к сети', 'Включён', 'Отключён'],
  ['filter', 'DNS-фильтр', 'Блокировка доменов', 'Включена', 'Отключена'],
  ['warp', 'WARP', 'Выход в интернет', 'Разрешён', 'Напрямую']
];
const backToClients = `<a class="peer-back text-link" href="#clients">${icon('chevron')}Все клиенты</a>`;

function renderPeer() {
  const c = clientById(state.client);
  if (!c) {
    view.innerHTML = backToClients + '<section class="card empty"><strong>Клиент не найден</strong>Возможно, профиль был удалён.</section>';
    return;
  }
  view.innerHTML = backToClients + `
    <article id="peer-detail">
      <div class="peer-head">
        <div class="peer-title"><span class="avatar" aria-hidden="true"></span>
          <div><h1></h1><div id="peer-status"></div></div>
        </div>
      </div>
      <dl class="card peer-network">
        <div><dt>${icon('globe')}<span id="peer-endpoint-label">Внешний IP</span></dt><dd id="peer-endpoint"></dd></div>
        <div><dt>${icon('shield')}IP в VPN</dt><dd id="peer-ip"></dd></div>
        <div><dt>${icon('clock')}Последнее рукопожатие</dt><dd id="peer-handshake"></dd></div>
      </dl>
      <div class="peer-layout">
        ${trafficPanel(true)}
        <section class="card panel peer-controls">
          <h2>Настройки клиента</h2>
          ${peerSwitches(c)}
          <p>WARP действует, когда он включён на сервере.</p>
          <span class="sr-only" id="peer-feedback" role="status"></span>
        </section>
      </div>
      <div class="peer-actions">
        ${peerAction(c.id,'profile','qr','Профиль подключения')}
        ${peerAction(c.id,'edit-client','edit','Переименовать')}
        ${peerAction(c.id,'rotate-client','refresh','Обновить ключи')}
        ${peerAction(c.id,'delete-client','trash','Удалить клиента')}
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
  $('.peer-title .avatar').textContent = initials(c.name);
  $('#peer-status').innerHTML = peerBadge(c);
  $('#peer-ip').textContent = c.ip || '—';
  $('#peer-handshake').textContent = when(c.handshake);
  const endpoint = c.enabled && c.handshake && c.endpointIp;
  const label = endpoint && !c.endpointPublic ? 'IP подключения (непубличный)' : 'Внешний IP';
  $('.peer-network').classList.toggle('long-endpoint', !!endpoint && (endpoint.includes(':') || !c.endpointPublic));
  $('#peer-endpoint-label').textContent = endpoint && !online(c) ? 'Последний ' + label.toLowerCase() : label;
  $('#peer-endpoint').textContent = endpoint || 'Нет данных';
  $('#traffic-rx').textContent = bytes(c.rx);
  $('#traffic-tx').textContent = bytes(c.tx);
  syncPeerSwitches($('#peer-detail'),c);
}

function syncPeerSwitches(root,c) {
  for (const [key,label,,on,off] of switches) {
    const el = $('[data-action="client-'+key+'"]',root);
    if (el.disabled) continue;
    const value = key==='warp' ? c.warp!==false : !!c[key];
    if (el.checked !== value) el.checked = value;
    el.setAttribute('label',label+' · '+c.name);
    el.closest('.toggle-group').querySelector('b').textContent = value ? on : off;
  }
}

function showModal(title,description,content,onSubmit,submit='Сохранить',danger=false){
  profile=null;
  modal.classList.remove('profile-modal','profile-zoom');
  modal.innerHTML=`<div class="modal-inner"><div class="modal-head"><div><h2 id="modal-title">${esc(title)}</h2>${description?`<p>${esc(description)}</p>`:''}</div><button class="icon-button" type="button" data-action="close-modal" aria-label="Закрыть">${icon('close')}</button></div><form id="modal-form" class="form-grid">${content}<div class="form-error" id="modal-error" role="alert"></div><div class="form-actions"><sakuga-button type="button" variant="secondary" data-action="close-modal">Отмена</sakuga-button>${submit?`<sakuga-button type="submit" class="${danger?'danger':''}">${esc(submit)}</sakuga-button>`:''}</div></form></div>`;
  AWGFields.bind(modal);
  if(!modal.open)modal.showModal();motion.openDialog();const form=$('#modal-form',modal);form.addEventListener('submit',async e=>{e.preventDefault();const button=$('[type=submit]',form),err=$('.form-error',form);if(!button||button.disabled||!form.isConnected)return;button.disabled=true;err.textContent='';try{const result=await onSubmit(form);if(result!==false&&modal.open&&form.isConnected)modal.close();}catch(ex){err.textContent=ex.message;motion.result(err,true);}finally{button.disabled=false;}});
}
function confirmAction(title,description,body,action,submit='Продолжить'){showModal(title,description,`<div class="notice">${esc(body)}</div>`,action,submit,true);}
function clientById(id){return (state.status?.clients||[]).find(c=>String(c.id)===String(id));}
async function reloadStatus(){const s=await api('/status');statusVersion++;state.status=s;updateChrome();return s;}
function createClient(){showModal('Новый клиент','Создайте отдельный профиль для устройства.',`<div class="field"><label for="client-name">Название устройства</label><sakuga-input id="client-name" name="name" required maxlength="100" placeholder="Например, Мой ноутбук" autofocus></sakuga-input><small>Это имя видно только в панели.</small></div>`,async form=>{const name=form.elements.name.value.trim();if(!name)throw new Error('Укажите название клиента');const result=await api('/clients','POST',{name});await reloadStatus();if(state.page==='clients')renderClients();if(state.page==='overview')updateOverview();toast('Клиент создан');if(result.id){await showProfile(result.id);return false;}},'Создать клиента');}
function editClient(id){const c=clientById(id);if(!c)return;showModal('Название клиента','Изменение не влияет на существующее подключение.',`<div class="field"><label for="client-name">Название устройства</label><sakuga-input id="client-name" name="name" value="${esc(c.name)}" maxlength="100" required autofocus></sakuga-input></div>`,async f=>{const name=f.elements.name.value.trim();if(!name)throw new Error('Укажите название клиента');await api(`/clients/${encodeURIComponent(id)}`,'PATCH',{name});await reloadStatus();if(state.page==='clients')renderClients();toast('Название обновлено');});}
function deleteClient(id){const c=clientById(id);if(!c)return;confirmAction('Удалить клиента?',c.name,'Профиль и доступ этого устройства будут удалены.',async()=>{await api(`/clients/${encodeURIComponent(id)}`,'DELETE',{});await reloadStatus();if(state.page==='clients' && state.client===id)location.replace('#clients');else if(state.page==='clients')updateClientStats();if(state.page==='overview')updateOverview();toast('Клиент удалён');},'Удалить');}
function rotateClient(id){const c=clientById(id);if(!c)return;confirmAction('Обновить ключи?',c.name,'Текущий профиль перестанет работать. После обновления установите новый профиль на устройство.',async()=>{await api(`/clients/${encodeURIComponent(id)}/rotate`,'POST',{});await reloadStatus();updateClientStats();toast('Ключи обновлены');await showProfile(id);return false;},'Обновить ключи');}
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
    if (feedback && state.client === id) feedback.textContent = el.getAttribute('label') + ' — настройка сохранена';
  }catch(e){el.checked=old;reportError(e);}
  finally{unlock();updateClientStats();}
}
let profile=null;
async function showProfile(id) {
  const c=clientById(id);
  if(!c) return;
  showModal('Профиль подключения',c.name,'<div class="notice">Получаем профиль…</div>',null,'');
  const pending=$('.notice',modal);
  try {
    const data=await api('/clients/'+encodeURIComponent(id)+'/profile','POST',{});
    if(!modal.open || !pending.isConnected) return;
    profile={...data,name:c.name,tab:'conf',qrIndex:0};
    renderProfile();
  } catch(e) {
    if(modal.open && pending.isConnected) { pending.textContent=e.message; motion.result(pending,true); }
  }
}
function validQR(src){return typeof src==='string'&&/^data:image\/png;base64,[A-Za-z0-9+/=\r\n]+$/.test(src);}
function renderProfile(){
  if(!profile||!modal.open)return;modal.classList.add('profile-modal');
  const isConf=profile.tab==='conf',value=isConf?profile.config:profile.url,images=(isConf?[profile.qr]:(Array.isArray(profile.vpnQR)?profile.vpnQR:[])).filter(validQR);
  profile.qrIndex=Math.max(0,Math.min(profile.qrIndex||0,images.length-1));
  const current=images[profile.qrIndex],multi=!isConf&&images.length>1,prev=profile.qrIndex===0?'disabled':'',next=profile.qrIndex===images.length-1?'disabled':'';
  const pages=multi?`<div class="qr-pages"><button class="button secondary" data-action="qr-prev" ${prev}>← Назад</button><strong aria-live="polite">${profile.qrIndex+1} / ${images.length}</strong><button class="button secondary" data-action="qr-next" ${next}>Далее →</button></div>`:'';
  const zoomPages=multi?`<div class="qr-zoom-pages"><button class="icon-button" data-action="qr-prev" ${prev} aria-label="Предыдущий QR-код">←</button><strong aria-live="polite">${profile.qrIndex+1} / ${images.length}</strong><button class="icon-button" data-action="qr-next" ${next} aria-label="Следующий QR-код">→</button></div>`:'';
  const hint=isConf?'Отсканируйте QR-код или скачайте конфигурацию.':multi?'Сканируйте коды по порядку или откройте ссылку в совместимом приложении.':'Отсканируйте QR-код или откройте ссылку в совместимом приложении.';
  modal.innerHTML=`<div class="modal-inner profile-layout"><div class="qr-zoom-bar"><button class="button secondary" data-action="qr-zoom-close">✕ Закрыть</button>${zoomPages}</div><div class="profile-display"><div class="profile-qr">${current?`<button class="profile-qr-action" type="button" data-action="qr-zoom" aria-label="Увеличить QR-код"><img src="${current}" alt="QR-код профиля ${profile.qrIndex+1} из ${images.length}"><span class="qr-expand-hint">⛶ Увеличить QR-код</span></button>`:`<div class="notice profile-qr-placeholder">${isConf?'QR-код недоступен. Скачайте .conf или перейдите к vpn://.':'QR-код недоступен.'}</div>`}</div></div><div class="profile-info"><div class="modal-head"><div><h2 id="modal-title">Профиль подключения</h2><p>${esc(profile.name)} · используйте только на доверенном устройстве</p></div><button class="icon-button" data-action="close-modal" aria-label="Закрыть">${icon('close')}</button></div><div class="tabs-line"><button class="button ${isConf?'subtle':'secondary'}" data-action="profile-conf">Файл .conf</button><button class="button ${!isConf?'subtle':'secondary'}" data-action="profile-vpn">Ссылка vpn://</button></div><p class="help">${hint}</p>${pages}<sakuga-copy class="profile-data" label="${isConf?'Копировать конфигурацию':'Копировать ссылку vpn://'}"></sakuga-copy>${isConf?`<div class="button-row"><button type="button" class="button" data-action="download-profile">${icon('download')} Скачать .conf</button></div>`:''}</div></div>`;
  $('sakuga-copy',modal).value = value || '';
  motion.profile(modal.classList.contains('profile-zoom'));
}
function profileZoom(on){if(!modal.open||!profile)return;modal.classList.toggle('profile-zoom',on);motion.profile(on);requestAnimationFrame(()=>$(on?'[data-action="qr-zoom-close"]':'[data-action="qr-zoom"]',modal)?.focus({preventScroll:true}));}
modal.addEventListener('cancel',e=>{if(modal.classList.contains('profile-zoom')){e.preventDefault();profileZoom(false);}});

function downloadProfile(){const name=String(profile.name||'awg').replace(/[^a-zA-Z0-9а-яА-ЯёЁ_.-]+/g,'_').slice(0,80)||'awg';const url=URL.createObjectURL(new Blob([profile.config||''],{type:'text/plain;charset=utf-8'}));const a=document.createElement('a');a.href=url;a.download=`${name}.conf`;document.body.append(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);motion.result($('[data-action="download-profile"]'));}
modal.addEventListener('close',()=>{if(modal.open)return;profile=null;modal.innerHTML='';modal.classList.remove('profile-modal','profile-zoom');});

function renderDNSLoading(){view.innerHTML=head('ЗАЩИТА И МАРШРУТИЗАЦИЯ','DNS-фильтр','Управляйте списками блокировки и маршрутами запросов.')+'<div class="card empty">Загружаем настройки DNS…</div>';}
async function loadDNS(){try{state.dns=await api('/dns');if(state.page==='dns')renderDNS();}catch(e){if(e.name!=='AbortError'&&state.page==='dns')view.innerHTML=head('ЗАЩИТА И МАРШРУТИЗАЦИЯ','DNS-фильтр','Управляйте списками блокировки и маршрутами запросов.')+`<div class="card empty"><strong>Не удалось загрузить DNS</strong>${esc(e.message)}<p><button class="button secondary" data-action="reload-dns">Повторить</button></p></div>`;}}
function dnsTimePicker(time) {
  const [hours,minutes]=time.split(':');
  return `<form class="dns-clock" id="dns-clock" aria-labelledby="dns-clock-title">
    <strong id="dns-clock-title">Время обновления</strong>
    <div class="dns-clock-fields">
      <div><small>Часы</small><sakuga-stepper name="hours" min="0" max="23" value="${esc(hours)}"></sakuga-stepper></div>
      <b aria-hidden="true">:</b>
      <div><small>Минуты</small><sakuga-stepper name="minutes" min="0" max="59" value="${esc(minutes)}"></sakuga-stepper></div>
    </div>
    <input id="update-time" name="updateTime" type="hidden" value="${esc(time)}">
    <output role="status">По времени сервера · ${esc(AWGClock.defaultZone())}</output>
  </form>`;
}

function setupDNSClock(){
  const form=$('#dns-clock'), field=form.elements.updateTime, status=$('output',form);
  const [hours,minutes]=$$('sakuga-stepper',form);
  for(const [el,label,unit] of [[hours,'Часы','часы'],[minutes,'Минуты','минуты']]){
    const root=el.shadowRoot;
    $('[role=spinbutton]',root).setAttribute('aria-label',label);
    for(const [selector,verb] of [['.inc','Увеличить'],['.dec','Уменьшить']]){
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
        status.textContent='Сохраняем…';
        try{
          const data=await api('/dns','PATCH',{updateTime});
          if(data.updateTime!==updateTime)throw new Error('Сервер не подтвердил новое время');
          saved=updateTime;
          if(state.dns)state.dns.updateTime=saved;
        }catch(error){
          if(error.name==='AbortError')return;
          if(field.value!==updateTime)continue;
          field.value=saved;
          [hours.value,minutes.value]=saved.split(':');
          status.setAttribute('data-error','');
          status.textContent='Не удалось сохранить время';
          return;
        }
      }
      status.textContent='Сохранено · '+AWGClock.defaultZone();
    }finally{writing=false;}
  });
}

// Keep the two canvas-backed controls across DNS list re-renders.
let maintenance;
function setupDNSMaintenance(){
  const slot=$('#dns-maintenance');
  if(maintenance){
    slot.replaceWith(maintenance);
    for(const el of $$('sakuga-hold-button',maintenance))if(el.holding)el.reset();
    return;
  }
  maintenance=slot;
  slot.innerHTML=`<div class="panel-head"><div><h2>Кэш и статистика</h2>
    <p role="status">Удерживайте кнопку около секунды</p></div></div>
    <sakuga-hold-button id="dns-clear-cache" label="Очистить кэш DNS" done-label="Выполняется…"></sakuga-hold-button>
    <sakuga-hold-button id="dns-reset-stats" label="Сбросить счётчики" done-label="Выполняется…"></sakuga-hold-button>`;
  setupDNSHold($('#dns-clear-cache'),'/dns/cache/clear','Кэш очищен','Кэш ответов AWG DNS очищен');
  setupDNSHold($('#dns-reset-stats'),'/dns/stats/reset','Счётчики сброшены','Счётчики запросов и блокировок сброшены');
  const cancel=()=>{
    for(const el of $$('sakuga-hold-button',slot))if(el.holding)el.reset();
  };
  window.addEventListener('blur',cancel);
  document.addEventListener('visibilitychange',()=>{if(document.hidden)cancel();});
}

function setupDNSHold(el,path,done,message){
  const root=el.shadowRoot, btn=$('button[part=button]',root);
  $('.demo-btn',root).remove();
  $('.chk',root).part.add('check');
  btn.setAttribute('aria-label',el.getAttribute('label'));
  btn.setAttribute('aria-description','Удерживайте кнопку, пробел или Enter около секунды');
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
    note.textContent='Выполняется…';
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
      el.doneLabel=done;
      el.txt.textContent=done;
      note.textContent=message;
      window.SakugaFX.later(1600,reset);
    }catch(error){
      reset();
      if(error.name!=='AbortError'){
        note.setAttribute('data-error','');
        note.textContent=error.message;
      }
    }finally{el.removeAttribute('aria-busy');}
    if(note.textContent===message){
      window.SakugaFX.later(3500,()=>{
        if(note.textContent===message)note.textContent='Удерживайте кнопку около секунды';
      });
    }
  });
}

function renderDNS(){
  const d=state.dns;
  if(!d||state.page!=='dns')return;
  const lists=d.lists||[],rules=d.rules||[];
  view.innerHTML=head('ЗАЩИТА И МАРШРУТИЗАЦИЯ','DNS-фильтр','Контроль запросов и правила для вашей сети.')+`<div class="stats-strip"><div class="card compact-metric"><small>ВСЕГО ЗАПРОСОВ</small><strong id="dns-queries">${number(d.queries)}</strong></div><div class="card compact-metric"><small>ЗАБЛОКИРОВАНО</small><strong id="dns-blocked">${number(d.blocked)}</strong></div><div class="card compact-metric"><small>СПИСКОВ АКТИВНО</small><strong>${number(lists.filter(x=>x.enabled).length)} / ${number(lists.length)}</strong></div></div><div class="dns-layout"><div class="dns-main"><section class="card panel"><sakuga-tabs id="dns-tabs" label="Разделы DNS" selected="${state.dnsTab==='lists'?0:1}">
      <option value="lists">Списки блокировки (${number(lists.length)})</option>
      <option value="rules">Маршруты DNS (${number(rules.length)})</option>
    </sakuga-tabs><div id="dns-content" role="tabpanel"></div></section><section class="card panel"><div class="panel-head"><div><h2>Проверить запрос</h2><p>Узнайте, как DNS обработает домен для конкретного клиента</p></div>${icon('search')}</div><form id="dns-check-form" class="form-grid"><div class="field"><label for="check-ip">IP клиента</label><sakuga-input id="check-ip" name="ip" placeholder="IP-адрес клиента" required></sakuga-input></div><div class="field"><label for="check-domain">Домен</label><sakuga-input id="check-domain" name="domain" placeholder="example.com" required></sakuga-input></div><div class="field"><label for="check-type">Тип запроса</label><select id="check-type" name="type"><option>A</option><option>AAAA</option><option>TXT</option><option>MX</option><option>CNAME</option><option>NS</option></select></div><sakuga-toast class="dns-action" id="dns-check"><button class="button secondary" type="submit">${icon('search')} Проверить</button></sakuga-toast><div id="check-result" aria-live="polite"></div></form></section></div><aside class="dns-side"><section class="card panel"><div class="panel-head"><div><h2>Настройки фильтра</h2><p>Действуют для клиентов с включённым DNS-фильтром</p></div></div><div class="switch-line"><div><strong>DNS-фильтрация</strong><small>Блокировать домены из списков</small></div>${toggleHTML('DNS-фильтрация',d.enabled,'dns-enabled')}</div><div class="switch-line"><div><strong>Автообновление</strong><small>Для списков по URL</small></div>${toggleHTML('Автообновление списков',d.autoUpdate,'dns-auto')}</div>
    ${dnsTimePicker(d.updateTime||'04:30')}
    </section>
    <section class="card panel" id="dns-maintenance"></section>
    <section class="card panel"><div class="panel-head"><div><h2>Как это работает</h2><p>Чистый и предсказуемый DNS</p></div>${icon('shield')}</div><div class="notice">Первый подходящий маршрут сверху вниз имеет приоритет над блокировкой. Если все его резолверы недоступны, вернётся SERVFAIL. Без маршрута действуют списки блокировки и общий резолвер.</div></section></aside></div>`;
  setupDNSTabs();
  setupDNSAction($('#dns-check'));
  renderDNSContent();
  $('#check-ip').value=(state.status.clients||[]).map(c=>String(c.ip||'').split('/')[0]).find(isIP)||'';
  AWGFields.bind($('#dns-check-form'));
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
  $('.x',root).setAttribute('aria-label','Закрыть уведомление');
  $('.ic',root).part.add('icon');
  $('.msg',root).part.add('message');
}

function dnsFeedback(el,text,error=false){
  if(!el?.isConnected)return;
  for(const other of $$('sakuga-toast.dns-action'))if(other!==el)other.hide();
  el.toggleAttribute('data-error',error);
  $('.ic svg',el.shadowRoot).style.display=error?'none':'';
  el.show(text);
}

async function refreshDNSLists(button){
  if(button.disabled)return;
  const label=$('span',button);
  button.disabled=true;
  label.textContent='Обновляем…';
  try{
    const data=await api('/dns/refresh','POST',{});
    if(!button.isConnected)return;
    const remote=(data.lists||[]).filter(item=>item.url);
    const failed=remote.filter(item=>item.error);
    state.dns=data;
    renderDNSContent();
    const next=$('#dns-refresh');
    if(failed.length)dnsFeedback(next,`Ошибок обновления: ${failed.length}`,true);
    else dnsFeedback(next,remote.length?'Списки обновлены':'Нет списков по URL');
  }catch(error){
    if(error.name!=='AbortError')dnsFeedback(button.closest('sakuga-toast'),error.message,true);
  }finally{
    button.disabled=false;
    label.textContent='Обновить';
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
  const title=isLists?'Списки блокировки':'Маршруты DNS';
  root.setAttribute('aria-label',title);
  root.innerHTML=`<div class="panel-head">
    <div><h2>${title}</h2><p>${isLists?'Источники доменов, которые следует блокировать':'Резолверы для отдельных доменов'}</p></div>
    <div class="head-actions">${isLists?`
      <sakuga-toast id="dns-refresh" class="dns-action"><button type="button" class="button secondary" data-action="refresh-all" title="Обновить все списки по URL">${icon('refresh')} <span>Обновить</span></button></sakuga-toast>`:`
      <button type="button" class="button secondary" data-action="import-rules" title="Импортировать маршруты из файла или по URL">${icon('download')} Импорт</button>`}
      <button type="button" class="button" data-action="${isLists?'add-list':'add-rule'}">${icon('plus')} Добавить</button>
    </div>
  </div>
  ${rows.length?`<p class="sort-instruction">Перетаскивайте за ручку ⠿ или меняйте порядок стрелками на клавиатуре и кнопками.</p>
    <sakuga-sortable id="dns-sort" role="list" aria-label="Порядок DNS"></sakuga-sortable>`:
    `<div class="empty"><strong>${isLists?'Списков пока нет':'Маршрутов пока нет'}</strong>${isLists?'Добавьте URL, файл или свой список доменов.':'Добавьте маршрут вручную или импортируйте из файла или по URL.'}</div>`}`;
  if(isLists)setupDNSAction($('#dns-refresh'));
  const tabs=$('#dns-tabs');
  for(const tab of $$('[role=tab]',tabs.shadowRoot)){
    tab.part.toggle('active',tab.dataset.value===state.dnsTab);
  }
  motion.enter(root);
  const sort=$('#dns-sort');if(!sort)return;sort.entries=rows.map(item=>({id:item.id,name:isLists?item.name:item.domain,details:isLists?`${item.error?`Ошибка: ${item.error}`:item.url||'Ручной список'} · ${number(item.count)} доменов · ${updated(item.updated)}`:`${item.subdomains?'Включая поддомены · ':''}${(item.upstreams||[]).join(', ')||'Нет резолверов'}`,error:!!item.error,enabled:item.enabled,refresh:isLists&&!!item.url}));
  sort.addEventListener('rowaction',e=>dnsRowAction(e.detail));sort.addEventListener('reorder',async e=>{const previous=state.dns,ids=e.detail.items;sort.style.pointerEvents='none';try{if(isLists)state.dns=await api('/dns/order','PUT',{ids});else{const byId=new Map((previous.rules||[]).map(r=>[String(r.id),r]));state.dns=await api('/dns/rules','PUT',{rules:ids.map(id=>byId.get(String(id))).filter(Boolean)});}toast('Порядок сохранён');}catch(ex){if(!sort.isConnected)return;state.dns=previous;renderDNSContent();reportError(ex);}finally{sort.style.pointerEvents='';}});
}
async function dnsRowAction({id,action}){const isLists=state.dnsTab==='lists',items=isLists?state.dns.lists:state.dns.rules,item=(items||[]).find(x=>String(x.id)===String(id));if(!item)return;if(action==='edit'){isLists?editList(item):editRule(item);return;}if(action==='delete'){confirmAction(isLists?'Удалить список?':'Удалить маршрут?',isLists?item.name:item.domain,isLists?'Список перестанет участвовать в фильтрации.':'Запросы больше не будут направляться по этому правилу.',async()=>{if(isLists)state.dns=await api(`/dns/lists/${encodeURIComponent(id)}`,'DELETE',{});else state.dns=await api('/dns/rules','PUT',{rules:state.dns.rules.filter(x=>String(x.id)!==String(id))});renderDNS();toast('Удалено');},'Удалить');return;}try{if(action==='refresh')state.dns=await api('/dns/refresh','POST',{id});if(action==='toggle'){if(isLists)state.dns=await api(`/dns/lists/${encodeURIComponent(id)}`,'PATCH',{enabled:!item.enabled});else state.dns=await api('/dns/rules','PUT',{rules:state.dns.rules.map(x=>String(x.id)===String(id)?{...x,enabled:!x.enabled}:x)});}renderDNS();const failed=action==='refresh'&&(state.dns.lists||[]).find(x=>String(x.id)===String(id))?.error;if(failed)toast(`Ошибка обновления: ${failed}`,true);else toast(action==='refresh'?'Список обновлён':'Настройка сохранена');}catch(e){reportError(e);}}
async function toggleDNS(el){const field=el.dataset.action==='dns-enabled'?'enabled':'autoUpdate',old=!!state.dns[field],next=el.checked;const unlock=lockSwitch(el);try{state.dns=await api('/dns','PATCH',{[field]:next});toast('Настройка сохранена');}catch(e){el.checked=old;reportError(e);}finally{unlock();}}
function dnsResult(r) {
  const failed = r.rcode==='SERVFAIL';
  const title = r.blocked ? 'Запрос заблокирован' : failed ? 'Не удалось получить ответ' : 'Запрос обработан';
  const filtered = r.filtered && r.blocked && r.list && !r.rule && !r.blockedCname;
  const lines = ['Фильтрация: '+(filtered?'да':'нет')];
  if (r.blockedCname) lines.push('Заблокирован CNAME: '+r.blockedCname);
  if (r.blocked && r.list) lines.push('Список блокировки: '+r.list);
  if (r.rule) {
    if (r.upstream) lines.push('Перенаправлено на: '+r.upstream);
    lines.push('Маршрут DNS: '+r.rule);
  } else if (r.upstream) lines.push('Резолвер: '+r.upstream);
  lines.push('Ответ: '+((r.answers||[]).join(', ') || r.rcode || 'нет данных'));
  lines.push('Время: '+(r.ms??'—')+' мс · '+(r.cached?'из кеша':'не из кеша'));
  return '<div class="result-box"><strong>'+title+'</strong><br>'+lines.map(esc).join('<br>')+'</div>';
}
async function checkDNS(e) {
  e.preventDefault();
  const f=e.currentTarget, button=$('[type=submit]',f), out=$('#check-result');
  const notice=$('#dns-check',f);
  if(button.disabled)return;
  button.disabled=true;
  out.replaceChildren();
  try {
    const ip=f.elements.ip.value.trim();
    if(!isIP(ip)) throw new Error('Укажите корректный IP-адрес клиента');
    const r=await api('/dns/check','POST',{ip,domain:f.elements.domain.value.trim(),type:f.elements.type.value});
    if(!f.isConnected)return;
    out.innerHTML=dnsResult(r);
    const failed=r.rcode==='SERVFAIL';
    dnsFeedback(notice,failed?'Сбой резолвера':r.blocked?'Запрос заблокирован':'Запрос проверен',failed);
    motion.result(out.firstElementChild,r.rcode==='SERVFAIL');
  } catch(ex) {
    if(!f.isConnected || ex.name==='AbortError')return;
    dnsFeedback(notice,'Ошибка проверки',true);
    out.innerHTML='<div class="form-error" role="alert">'+esc(ex.message)+'</div>';
    motion.result(out.firstElementChild,true);
  } finally { button.disabled=false; }
}

function editRule(item=null){const editing=!!item;showModal(editing?'Изменить маршрут':'Новый маршрут','Для первого совпавшего правила используется указанный резолвер.',`<div class="field"><label for="rule-domain">Домен</label><sakuga-input id="rule-domain" name="domain" value="${esc(item?.domain||'')}" placeholder="example.com" required></sakuga-input><small>Шаблон *.example.com совпадает только с поддоменами.</small></div><sakuga-checkbox class="checkbox-label" name="subdomains" ${item?.subdomains?'checked':''}>Включая поддомены</sakuga-checkbox><div class="field"><label for="rule-upstreams">Резолверы</label><sakuga-input multiline id="rule-upstreams" name="upstreams" required placeholder="1.1.1.1\nudp://8.8.8.8:53\ntcp://9.9.9.9:53\ntls://dns.google?bootstrap=8.8.8.8\nhttps://cloudflare-dns.com/dns-query\nquic://dns.adguard-dns.com">${esc((item?.upstreams||[]).join('\n'))}</sakuga-input><small>До 6 адресов, каждый с новой строки. udp:// и tcp:// принимают IP; tls://, https:// и quic:// — IP или домен. Для bootstrap можно добавить ?bootstrap=1.1.1.1.</small></div><sakuga-checkbox class="checkbox-label" name="enabled" ${!editing||item.enabled?'checked':''}>Правило включено</sakuga-checkbox>`,async f=>{const domain=f.elements.domain.value.trim(),upstreams=f.elements.upstreams.value.split(/\r?\n/).map(x=>asUpstream(x.trim())).filter(Boolean);if(!domain||!upstreams.length)throw new Error('Укажите домен и хотя бы один резолвер');if(upstreams.length>6)throw new Error('Можно указать не более 6 резолверов');const rule={id:item?.id||'',domain,subdomains:f.elements.subdomains.checked,upstreams,enabled:f.elements.enabled.checked};const rules=editing?state.dns.rules.map(x=>String(x.id)===String(item.id)?rule:x):[...(state.dns.rules||[]),rule];state.dns=await api('/dns/rules','PUT',{rules});renderDNS();toast(editing?'Маршрут сохранён':'Маршрут добавлен');},editing?'Сохранить':'Добавить');}

let warpBusy = false;
let warpVersion = 0;
let warpInfo = null;
const exits = {wgcf:'wgcf',masque:'MASQUE',direct:'Прямой выход'};
const gatewayLabels = {off:'Выключен', connecting:'Подключение…', connected:'Подключён',error:'Ошибка', unavailable:'Нет связи'};
function mountWarp(){
  const card=$('#warp-card');
  warpInfo=null;
  card.innerHTML=`<div class="panel-head"><div><h2>Cloudflare WARP</h2><p>Автоматический выбор выхода для VPN</p></div>
    ${isAdmin()?toggleHTML('Включить WARP на сервере',false,'server-warp','server'):icon('globe')}</div>
    <div class="warp-path" aria-label="Приоритет подключения">
      <span data-route="wgcf">wgcf</span><i>→</i><span data-route="masque">MASQUE</span><i>→</i><span data-route="direct">Напрямую</span>
    </div>
    <div class="detail-list" id="warp-connection" aria-live="polite"></div>
    <p class="warp-hint">Управляйте исключениями в разделе «Клиенты». Если оба туннеля недоступны, трафик пойдёт через IP сервера.</p>`;
  const toggle=card.querySelector('sakuga-toggle');
  if(!toggle)return;
  toggle.disabled=true;
  toggle.addEventListener('change',()=>{
    if(!isAdmin()||!warpInfo||warpBusy)return;
    const next=toggle.checked;
    if(next&&!warpInfo.consent){
      toggle.checked=false;
      showModal('Включить Cloudflare WARP?', 'Первая регистрация', `<div class="notice">Сначала подключится wgcf. Если он недоступен, шлюз попробует MASQUE. Каждый способ регистрируется в Cloudflare при первом использовании. Во время переключения возможен прямой выход через IP сервера.</div>
       <sakuga-checkbox class="checkbox-label" name="accept" required><span>Я принимаю <a href="https://www.cloudflare.com/application/terms/" target="_blank" rel="noopener noreferrer">условия Cloudflare</a> для обеих регистраций.</span></sakuga-checkbox>`,
       async form=>{if(!form.elements.accept.checked)throw new Error('Подтвердите согласие с условиями Cloudflare');await changeWarp(true,true);},'Зарегистрировать и включить');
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
  const gateways=['wgcf','masque'].map(key=>{
    const g=data[key]||{};
    return `<div class="detail-row"><span>${exits[key]}</span><strong class="${g.healthy?'good-text':''}">${esc(gatewayLabels[g.state]||'—')}</strong></div>`+
     (isAdmin()&&g.error&&data.enabled?`<div class="warp-error">${esc(g.error)}</div>`:'');
  });
  $('#warp-connection').innerHTML=`<div class="detail-row"><span>Состояние</span><strong>${data.enabled?'Включён':'Выключен'}</strong></div>
   <div class="detail-row"><span>Текущий выход</span><strong>${esc(exits[data.active]||'—')}</strong></div>`+gateways.join('')+
   (isAdmin()&&data.error?'<div class="warp-error">'+esc(data.error)+'</div>':'');
}
async function refreshWarp(){
  const card=$('#warp-card');if(!card||warpBusy)return;
  const version=++warpVersion;
  try{const data=await api('/warp');if(version===warpVersion&&card.isConnected)displayWarp(data);}
  catch{if(card.isConnected&&version===warpVersion){$('#warp-connection').textContent='Статус WARP временно недоступен';const toggle=card.querySelector('sakuga-toggle');if(toggle)toggle.disabled=true;}}
}
async function changeWarp(enabled,accept){
  if(!isAdmin()||warpBusy)return;
  const card=$('#warp-card'),toggle=card.querySelector('sakuga-toggle');
  const version=++warpVersion;
  warpBusy=true;const unlock=lockSwitch(toggle);
  try{
    const data=await api('/warp','PUT',{enabled,accept});
    if(card.isConnected)displayWarp(data);
    toast(data.enabled?'WARP включён. Проверяем туннели…':'Выбран прямой выход');
  }catch(e){toggle.checked=warpInfo?.enabled??false;throw e;}
  finally{unlock();if(version===warpVersion){warpBusy=false;refreshWarp();}}
}

function accountRow(account, own=false){
  const name=esc(account.username);
  return `<div class="account-row">
    <span class="avatar" aria-hidden="true">${esc(initials(account.username))}</span>
    <div class="account-label"><strong>${name}</strong>${own&&isAdmin()?'<span>Вы</span>':''}
      <small>${esc(roles[account.role])}</small>
    </div>
    ${own?`<button type="button" class="button secondary" data-action="change-password">${icon('lock')}Сменить пароль</button>`:
      `<button type="button" class="button secondary" data-action="reset-password" aria-label="Сбросить пароль для ${name}">Сбросить пароль</button>`}
  </div>`;
}

function accountPanel(){
  return `<section class="card panel settings-card account-panel" aria-labelledby="accounts-title">
    <div class="panel-head">
      <h2 id="accounts-title">${isAdmin()?'Учётные записи панели':'Моя учётная запись'}</h2>
      ${isAdmin()?`<button type="button" class="button" data-action="create-account">${icon('plus')}Создать учётную запись</button>`:''}
    </div>
    ${accountRow(state.account,true)}
    ${isAdmin()?'<div id="other-accounts"></div>':''}
  </section>`;
}

async function loadAccounts(){
  const list=$('#other-accounts');
  if(!isAdmin() || !list)return;
  list.innerHTML='<p class="help" role="status">Загружаем список…</p>';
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
      <button type="button" class="button secondary" data-action="reload-accounts">Повторить</button></div>`;
    $('button',list).addEventListener('click',loadAccounts);
  }
}

function passwordFields(autofocus=false){
  return `<div class="field"><label for="new-password">Новый пароль</label>
      <sakuga-input id="new-password" name="password" type="password" autocomplete="new-password" minlength="8" aria-describedby="password-help modal-error" required ${autofocus?'autofocus':''}></sakuga-input>
      <small id="password-help">От 8 до 256 символов.</small>
    </div>
    <div class="field"><label for="repeat-password">Повторите новый пароль</label>
      <sakuga-input id="repeat-password" name="repeatPassword" type="password" autocomplete="new-password" minlength="8" aria-describedby="modal-error" required></sakuga-input>
    </div>`;
}

function newPassword(form){
  const {password,repeatPassword}=form.elements;
  const length=[...password.value].length;
  if(length<8 || length>256){
    password.focus();
    throw new Error('В пароле должно быть от 8 до 256 символов.');
  }
  if(/^\p{White_Space}+$/u.test(password.value) || password.value.includes('\0')){
    password.focus();
    throw new Error('Пароль не может состоять только из пробелов или содержать нулевой символ.');
  }
  if(password.value!==repeatPassword.value){
    repeatPassword.focus();
    throw new Error('Пароли не совпадают.');
  }
  return password.value;
}

function createAccount(){
  if(!isAdmin())return;
  showModal('Новая учётная запись','Доступ к веб-панели',`
    <div class="field"><label for="account-username">Имя пользователя</label>
      <sakuga-input id="account-username" name="username" autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby="username-help modal-error" required autofocus></sakuga-input>
      <small id="username-help">До 64 символов. Допустимы буквы, цифры, точка, дефис и подчёркивание.</small>
    </div>
    <div class="field"><label for="account-role">Уровень доступа</label>
      <sakuga-select id="account-role" name="role" placeholder="Выберите уровень доступа" aria-describedby="role-help" required>
        <option value="administrator">Администратор</option>
        <option value="moderator">Модератор</option>
      </sakuga-select>
      <small id="role-help">Администратор управляет всей панелью. Модератор управляет VPN-клиентами, просматривает состояние сервера и измеряет скорость.</small>
    </div>${passwordFields()}`,async form=>{
    const username=form.elements.username.value;
    const role=form.elements.role.value;
    if(!/^[\p{L}\p{Nd}._-]{1,64}$/u.test(username)){
      form.elements.username.focus();
      throw new Error('Проверьте длину имени и допустимые символы.');
    }
    if(!Object.hasOwn(roles,role))throw new Error('Выберите уровень доступа.');
    await api('/accounts','POST',{username,role,password:newPassword(form)});
    toast('Учётная запись создана');
    loadAccounts();
  },'Создать');
}

function editPassword(account){
  const own=account.id===state.account.id;
  if(!own && !isAdmin())return;
  const title=own?'Сменить пароль':'Сбросить пароль';
  const notice=own?'Вам потребуется снова войти на всех устройствах.':'Все сеансы пользователя будут завершены.';
  showModal(title,`${account.username} · ${notice}`,`
    <input type="hidden" name="username" autocomplete="username" value="${esc(account.username)}">
    ${own?`<div class="field"><label for="current-password">Текущий пароль</label>
      <sakuga-input id="current-password" name="currentPassword" type="password" autocomplete="current-password" aria-describedby="modal-error" required autofocus></sakuga-input>
    </div>`:''}${passwordFields(!own)}`,async form=>{
    const password=newPassword(form);
    if(own){
      await api('/password','PUT',{currentPassword:form.elements.currentPassword.value,password});
      sessionChannel?.postMessage('changed');
      showLogin();
      $('.login-card>p').textContent='Пароль изменён. Войдите с новым паролем.';
      $('#username').focus();
    }else{
      await api(`/accounts/${encodeURIComponent(account.id)}/password`,'PUT',{password});
      toast(`Пароль пользователя ${account.username} сброшен`);
    }
  },title,!own);
}

function renderSettings(){
  const management=`<section class="card panel settings-card">
    <div class="panel-head"><div><h2>Управление сервером</h2><p>Журнал, время панели и подключение</p></div>${icon('settings')}</div>
    <div id="server-preferences"></div>
    <div class="notice">Перезапуск может ненадолго прервать активные подключения.</div>
    <div class="button-row" style="margin-top:16px"><button class="button secondary" data-action="restart">${icon('refresh')} Перезапустить AWG</button></div>
  </section>`;
  view.innerHTML=head('ИНФОРМАЦИЯ О СЕРВЕРЕ','Настройки','Параметры подключения и состояние панели.')+`
    <div class="settings-grid">
      ${accountPanel()}
      <awg-speed></awg-speed>
      <section class="card panel settings-card" id="warp-card"></section>
      <section class="card panel settings-card">
        <div class="panel-head"><div><h2>Параметры сети</h2><p>Текущая конфигурация сервера</p></div>${icon('globe')}</div>
        <div class="detail-list" id="network-settings"></div>
      </section>
      <section class="card panel settings-card">
        <div class="panel-head"><div><h2>Безопасность панели</h2><p>TLS и доступ к управлению</p></div>${icon('lock')}</div>
        <div class="detail-list" id="tls-settings"></div>
      </section>
      ${isAdmin()?management:`<section class="card panel settings-card">
        <div class="panel-head"><div><h2>Личные настройки</h2><p>Время в интерфейсе</p></div>${icon('clock')}</div>
        <div id="server-preferences"></div>
      </section>`}
      <section class="card panel settings-card">
        <div class="panel-head"><div><h2>О панели</h2><p>Состояние и версия</p></div><span class="server-badge"><span class="status-dot good"></span> AWG</span></div>
        <div class="detail-list" id="about-settings"></div>
      </section>
    </div>`;
  $('[data-action="change-password"]').addEventListener('click',()=>editPassword(state.account));
  AWGEvents.settings(eventContext());
  if(isAdmin()){
    $('[data-action="create-account"]').addEventListener('click',createAccount);
    loadAccounts();
  }
  mountWarp();
  updateSettings();
}
function updateSettings(){
  const s=state.status;if(!s||!$('#network-settings'))return;
  refreshWarp();
  const dns=Array.isArray(s.dns)?s.dns.join(', '):s.dns;
  $('#network-settings').innerHTML=`<div class="detail-row"><span>Адрес сервера</span><strong>${esc(s.host||'—')}</strong></div><div class="detail-row"><span>Порт</span><strong>${esc(s.port||'—')}</strong></div><div class="detail-row"><span>Подсеть</span><strong>${esc(s.subnet||'—')}</strong></div><div class="detail-row"><span>MTU</span><strong>${esc(s.mtu||'—')}</strong></div><div class="detail-row"><span>DNS</span><strong>${esc(dns||'—')}</strong></div>`;
  const https=location.protocol==='https:';
  const publicHost=s.panelHost||s.host||'—';
  const certificateLabels={trusted:'Доверенный',self_signed:'Самоподписанный',untrusted:'Недоверенный'};
  const certificate=s.certStaging?'Тестовый (staging)':certificateLabels[s.certStatus]||'Нет данных';
  $('#tls-settings').innerHTML=`<div class="detail-row"><span>Текущее соединение</span><strong>${https?'HTTPS':'HTTP'} · ${esc(location.hostname)}</strong></div><div class="detail-row"><span>Внешний адрес панели</span><strong>${esc(publicHost)}</strong></div><div class="detail-row"><span>Внешний сертификат</span><strong>${esc(certificate)}</strong></div><div class="detail-row"><span>Срок внешнего сертификата</span><strong>${when(s.expires)}</strong></div>`;
  $('#about-settings').innerHTML=`<div class="detail-row"><span>Версия</span><strong>${esc(s.version||'—')}</strong></div><div class="detail-row"><span>Время работы</span><strong>${duration(s.uptime)}</strong></div><div class="detail-row"><span>Статус</span><strong class="${s.healthy?'good-text':''}">${s.healthy?'Работает':'Недоступен'}</strong></div>`;
}
function restart(){confirmAction('Перезапустить AWG?','Действие может ненадолго прервать соединения.','Активные клиенты переподключатся после запуска сервера.',async()=>{await api('/restart','POST',{});toast('Команда перезапуска отправлена');await poll();},'Перезапустить');}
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
