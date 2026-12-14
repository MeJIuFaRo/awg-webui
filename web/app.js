/* AWG WebUI — same-origin API, no build step or external dependencies. */
(() => {
'use strict';
const $ = (s, root=document) => root.querySelector(s);
const $$ = (s, root=document) => [...root.querySelectorAll(s)];
const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const icon = name => `<svg aria-hidden="true"><use href="#i-${name}"/></svg>`;
const view = $('#view'), modal = $('#modal');
const motion = window.AWGMotion;
const state = {status:null,dns:null,page:'overview',dnsTab:'lists',timer:null,search:'',busy:null,client:null};
const titles={overview:'Обзор',clients:'Клиенты',dns:'DNS-фильтр',settings:'Настройки'};

function toast(message,error=false){const n=document.createElement('div');n.className=`toast${error?' error':''}`;n.textContent=message;$('#toasts').append(n);motion.notice(n,error);}
async function api(path,method='GET',body){
  const options={method,credentials:'same-origin',headers:{Accept:'application/json'}};
  if(method!=='GET'){options.headers['X-AWG']='1';options.headers['Content-Type']='application/json';options.body=JSON.stringify(body??{});}
  let response;
  try{response=await fetch(`/api/v1${path}`,options);}catch{throw new Error('Нет связи с сервером');}
  let data={};try{data=await response.json();}catch{}
  if(!response.ok){if(response.status===401&&path!=='/login'){showLogin(state.status?'Сессия завершена. Войдите снова.':'');throw new Error('Требуется вход');}throw new Error(typeof data.error==='string'?data.error:`Ошибка сервера (${response.status})`);}
  return data;
}
function bytes(n,perSecond=false){n=Number(n);if(!Number.isFinite(n)||n<0)return '—';const units=['Б','КБ','МБ','ГБ','ТБ','ПБ'];let i=0;while(n>=1024&&i<units.length-1){n/=1024;i++;}return `${n>=100||i===0?Math.round(n):n.toFixed(n>=10?1:2).replace(/\.0+$/,'')} ${units[i]}${perSecond?'/с':''}`;}
function number(n){return Number(n||0).toLocaleString('ru-RU');}
function duration(sec){sec=Number(sec)||0;if(sec<=0)return '—';const d=Math.floor(sec/86400),h=Math.floor(sec%86400/3600),m=Math.floor(sec%3600/60);return d?`${d} д ${h} ч`:h?`${h} ч ${m} мин`:`${Math.max(m,1)} мин`;}
function when(sec){if(!sec)return 'Нет данных';const t=new Date(Number(sec)*1000);return Number.isNaN(t.getTime())?'Нет данных':t.toLocaleString('ru-RU',{day:'2-digit',month:'short',year:'numeric',hour:'2-digit',minute:'2-digit'});}
function updated(date){if(!date)return 'ещё не обновлялся';const t=new Date(date);return Number.isNaN(t.getTime())?'дата неизвестна':t.toLocaleString('ru-RU',{day:'2-digit',month:'short',hour:'2-digit',minute:'2-digit'});}
function online(c){const t=Number(c.handshake)||0;return !!c.enabled&&t>0&&Date.now()/1000-t<180;}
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

function showLogin(message=''){
  statusVersion++;
  state.client = null;
  state.search = '';
  view.replaceChildren();
  clearInterval(state.timer);state.timer=null;state.status=null;state.dns=null;AWGTraffic.reset();
  if(modal.open)modal.close();$('#loading').hidden=true;$('#app').hidden=true;$('#login').hidden=false;
  $('#login').innerHTML=`<div class="login-card"><div class="brand"><span class="brand-mark"><span></span><i></i></span><span class="brand-copy"><strong>AWG<span>.</span></strong><small>CONTROL PLANE</small></span></div><h1>С возвращением</h1><p>Войдите, чтобы управлять своей приватной сетью.</p><form id="login-form" class="form-grid"><div class="field"><label for="username">Имя пользователя</label><input id="username" name="username" autocomplete="username" required autofocus></div><div class="field"><label for="password">Пароль</label><input id="password" name="password" type="password" autocomplete="current-password" required></div><div class="form-error" role="alert">${esc(message)}</div><button class="button full" type="submit">Войти в панель ${icon('chevron')}</button></form></div><div class="login-footer"><span>✳</span> &nbsp;ВАША СЕТЬ. ВАШИ ПРАВИЛА.</div>`;
  motion.enter($('.login-card'),12);
  $('#login-form').addEventListener('submit',async e=>{e.preventDefault();const form=e.currentTarget,button=$('button',form),error=$('.form-error',form);button.disabled=true;error.textContent='';try{await api('/login','POST',{username:form.username.value,password:form.password.value});form.password.value='';await start();}catch(err){error.textContent=err.message;motion.result(error,true);}finally{button.disabled=false;}});
}
async function start(){
  $('#loading').hidden=false;$('#login').hidden=true;
  try{const data=await api('/status');state.status=data;$('#loading').hidden=true;$('#app').hidden=false;updateChrome();navigate();clearInterval(state.timer);state.timer=setInterval(poll,6000);}catch(err){$('#loading').hidden=true;if(!$('#login').hidden)return;showLogin(err.message==='Требуется вход'?'':err.message);}
}
// Keep the panel's zoom independent of the selected chart period.
const frame = $('.ui-frame');
let scale = 120;
function setScale(value, save = true) {
  scale = Number.isInteger(value) && value >= 90 && value <= 150 && value % 10 === 0 ? value : 120;
  frame.style.setProperty('--ui-scale', String(scale / 100));
  $('#scale-reset').textContent = scale + '%';
  $('#scale-reset').setAttribute('aria-label', 'Масштаб ' + scale + '%. Вернуть 100%');
  $('#scale-down').disabled = scale <= 90;
  $('#scale-up').disabled = scale >= 150;
  if (save) { try { localStorage.setItem('awg-scale',String(scale)); } catch {} }
}
try { setScale(Number(localStorage.getItem('awg-scale')), false); } catch { setScale(120,false); }
$('#scale-down').addEventListener('click',()=>setScale(scale-10));
$('#scale-up').addEventListener('click',()=>setScale(scale+10));
$('#scale-reset').addEventListener('click',()=>setScale(100));
let statusVersion = 0;
async function poll() {
  if (state.busy) return state.busy;
  const version = statusVersion;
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
      if (!$('#app').hidden) $('#offline').hidden = false;
      return false;
    } finally { state.busy = null; }
  })();
  return state.busy;
}
function updateChrome(){const s=state.status;if(!s)return;$('#nav-count').textContent=number((s.clients||[]).length);const h=$('#top-health');h.innerHTML=`<span class="status-dot ${s.healthy?'good':'bad'}"></span><span>${s.healthy?'Сервер работает':'Нет соединения'}</span>`;}
function navigate() {
  if (!state.status) return;
  const [page, query] = location.hash.slice(1).split('?');
  const previous = state.client;
  state.page = Object.hasOwn(titles, page) ? page : 'overview';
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
function render(){if(!state.status)return;if(state.page==='overview')renderOverview();if(state.page==='clients')renderClients();if(state.page==='settings')renderSettings();}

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
  return `<a class="peer-link" draggable="false" href="#clients?client=${encodeURIComponent(c.id)}" data-client="${esc(c.id)}">
    <span class="avatar" aria-hidden="true">${esc(initials(c.name))}</span>
    <span class="peer-name"><strong>${esc(c.name)}</strong><small>${esc(c.ip || '—')}</small></span>
    ${peerBadge(c)}
    <span class="peer-volume"><span>${icon('arrow-down')}<span class="sr-only">Получено</span><span class="peer-rx">${bytes(c.rx)}</span></span>
      <span>${icon('arrow-up')}<span class="sr-only">Отправлено</span><span class="peer-tx">${bytes(c.tx)}</span></span></span>
    ${icon('chevron')}
  </a>`;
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
        <div class="search-wrap">${icon('search')}<input id="client-search" type="search" placeholder="Поиск по имени или IP" value="${esc(state.search)}" aria-label="Поиск клиентов"></div>
        <span class="tiny-label" id="client-found" role="status"></span>
      </div>
      <div id="client-list"></div>
    </sakuga-pull-refresh>`;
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
  // Keep the link under the pointer (or keyboard focus) while counters tick.
  const rows = $$('.peer-link', root);
  if (filtered.length && rows.length === filtered.length &&
      filtered.every((c,i) => rows[i].dataset.client === String(c.id))) {
    filtered.forEach((c,i) => {
      const link = rows[i];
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
  const id = esc(c.id);
  const action = (name, symbol, label) => `<button type="button" class="button secondary ${name==='delete-client'?'remove-peer':''}" data-action="${name}" data-id="${id}">${icon(symbol)}${label}</button>`;
  view.innerHTML = backToClients + `
    <article id="peer-detail">
      <div class="peer-head">
        <div class="peer-title"><span class="avatar" aria-hidden="true"></span>
          <div><h1></h1><div id="peer-status"></div></div>
        </div>
        <button type="button" class="button" data-action="profile" data-id="${id}">${icon('qr')}Профиль подключения</button>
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
          ${switches.map(([key,label,description]) => `<div class="toggle-group">
            <div class="peer-setting"><strong>${label}</strong><span>${description}</span><b></b></div>
            ${toggleHTML(label+' · '+c.name,key==='warp'?c.warp!==false:c[key],'client-'+key,id)}
          </div>`).join('')}
          <p>WARP действует, когда он включён на сервере.</p>
          <span class="sr-only" id="peer-feedback" role="status"></span>
        </section>
      </div>
      <div class="peer-actions">
        ${action('edit-client','edit','Переименовать')}
        ${action('rotate-client','refresh','Обновить ключи')}
        ${action('delete-client','trash','Удалить клиента')}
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
  for (const [key,label,,on,off] of switches) {
    const el = $('#peer-detail [data-action="client-'+key+'"]');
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
  modal.innerHTML=`<div class="modal-inner"><div class="modal-head"><div><h2>${esc(title)}</h2>${description?`<p>${esc(description)}</p>`:''}</div><button class="icon-button" type="button" data-action="close-modal" aria-label="Закрыть">${icon('close')}</button></div><form id="modal-form" class="form-grid">${content}<div class="form-error" role="alert"></div><div class="form-actions"><button type="button" class="button secondary" data-action="close-modal">Отмена</button>${submit?`<button type="submit" class="button ${danger?'danger':''}">${esc(submit)}</button>`:''}</div></form></div>`;
  if(!modal.open)modal.showModal();motion.openDialog();const form=$('#modal-form',modal);form.addEventListener('submit',async e=>{e.preventDefault();const button=$('[type=submit]',form),err=$('.form-error',form);if(!button)return;button.disabled=true;err.textContent='';try{const result=await onSubmit(form);if(result!==false&&modal.open&&form.isConnected)modal.close();}catch(ex){err.textContent=ex.message;motion.result(err,true);}finally{button.disabled=false;}});
}
function confirmAction(title,description,body,action,submit='Продолжить'){showModal(title,description,`<div class="notice">${esc(body)}</div>`,action,submit,true);}
function clientById(id){return (state.status?.clients||[]).find(c=>String(c.id)===String(id));}
async function reloadStatus(){const s=await api('/status');statusVersion++;state.status=s;updateChrome();return s;}
function createClient(){showModal('Новый клиент','Создайте отдельный профиль для устройства.',`<div class="field"><label for="client-name">Название устройства</label><input id="client-name" name="name" required maxlength="100" placeholder="Например, Мой ноутбук" autofocus><small>Это имя видно только в панели.</small></div>`,async form=>{const name=form.elements.name.value.trim();if(!name)throw new Error('Укажите название клиента');const result=await api('/clients','POST',{name});await reloadStatus();if(state.page==='clients')renderClients();if(state.page==='overview')updateOverview();toast('Клиент создан');if(result.id){await showProfile(result.id);return false;}},'Создать клиента');}
function editClient(id){const c=clientById(id);if(!c)return;showModal('Название клиента','Изменение не влияет на существующее подключение.',`<div class="field"><label for="client-name">Название устройства</label><input id="client-name" name="name" value="${esc(c.name)}" maxlength="100" required autofocus></div>`,async f=>{const name=f.elements.name.value.trim();if(!name)throw new Error('Укажите название клиента');await api(`/clients/${encodeURIComponent(id)}`,'PATCH',{name});await reloadStatus();if(state.page==='clients')renderClients();toast('Название обновлено');});}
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
  }catch(e){el.checked=old;toast(e.message,true);}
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
  modal.innerHTML=`<div class="modal-inner profile-layout"><div class="qr-zoom-bar"><button class="button secondary" data-action="qr-zoom-close">✕ Закрыть</button>${zoomPages}</div><div class="profile-display"><div class="profile-qr">${current?`<button class="profile-qr-action" type="button" data-action="qr-zoom" aria-label="Увеличить QR-код"><img src="${current}" alt="QR-код профиля ${profile.qrIndex+1} из ${images.length}"><span class="qr-expand-hint">⛶ Увеличить QR-код</span></button>`:`<div class="notice profile-qr-placeholder">${isConf?'QR-код недоступен. Скачайте .conf или перейдите к vpn://.':'QR-код недоступен.'}</div>`}</div></div><div class="profile-info"><div class="modal-head"><div><h2>Профиль подключения</h2><p>${esc(profile.name)} · используйте только на доверенном устройстве</p></div><button class="icon-button" data-action="close-modal" aria-label="Закрыть">${icon('close')}</button></div><div class="tabs-line"><button class="button ${isConf?'subtle':'secondary'}" data-action="profile-conf">Файл .conf</button><button class="button ${!isConf?'subtle':'secondary'}" data-action="profile-vpn">Ссылка vpn://</button></div><p class="help">${hint}</p>${pages}<pre class="profile-data">${esc(value||'Нет данных')}</pre><div class="button-row"><button class="button secondary" data-action="copy-profile">${icon('copy')} Копировать</button>${isConf?`<button class="button" data-action="download-profile">${icon('download')} Скачать .conf</button>`:''}</div></div></div>`;
  motion.profile(modal.classList.contains('profile-zoom'));
}
function profileZoom(on){if(!modal.open||!profile)return;modal.classList.toggle('profile-zoom',on);motion.profile(on);requestAnimationFrame(()=>$(on?'[data-action="qr-zoom-close"]':'[data-action="qr-zoom"]',modal)?.focus({preventScroll:true}));}
modal.addEventListener('cancel',e=>{if(modal.classList.contains('profile-zoom')){e.preventDefault();profileZoom(false);}});
async function copyText(text){try{await navigator.clipboard.writeText(text);}catch{const el=document.createElement('textarea');el.value=text;el.style.position='fixed';el.style.left='-9999px';const restore=document.activeElement;(modal.open?modal:document.body).append(el);el.select();try{if(!document.execCommand('copy'))throw new Error('Не удалось скопировать');}finally{el.remove();restore?.focus({preventScroll:true});}}toast('Скопировано');}
function downloadProfile(){const name=String(profile.name||'awg').replace(/[^a-zA-Z0-9а-яА-ЯёЁ_.-]+/g,'_').slice(0,80)||'awg';const url=URL.createObjectURL(new Blob([profile.config||''],{type:'text/plain;charset=utf-8'}));const a=document.createElement('a');a.href=url;a.download=`${name}.conf`;document.body.append(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);motion.result($('[data-action="download-profile"]'));}
modal.addEventListener('close',()=>{if(modal.open)return;profile=null;modal.innerHTML='';modal.classList.remove('profile-modal','profile-zoom');});

