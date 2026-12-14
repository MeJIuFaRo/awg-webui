/* AWG speed test. Gauge geometry and spring motion follow Sakuga VFX dial. */
(() => {
'use strict';
// Per-request limits match speed.go. Total traffic depends on link speed.
const MiB=1024*1024, DOWNLOAD_MAX=16*MiB, UPLOAD_MAX=8*MiB;
const TRANSFER_SECONDS=7, TRANSFER_MS=TRANSFER_SECONDS*1000;
const PING_TIMEOUT_MS=5000, OVERALL_TIMEOUT_MS=30000;
const nf=new Intl.NumberFormat('ru-RU',{maximumFractionDigits:2});
const nfmt=value=>Number.isFinite(value)?nf.format(value):'—';
const mbps=(bytes,ms)=>ms>0?bytes*8/(ms*1000):0;
const clamp=(v,min,max)=>Math.max(min,Math.min(max,v));
const abortError=()=>new DOMException('Проверка прервана','AbortError');

function scope(parent,ms){
  const controller=new AbortController();let timedOut=false;
  const forward=()=>controller.abort();
  if(parent.aborted)forward();else parent.addEventListener('abort',forward,{once:true});
  const timer=setTimeout(()=>{timedOut=true;controller.abort();},ms);
  return {signal:controller.signal,get timedOut(){return timedOut;},close(){clearTimeout(timer);parent.removeEventListener('abort',forward);controller.abort();}};
}
function randomPayload(size){
  const data=new Uint8Array(size);
  if(globalThis.crypto?.getRandomValues){for(let i=0;i<size;i+=65536)crypto.getRandomValues(data.subarray(i,Math.min(size,i+65536)));}
  else{let x=0x5a17c9e3;for(let i=0;i<size;i++){x^=x<<13;x^=x>>>17;x^=x<<5;data[i]=x&255;}}
  return data;
}
async function request(path,options={}){
  let response;
  try{response=await fetch(path,{credentials:'same-origin',cache:'no-store',redirect:'error',...options});}
  catch(error){if(error.name==='AbortError')throw error;throw new Error('Нет связи с сервером');}
  if(!response.ok){
    let message='';try{const data=await response.json();if(typeof data.error==='string')message=data.error;}catch{}
    throw new Error(response.status===401?'Сессия истекла. Войдите в панель снова.':message||`Ошибка сервера (${response.status})`);
  }
  return response;
}
const coords=(a,r)=>{const t=a*Math.PI/180;return [120+Math.sin(t)*r,115-Math.cos(t)*r];};
function arc(radius,a,b){const p=coords(a,radius),q=coords(b,radius);return `M${p[0].toFixed(2)} ${p[1].toFixed(2)} A${radius} ${radius} 0 ${Math.abs(b-a)>180?1:0} 1 ${q[0].toFixed(2)} ${q[1].toFixed(2)}`;}
function dialMarkup(){
  const ticks=Array.from({length:21},(_,i)=>{const a=-124+i*248/20,major=i%5===0,p=coords(a,major?78:84),q=coords(a,94);return `<line x1="${p[0].toFixed(2)}" y1="${p[1].toFixed(2)}" x2="${q[0].toFixed(2)}" y2="${q[1].toFixed(2)}" class="${major?'major':'minor'}"/>`;}).join('');
  const labels=Array.from({length:5},(_,i)=>{const a=-124+i*248/4,p=coords(a,66);return `<text x="${p[0].toFixed(2)}" y="${(p[1]+3).toFixed(2)}" text-anchor="middle" data-speed-tick="${i}">${i*25}</text>`;}).join('');
  return `<svg viewBox="0 0 240 190" aria-hidden="true"><path class="speed-dial-shadow" d="${arc(100,-124,124)}"/><path class="speed-dial-track" d="${arc(96,-124,124)}"/><path class="speed-dial-progress" data-speed-progress d=""/><g class="speed-dial-ticks">${ticks}</g><g class="speed-dial-labels">${labels}</g><g data-speed-needle transform="translate(120 115) rotate(-124)"><path class="speed-dial-needle" d="M-4 9 L0 -76 L4 9 Z"/><circle class="speed-dial-hub" r="8"/><circle class="speed-dial-center" r="3"/></g></svg>`;
}

class AWGSpeed extends HTMLElement{
  constructor(){super();this.runId=0;this.raf=0;this.running=false;this.controller=null;this.abortReason='';this.cap=100;this.lastGauge=0;}
  connectedCallback(){
    if(this.ready)return;this.ready=true;this.innerHTML=`
      <article class="card panel awg-speed-card" aria-labelledby="awg-speed-title">
        <div class="speed-heading"><div><div class="speed-eyebrow">ПРОВЕРКА СОЕДИНЕНИЯ</div><h2 id="awg-speed-title">Скорость до сервера</h2><p>Измерение между браузером и этой панелью</p></div><span class="speed-heading-icon" aria-hidden="true">↗</span></div>
        <div class="speed-main"><div class="speed-visual"><div class="speed-gauge" role="meter" aria-label="Скорость соединения" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0" aria-valuetext="Скорость пока не измерена">${dialMarkup()}</div><div class="speed-reading" aria-hidden="true"><strong data-speed-current>—</strong><span>Мбит/с</span></div><span class="speed-phase" data-speed-phase>Готово к проверке</span></div>
          <div class="speed-results"><div class="speed-result"><span class="speed-result-icon ping" aria-hidden="true">◷</span><div><small>Задержка</small><strong data-speed-ping>—</strong><em>мс</em></div></div><div class="speed-result"><span class="speed-result-icon down" aria-hidden="true">↓</span><div><small>Приём</small><strong data-speed-download>—</strong><em>Мбит/с</em></div></div><div class="speed-result"><span class="speed-result-icon up" aria-hidden="true">↑</span><div><small>Отдача</small><strong data-speed-upload>—</strong><em>Мбит/с</em></div></div></div></div>
        <div class="speed-bottom"><div class="speed-note"><span aria-hidden="true">◈</span><span>По <b>${TRANSFER_SECONDS} секунд</b> на приём и отдачу. Расход трафика зависит от скорости.</span></div><div class="speed-actions"><sakuga-button class="speed-start" variant="secondary" data-speed-start>Начать проверку</sakuga-button><button class="button secondary speed-cancel" type="button" data-speed-cancel hidden>Остановить</button></div></div>
        <p class="speed-message" data-speed-message role="status" aria-live="polite" aria-atomic="true">Результат зависит от вашего соединения с сервером.</p>
      </article>`;
    this.onClick=e=>{if(e.target.closest('[data-speed-start]'))this.start();if(e.target.closest('[data-speed-cancel]'))this.cancel();};this.addEventListener('click',this.onClick);
    this.gauge=this.querySelector('.speed-gauge');this.needle=this.querySelector('[data-speed-needle]');this.progress=this.querySelector('[data-speed-progress]');this.current=this.querySelector('[data-speed-current]');this.phase=this.querySelector('[data-speed-phase]');this.message=this.querySelector('[data-speed-message]');this.startButton=this.querySelector('[data-speed-start]');this.cancelButton=this.querySelector('[data-speed-cancel]');
    this.reduced=matchMedia('(prefers-reduced-motion: reduce)');this.spring=window.SakugaFX?.Spring?new window.SakugaFX.Spring(-124,260,18):null;this.setGauge(0,'Скорость пока не измерена',true);
  }
  disconnectedCallback(){this.runId++;this.abortReason='navigation';this.controller?.abort();this.controller=null;this.running=false;if(this.raf)cancelAnimationFrame(this.raf);this.raf=0;this.removeEventListener('click',this.onClick);this.ready=false;}
  updateStatus(phase,message,error=false){this.phase.textContent=phase;this.message.textContent=message;this.message.classList.toggle('error',error);window.AWGMotion?.result(error?this.message:this.phase,error);}
  updateResult(name,value){const el=this.querySelector(`[data-speed-${name}]`);if(el){el.textContent=nfmt(value);if(Number.isFinite(value))window.AWGMotion?.result(el);}}
  setGauge(value,label,reset=false){
    const v=Math.max(0,Number(value)||0);if(reset)this.cap=100;while(v>this.cap&&this.cap<100000)this.cap*=2;
    this.querySelectorAll('[data-speed-tick]').forEach((el,i)=>{el.textContent=nfmt(this.cap*i/4);});
    this.gauge.setAttribute('aria-valuemax',String(this.cap));this.gauge.setAttribute('aria-valuenow',String(Math.min(v,this.cap)));this.gauge.setAttribute('aria-valuetext',label);
    const fraction=clamp(v/this.cap,0,1),target=-124+fraction*248;this.progress.setAttribute('d',fraction>0?arc(96,-124,target):'');
    if(this.raf)cancelAnimationFrame(this.raf);this.raf=0;
    if(!this.spring||this.reduced.matches){if(this.spring){this.spring.x=target;this.spring.to=target;this.spring.v=0;}this.needle.setAttribute('transform',`translate(120 115) rotate(${target.toFixed(2)})`);return;}
    this.spring.to=target;let last=performance.now();const tick=now=>{if(!this.isConnected)return;const dt=Math.min(.034,Math.max(0,(now-last)/1000));last=now;const angle=this.spring.step(dt);this.needle.setAttribute('transform',`translate(120 115) rotate(${angle.toFixed(2)})`);if(Math.abs(angle-target)>.04||Math.abs(this.spring.v)>.08)this.raf=requestAnimationFrame(tick);else{this.needle.setAttribute('transform',`translate(120 115) rotate(${target.toFixed(2)})`);this.raf=0;}};this.raf=requestAnimationFrame(tick);
  }
  live(value,phase){this.current.textContent=nfmt(value);this.setGauge(value,`${phase}: ${nfmt(value)} Мбит/с`);}
  cancel(){if(!this.running)return;this.abortReason='user';this.controller?.abort();this.cancelButton.disabled=true;this.updateStatus('Останавливаем…','Отменяем текущий запрос.');}
  async ping(parent){
    const scoped=scope(parent,PING_TIMEOUT_MS),times=[];
    try{for(let i=0;i<3;i++){const start=performance.now(),response=await request('/api/v1/speed/ping',{signal:scoped.signal});if(response.status!==204)throw new Error('Некорректный ответ проверки задержки');times.push(performance.now()-start);}}
    catch(e){if(parent.aborted)throw abortError();if(scoped.timedOut)throw new Error('Сервер слишком долго отвечает на проверку задержки');throw e;}finally{scoped.close();}
    return times.sort((a,b)=>a-b)[1];
  }
  download(parent,id){return this.transfer(parent,id,false);}
  upload(parent,id,ping){return this.transfer(parent,id,true,ping);}

  async transfer(parent,id,upload,ping=0){
    const payload=upload ? randomPayload(UPLOAD_MAX) : null;
    const start=performance.now(),deadline=start+TRANSFER_MS;
    const scoped=scope(parent,TRANSFER_MS);
    const signal=scoped.signal;
    let bytes=0,lastPaint=start,uploadSize=8192;
    const count=n=>{
      const now=performance.now();
      if(now>deadline || signal.aborted)return;
      bytes+=n;
      if(now-lastPaint>=150 && this.runId===id){
        this.live(mbps(bytes,now-start),upload?'Отдача':'Приём');
        lastPaint=now;
      }
    };
    try{
      while(!signal.aborted){
        const now=performance.now(),remaining=deadline-now;
        if(remaining<=0)break;
        if(upload){
          // Leave time for the final acknowledgement. Only count HTTP 204.
          const fraction=clamp((remaining-ping)*.8/650,0,1);
          const size=Math.max(1024,Math.floor(uploadSize*fraction));
          const response=await request('/api/v1/speed/upload',{
            method:'POST',headers:{'X-AWG':'1','Content-Type':'application/octet-stream'},
            body:payload.subarray(0,size),signal
          });
          if(response.status!==204)throw new Error('Некорректный ответ проверки отдачи');
          // Subtract RTT only for sizing the next request. The measured
          // throughput still includes the whole seven-second window.
          const transferMs=Math.max(1,performance.now()-now-ping);
          uploadSize=clamp(size*650/transferMs,1024,Math.min(UPLOAD_MAX,size*16));
          count(size);
        }else{
          const rate=bytes/Math.max(1,now-start);
          const size=bytes ? Math.floor(clamp(rate*1000,64*1024,DOWNLOAD_MAX)) : 256*1024;
          const response=await request(`/api/v1/speed/download?bytes=${size}`,{signal});
          let read=0;
          if(response.body){
            const reader=response.body.getReader();
            while(true){
              const part=await reader.read();
              if(part.done)break;
              if(performance.now()>deadline || signal.aborted)break;
              read+=part.value.byteLength;
              if(read>size)throw new Error('Сервер вернул слишком много данных для измерения');
              count(part.value.byteLength);
            }
          }else{
            read=(await response.arrayBuffer()).byteLength;
            count(read);
          }
          if(read!==size && performance.now()<deadline && !signal.aborted)
            throw new Error('Сервер вернул неполные данные для измерения');
        }
      }
    }catch(error){
      if(parent.aborted)throw abortError();
      if(!scoped.timedOut || error.name!=='AbortError')throw error;
    }finally{
      scoped.close();
    }
    if(parent.aborted)throw abortError();
    if(!bytes)throw new Error(upload?`Сервер не подтвердил получение данных за ${TRANSFER_SECONDS} секунд`:`Не удалось измерить приём за ${TRANSFER_SECONDS} секунд`);
    return mbps(bytes,TRANSFER_MS);
  }
  async start(){
    if(this.running)return;const id=++this.runId,controller=new AbortController(),hadStartFocus=document.activeElement===this.startButton;this.controller=controller;this.abortReason='';this.running=true;this.startButton.hidden=true;this.cancelButton.hidden=false;this.cancelButton.disabled=false;if(hadStartFocus)this.cancelButton.focus();
    for(const key of ['ping','download','upload'])this.updateResult(key,NaN);this.current.textContent='—';this.setGauge(0,'Скорость пока не измерена',true);this.updateStatus('Измеряем задержку…','Проверяем время ответа сервера.');
    const timeout=setTimeout(()=>{this.abortReason='timeout';controller.abort();},OVERALL_TIMEOUT_MS);
    try{
      const ping=await this.ping(controller.signal);if(this.runId!==id||!this.isConnected)return;this.updateResult('ping',ping);
      this.updateStatus('Измеряем приём…','Получаем тестовые данные от сервера.');const down=await this.download(controller.signal,id);if(this.runId!==id||!this.isConnected)return;this.updateResult('download',down);this.live(down,'Приём');
      this.updateStatus('Измеряем отдачу…','Отправляем тестовые данные на сервер.');this.current.textContent='—';this.setGauge(0,'Измерение отдачи',true);const up=await this.upload(controller.signal,id,ping);if(this.runId!==id||!this.isConnected)return;this.updateResult('upload',up);this.live(up,'Отдача');
      this.updateStatus('Проверка завершена','Измерено соединение браузера с этим сервером.');const fx=window.SakugaFX;if(fx&&!fx.calm){const p=fx.at(this.gauge,.8,.25);fx.kira(p.x,p.y,{r:13,life:.65});}
    }catch(e){if(this.runId!==id||!this.isConnected)return;if(controller.signal.aborted&&this.abortReason==='user')this.updateStatus('Проверка отменена','Проверку можно запустить снова.');else this.updateStatus('Не удалось завершить',controller.signal.aborted&&this.abortReason==='timeout'?'Превышено время проверки. Попробуйте ещё раз.':e.message||'Ошибка соединения с сервером.',true);}
    finally{clearTimeout(timeout);if(this.runId===id&&this.isConnected){const hadFocus=document.activeElement===this.cancelButton;this.running=false;this.controller=null;this.startButton.hidden=false;this.cancelButton.hidden=true;this.cancelButton.disabled=false;if(hadFocus)this.startButton.focus();}}
  }
}
if(!customElements.get('awg-speed'))customElements.define('awg-speed',AWGSpeed);
})();