function renderDNSLoading(){view.innerHTML=head('ЗАЩИТА И МАРШРУТИЗАЦИЯ','DNS-фильтр','Управляйте списками блокировки и маршрутами запросов.')+'<div class="card empty">Загружаем настройки DNS…</div>';}
async function loadDNS(){try{state.dns=await api('/dns');if(state.page==='dns')renderDNS();}catch(e){if(state.page==='dns')view.innerHTML=head('ЗАЩИТА И МАРШРУТИЗАЦИЯ','DNS-фильтр','Управляйте списками блокировки и маршрутами запросов.')+`<div class="card empty"><strong>Не удалось загрузить DNS</strong>${esc(e.message)}<p><button class="button secondary" data-action="reload-dns">Повторить</button></p></div>`;}}
function renderDNS(){const d=state.dns;if(!d||state.page!=='dns')return;const lists=d.lists||[],rules=d.rules||[];view.innerHTML=head('ЗАЩИТА И МАРШРУТИЗАЦИЯ','DNS-фильтр','Контроль запросов и правила для вашей сети.')+`<div class="stats-strip"><div class="card compact-metric"><small>ВСЕГО ЗАПРОСОВ</small><strong>${number(d.queries)}</strong></div><div class="card compact-metric"><small>ЗАБЛОКИРОВАНО</small><strong>${number(d.blocked)}</strong></div><div class="card compact-metric"><small>СПИСКОВ АКТИВНО</small><strong>${number(lists.filter(x=>x.enabled).length)} / ${number(lists.length)}</strong></div></div><div class="dns-layout"><div class="dns-main"><section class="card panel"><div class="dns-tabs"><button data-action="dns-tab-lists" class="${state.dnsTab==='lists'?'active':''}">Списки блокировки <span>${number(lists.length)}</span></button><button data-action="dns-tab-rules" class="${state.dnsTab==='rules'?'active':''}">Маршруты DNS <span>${number(rules.length)}</span></button></div><div id="dns-content"></div></section><section class="card panel"><div class="panel-head"><div><h2>Проверить запрос</h2><p>Узнайте, как DNS обработает домен для конкретного клиента</p></div>${icon('search')}</div><form id="dns-check-form" class="form-grid"><div class="field"><label for="check-ip">IP клиента</label><input id="check-ip" name="ip" placeholder="IP-адрес клиента" required></div><div class="field"><label for="check-domain">Домен</label><input id="check-domain" name="domain" placeholder="example.com" required></div><div class="field"><label for="check-type">Тип запроса</label><select id="check-type" name="type"><option>A</option><option>AAAA</option><option>TXT</option><option>MX</option><option>CNAME</option><option>NS</option></select></div><button class="button secondary" type="submit">${icon('search')} Проверить</button><div id="check-result" aria-live="polite"></div></form></section></div><aside class="dns-side"><section class="card panel"><div class="panel-head"><div><h2>Настройки фильтра</h2><p>Действуют для клиентов с включённым DNS-фильтром</p></div></div><div class="switch-line"><div><strong>DNS-фильтрация</strong><small>Блокировать домены из списков</small></div>${toggleHTML('DNS-фильтрация',d.enabled,'dns-enabled')}</div><div class="switch-line"><div><strong>Автообновление</strong><small>Для списков по URL</small></div>${toggleHTML('Автообновление списков',d.autoUpdate,'dns-auto')}</div><div class="field" style="margin-top:16px"><label for="update-time">Время обновления</label><input id="update-time" type="time" value="${esc(d.updateTime||'')}" aria-label="Время автообновления"><small>Время сервера</small></div></section><section class="card panel"><div class="panel-head"><div><h2>Как это работает</h2><p>Чистый и предсказуемый DNS</p></div>${icon('shield')}</div><div class="notice">Первый подходящий маршрут сверху вниз имеет приоритет над блокировкой. Если все его резолверы недоступны, вернётся SERVFAIL. Без маршрута действуют списки блокировки и общий резолвер.</div></section></aside></div>`;
  renderDNSContent();$('#check-ip').value=(state.status.clients||[]).map(c=>String(c.ip||'').split('/')[0]).find(isIP)||'';$('#update-time').addEventListener('change',async e=>{const old=state.dns.updateTime;try{state.dns=await api('/dns','PATCH',{updateTime:e.target.value});toast('Время обновления сохранено');}catch(ex){e.target.value=old||'';toast(ex.message,true);}});$('#dns-check-form').addEventListener('submit',checkDNS);
}
function renderDNSContent(){const root=$('#dns-content');if(!root)return;const d=state.dns,isLists=state.dnsTab==='lists',rows=isLists?(d.lists||[]):(d.rules||[]);root.innerHTML=`<div class="panel-head"><div><h2>${isLists?'Списки блокировки':'Маршруты DNS'}</h2><p>${isLists?'Источники доменов, которые следует блокировать':'Резолверы для отдельных доменов'}</p></div><div class="head-actions">${isLists?`<button class="button secondary" data-action="refresh-all" title="Обновить все URL">${icon('refresh')} <span>Обновить</span></button>`:''}<button class="button" data-action="${isLists?'add-list':'add-rule'}">${icon('plus')} Добавить</button></div></div><p class="sort-instruction">Перетаскивайте за ручку ⠿ или меняйте порядок стрелками на клавиатуре и кнопками.</p>${rows.length?'<sakuga-sortable id="dns-sort" role="list" aria-label="Порядок DNS"></sakuga-sortable>':`<div class="empty"><strong>${isLists?'Списков пока нет':'Маршрутов пока нет'}</strong>${isLists?'Добавьте URL, файл или свой список доменов.':'Для запросов будет использоваться общий резолвер.'}</div>`}`;
  for (const tab of $$('.dns-tabs button')) {
    const active=tab.dataset.action==='dns-tab-'+state.dnsTab;
    tab.classList.toggle('active',active);
    tab.setAttribute('aria-pressed',String(active));
  }
  motion.enter(root);
  const sort=$('#dns-sort');if(!sort)return;sort.entries=rows.map(item=>({id:item.id,name:isLists?item.name:item.domain,details:isLists?`${item.error?`Ошибка: ${item.error}`:item.url||'Ручной список'} · ${number(item.count)} доменов · ${updated(item.updated)}`:`${item.subdomains?'Включая поддомены · ':''}${(item.upstreams||[]).join(', ')||'Нет резолверов'}`,error:!!item.error,enabled:item.enabled,refresh:isLists&&!!item.url}));
  sort.addEventListener('rowaction',e=>dnsRowAction(e.detail));sort.addEventListener('reorder',async e=>{const previous=state.dns,ids=e.detail.items;sort.style.pointerEvents='none';try{if(isLists)state.dns=await api('/dns/order','PUT',{ids});else{const byId=new Map((previous.rules||[]).map(r=>[String(r.id),r]));state.dns=await api('/dns/rules','PUT',{rules:ids.map(id=>byId.get(String(id))).filter(Boolean)});}toast('Порядок сохранён');}catch(ex){state.dns=previous;renderDNSContent();toast(ex.message,true);}finally{sort.style.pointerEvents='';}});
}
async function dnsRowAction({id,action}){const isLists=state.dnsTab==='lists',items=isLists?state.dns.lists:state.dns.rules,item=(items||[]).find(x=>String(x.id)===String(id));if(!item)return;if(action==='edit'){isLists?editList(item):editRule(item);return;}if(action==='delete'){confirmAction(isLists?'Удалить список?':'Удалить маршрут?',isLists?item.name:item.domain,isLists?'Список перестанет участвовать в фильтрации.':'Запросы больше не будут направляться по этому правилу.',async()=>{if(isLists)state.dns=await api(`/dns/lists/${encodeURIComponent(id)}`,'DELETE',{});else state.dns=await api('/dns/rules','PUT',{rules:state.dns.rules.filter(x=>String(x.id)!==String(id))});renderDNS();toast('Удалено');},'Удалить');return;}try{if(action==='refresh')state.dns=await api('/dns/refresh','POST',{id});if(action==='toggle'){if(isLists)state.dns=await api(`/dns/lists/${encodeURIComponent(id)}`,'PATCH',{enabled:!item.enabled});else state.dns=await api('/dns/rules','PUT',{rules:state.dns.rules.map(x=>String(x.id)===String(id)?{...x,enabled:!x.enabled}:x)});}renderDNS();const failed=action==='refresh'&&(state.dns.lists||[]).find(x=>String(x.id)===String(id))?.error;if(failed)toast(`Ошибка обновления: ${failed}`,true);else toast(action==='refresh'?'Список обновлён':'Настройка сохранена');}catch(e){toast(e.message,true);}}
async function toggleDNS(el){const field=el.dataset.action==='dns-enabled'?'enabled':'autoUpdate',old=!!state.dns[field],next=el.checked;const unlock=lockSwitch(el);try{state.dns=await api('/dns','PATCH',{[field]:next});toast('Настройка сохранена');}catch(e){el.checked=old;toast(e.message,true);}finally{unlock();}}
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
  button.disabled=true;
  out.replaceChildren();
  try {
    const ip=f.elements.ip.value.trim();
    if(!isIP(ip)) throw new Error('Укажите корректный IP-адрес клиента');
    const r=await api('/dns/check','POST',{ip,domain:f.elements.domain.value.trim(),type:f.elements.type.value});
    out.innerHTML=dnsResult(r);
    motion.result(out.firstElementChild,r.rcode==='SERVFAIL');
  } catch(ex) {
    out.innerHTML='<div class="form-error" role="alert">'+esc(ex.message)+'</div>';
    motion.result(out.firstElementChild,true);
  } finally { button.disabled=false; }
}

function editList(item=null){const editing=!!item,mode=editing&&item.url?'url':editing?'text':'url';showModal(editing?'Изменить список':'Добавить список','Поддерживаются URL, текстовый файл и ручной ввод.',`<div class="field"><label for="list-name">Название</label><input id="list-name" name="name" value="${esc(item?.name||'')}" maxlength="120" required placeholder="Например, Реклама"></div><div class="field"><label for="list-source">Источник</label><select id="list-source" name="source"><option value="url" ${mode==='url'?'selected':''}>URL</option><option value="file">Файл</option><option value="text" ${mode==='text'?'selected':''}>Редактор</option></select></div><div class="field source-url"><label for="list-url">URL списка</label><input id="list-url" name="url" type="url" value="${esc(item?.url||'')}" placeholder="https://example.com/hosts.txt"></div><div class="field source-file" hidden><label for="list-file">Текстовый файл</label><input id="list-file" name="file" type="file" accept=".txt,.list,.hosts,text/plain"><small>До 32 МиБ. Содержимое будет загружено на сервер.</small></div><div class="field source-text" hidden><label for="list-text">Домены или hosts</label><textarea id="list-text" name="text" placeholder="example.com&#10;ads.example.org"></textarea><small>${editing?'Сохранённый текст недоступен для просмотра. Введите новый текст, чтобы заменить его; оставьте поле пустым, чтобы сохранить текущий.':'По одному домену или записи hosts в строке.'}</small></div>`,async f=>{const name=f.elements.name.value.trim(),source=f.elements.source.value,payload={name};if(!name)throw new Error('Укажите название списка');if(source==='url'){const url=f.elements.url.value.trim();if(!url)throw new Error('Укажите URL списка');if(!editing||url!==item.url)payload.url=url;}else if(source==='text'){const text=f.elements.text.value;if(!editing&&!text.trim())throw new Error('Введите список доменов');if(text.trim())payload.text=text;}else{const file=f.elements.file.files[0];if(!file)throw new Error('Выберите файл');if(file.size>32*1024*1024)throw new Error('Файл больше 32 МиБ');payload.text=await file.text();if(!payload.text.trim())throw new Error('Файл пуст');}if(!editing){payload.url=payload.url||'';payload.text=payload.text||'';payload.enabled=true;state.dns=await api('/dns/lists','POST',payload);}else state.dns=await api(`/dns/lists/${encodeURIComponent(item.id)}`,'PATCH',payload);renderDNS();toast(editing?'Список сохранён':'Список добавлен');},editing?'Сохранить':'Добавить');
  const form=$('#modal-form',modal),select=form.elements.source;function source(event){for(const m of ['url','file','text'])$(`.source-${m}`,form).hidden=select.value!==m;if(event)motion.enter($(`.source-${select.value}`,form));}select.addEventListener('change',source);source();}
function editRule(item=null){const editing=!!item;showModal(editing?'Изменить маршрут':'Новый маршрут','Для первого совпавшего правила используется указанный резолвер.',`<div class="field"><label for="rule-domain">Домен</label><input id="rule-domain" name="domain" value="${esc(item?.domain||'')}" placeholder="example.com" required><small>Шаблон *.example.com совпадает только с поддоменами.</small></div><label class="checkbox-label"><input name="subdomains" type="checkbox" ${item?.subdomains?'checked':''}> Включая поддомены</label><div class="field"><label for="rule-upstreams">Резолверы</label><textarea id="rule-upstreams" name="upstreams" required placeholder="1.1.1.1\nudp://8.8.8.8:53\ntcp://9.9.9.9:53\ntls://dns.google?bootstrap=8.8.8.8\nhttps://cloudflare-dns.com/dns-query\nquic://dns.adguard-dns.com">${esc((item?.upstreams||[]).join('\n'))}</textarea><small>До 6 адресов, каждый с новой строки. udp:// и tcp:// принимают IP; tls://, https:// и quic:// — IP или домен. Для bootstrap можно добавить ?bootstrap=1.1.1.1.</small></div><label class="checkbox-label"><input name="enabled" type="checkbox" ${!editing||item.enabled?'checked':''}> Правило включено</label>`,async f=>{const domain=f.elements.domain.value.trim(),upstreams=f.elements.upstreams.value.split(/\r?\n/).map(x=>asUpstream(x.trim())).filter(Boolean);if(!domain||!upstreams.length)throw new Error('Укажите домен и хотя бы один резолвер');if(upstreams.length>6)throw new Error('Можно указать не более 6 резолверов');const rule={id:item?.id||'',domain,subdomains:f.elements.subdomains.checked,upstreams,enabled:f.elements.enabled.checked};const rules=editing?state.dns.rules.map(x=>String(x.id)===String(item.id)?rule:x):[...(state.dns.rules||[]),rule];state.dns=await api('/dns/rules','PUT',{rules});renderDNS();toast(editing?'Маршрут сохранён':'Маршрут добавлен');},editing?'Сохранить':'Добавить');}

let warpBusy = false;
let warpVersion = 0;
let warpInfo = null;
const exits = {wgcf:'wgcf',masque:'MASQUE',direct:'Прямой выход'};
const gatewayLabels = {off:'Выключен', connecting:'Подключение…', connected:'Подключён',error:'Ошибка', unavailable:'Нет связи'};
function mountWarp(){
  const card=$('#warp-card');
  warpInfo=null;
  card.innerHTML=`<div class="panel-head"><div><h2>Cloudflare WARP</h2><p>Автоматический выбор выхода для VPN</p></div>
    ${toggleHTML('Включить WARP на сервере',false,'server-warp','server')}</div>
    <div class="warp-path" aria-label="Приоритет подключения">
      <span data-route="wgcf">wgcf</span><i>→</i><span data-route="masque">MASQUE</span><i>→</i><span data-route="direct">Напрямую</span>
    </div>
    <div class="detail-list" id="warp-connection" aria-live="polite"></div>
    <p class="warp-hint">Управляйте исключениями в разделе «Клиенты». Если оба туннеля недоступны, трафик пойдёт через IP сервера.</p>`;
  const toggle=card.querySelector('sakuga-toggle');
  toggle.disabled=true;
  toggle.addEventListener('change',()=>{
    if(!warpInfo||warpBusy)return;
    const next=toggle.checked;
    if(next&&!warpInfo.consent){
      toggle.checked=false;
      showModal('Включить Cloudflare WARP?', 'Первая регистрация', `<div class="notice">Будут зарегистрированы два устройства WARP — для wgcf и MASQUE. Для клиентов с включённым WARP изменится адрес выхода в интернет. Системные службы сервера сохранят обычный маршрут.</div>
       <label class="checkbox-label"><input type="checkbox" name="accept" required><span>Я принимаю <a href="https://www.cloudflare.com/application/terms/" target="_blank" rel="noopener noreferrer">условия Cloudflare</a> для обеих регистраций.</span></label>`,
       async()=>{await changeWarp(true,true);},'Зарегистрировать и включить');
    }else changeWarp(next,false).catch(e=>toast(e.message,true));
  });
}
function displayWarp(data){
  const card=$('#warp-card');if(!card)return;
  warpInfo=data;
  const toggle=card.querySelector('sakuga-toggle');
  if(toggle.checked!==data.enabled)toggle.checked=data.enabled;
  toggle.disabled=warpBusy;
  card.querySelectorAll('[data-route]').forEach(n=>n.classList.toggle('selected',data.active===n.dataset.route));
  const gateways=['wgcf','masque'].map(key=>{
    const g=data[key]||{};
    return `<div class="detail-row"><span>${exits[key]}</span><strong class="${g.healthy?'good-text':''}">${esc(gatewayLabels[g.state]||'—')}</strong></div>`+
     (g.error&&data.enabled?`<div class="warp-error">${esc(g.error)}</div>`:'');
  });
  $('#warp-connection').innerHTML=`<div class="detail-row"><span>Состояние</span><strong>${data.enabled?'Включён':'Выключен'}</strong></div>
   <div class="detail-row"><span>Текущий выход</span><strong>${esc(exits[data.active]||'—')}</strong></div>`+gateways.join('')+
   (data.error?'<div class="warp-error">'+esc(data.error)+'</div>':'');
}
async function refreshWarp(){
  const card=$('#warp-card');if(!card||warpBusy)return;
  const version=++warpVersion;
  try{const data=await api('/warp');if(version===warpVersion&&card.isConnected)displayWarp(data);}
  catch{if(card.isConnected&&version===warpVersion){$('#warp-connection').textContent='Статус WARP временно недоступен';card.querySelector('sakuga-toggle').disabled=true;}}
}
async function changeWarp(enabled,accept){
  if(warpBusy)return;
  const card=$('#warp-card'),toggle=card.querySelector('sakuga-toggle');
  warpVersion++;warpBusy=true;const unlock=lockSwitch(toggle);
  try{
    const data=await api('/warp','PUT',{enabled,accept});
    if(card.isConnected)displayWarp(data);
    toast(data.enabled?'WARP включён. Проверяем туннели…':'Выбран прямой выход');
  }catch(e){toggle.checked=warpInfo?.enabled??false;throw e;}
  finally{warpBusy=false;unlock();refreshWarp();}
}
function renderSettings(){view.innerHTML=head('ИНФОРМАЦИЯ О СЕРВЕРЕ','Настройки','Параметры подключения и состояние панели.')+`<div class="settings-grid"><awg-speed></awg-speed><section class="card panel settings-card" id="warp-card"></section><section class="card panel settings-card"><div class="panel-head"><div><h2>Параметры сети</h2><p>Текущая конфигурация сервера</p></div>${icon('globe')}</div><div class="detail-list" id="network-settings"></div></section><section class="card panel settings-card"><div class="panel-head"><div><h2>Безопасность панели</h2><p>TLS и доступ к управлению</p></div>${icon('lock')}</div><div class="detail-list" id="tls-settings"></div></section><section class="card panel settings-card"><div class="panel-head"><div><h2>Управление сервером</h2><p>Применение настроек подключения</p></div>${icon('settings')}</div><div class="notice">Перезапуск может ненадолго прервать активные подключения.</div><div class="button-row" style="margin-top:16px"><button class="button secondary" data-action="restart">${icon('refresh')} Перезапустить AWG</button></div></section><section class="card panel settings-card"><div class="panel-head"><div><h2>О панели</h2><p>Состояние и версия</p></div><span class="server-badge"><span class="status-dot good"></span> AWG</span></div><div class="detail-list" id="about-settings"></div></section></div>`;mountWarp();updateSettings();}
function updateSettings(){const s=state.status;if(!s||!$('#network-settings'))return;refreshWarp();const dns=Array.isArray(s.dns)?s.dns.join(', '):s.dns;$('#network-settings').innerHTML=`<div class="detail-row"><span>Адрес сервера</span><strong>${esc(s.host||'—')}</strong></div><div class="detail-row"><span>Порт</span><strong>${esc(s.port||'—')}</strong></div><div class="detail-row"><span>Подсеть</span><strong>${esc(s.subnet||'—')}</strong></div><div class="detail-row"><span>MTU</span><strong>${esc(s.mtu||'—')}</strong></div><div class="detail-row"><span>DNS</span><strong>${esc(dns||'—')}</strong></div>`;const https=location.protocol==='https:';$('#tls-settings').innerHTML=`<div class="detail-row"><span>Соединение с панелью</span><strong class="${https?'good-text':''}">${https?'HTTPS · защищено':'HTTP'}</strong></div><div class="detail-row"><span>Срок сертификата</span><strong>${when(s.expires)}</strong></div>`;$('#about-settings').innerHTML=`<div class="detail-row"><span>Версия</span><strong>${esc(s.version||'—')}</strong></div><div class="detail-row"><span>Время работы</span><strong>${duration(s.uptime)}</strong></div><div class="detail-row"><span>Статус</span><strong class="${s.healthy?'good-text':''}">${s.healthy?'Работает':'Недоступен'}</strong></div>`;}
function restart(){confirmAction('Перезапустить AWG?','Действие может ненадолго прервать соединения.','Активные клиенты переподключатся после запуска сервера.',async()=>{await api('/restart','POST',{});toast('Команда перезапуска отправлена');await poll();},'Перезапустить');}
async function logout(){try{await api('/logout','POST',{});showLogin();}catch(e){toast(e.message,true);}}
$('#logout').addEventListener('click',logout);$('#mobile-logout').addEventListener('click',logout);

document.addEventListener('change',e=>{const el=e.target;if(el.matches?.('sakuga-toggle[data-action]')){if(el.dataset.action.startsWith('client-'))toggleClient(el);if(el.dataset.action.startsWith('dns-'))toggleDNS(el);}});
document.addEventListener('click',e=>{const action=e.target.closest?.('[data-action]')?.dataset.action;if(!profile)return;if(action==='qr-zoom')profileZoom(true);if(action==='qr-zoom-close')profileZoom(false);if(action==='profile-conf'||action==='profile-vpn')profile.qrIndex=0;if(action==='qr-prev'||action==='qr-next'){profile.qrIndex+=action==='qr-next'?1:-1;renderProfile();if(modal.classList.contains('profile-zoom'))$('[data-action="qr-zoom-close"]',modal)?.focus({preventScroll:true});}});
document.addEventListener('click',async e=>{const el=e.target.closest?.('[data-action]');if(!el)return;const action=el.dataset.action,id=el.dataset.id;switch(action){case 'close-modal':modal.close();break;case 'create-client':createClient();break;case 'edit-client':editClient(id);break;case 'delete-client':deleteClient(id);break;case 'rotate-client':rotateClient(id);break;case 'profile':await showProfile(id);break;case 'profile-conf':if(profile){profile.tab='conf';renderProfile();}break;case 'profile-vpn':if(profile){profile.tab='vpn';renderProfile();}break;case 'copy-profile':if(profile)try{await copyText(profile.tab==='conf'?profile.config||'':profile.url||'');}catch(ex){toast(ex.message,true);}break;case 'download-profile':if(profile)downloadProfile();break;case 'reload-dns':renderDNSLoading();await loadDNS();break;case 'dns-tab-lists':state.dnsTab='lists';renderDNSContent();break;case 'dns-tab-rules':state.dnsTab='rules';renderDNSContent();break;case 'add-list':editList();break;case 'add-rule':editRule();break;case 'refresh-all':el.disabled=true;try{state.dns=await api('/dns/refresh','POST',{});renderDNS();const failed=(state.dns.lists||[]).filter(x=>x.url&&x.error);if(failed.length)toast(`Не обновлено списков: ${failed.length}. Подробности в списке.`,true);else toast('Списки обновлены');}catch(ex){toast(ex.message,true);}finally{el.disabled=false;}break;case 'restart':restart();break;}});
start();
})();
