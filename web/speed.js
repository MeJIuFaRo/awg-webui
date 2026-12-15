/* AWG speed test. The browser-to-server transfer drives a read-only Sakuga dial. */
(() => {
'use strict';
// Per-request limits match speed.go. Total traffic depends on link speed.
const MiB=1024*1024, DOWNLOAD_MAX=16*MiB, UPLOAD_MAX=8*MiB, UPLOAD_MIN=1024;
const MIN_SECONDS=1, MAX_SECONDS=10, DEFAULT_SECONDS=5;
const PING_TIMEOUT_MS=5000, RUN_TIMEOUT_MARGIN_MS=5000;
const REDLINE_MBPS=100, MAX_MBPS=250, MAX_LEVEL=2.2;
const nf=new Intl.NumberFormat('ru-RU',{maximumFractionDigits:2});
const seconds=new Intl.NumberFormat('ru-RU',{style:'unit',unit:'second',unitDisplay:'long'});
const nfmt=value=>Number.isFinite(value)?nf.format(value):'—';
function formatSpeed(value){
  const text=nfmt(value);
  if(text===String(MAX_MBPS)&&value!==MAX_MBPS)return (value<MAX_MBPS?'<':'>')+text;
  return value>REDLINE_MBPS&&text===String(REDLINE_MBPS)?'>'+text:text;
}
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
class AWGSpeed extends HTMLElement{
  constructor(){super();this.runId=0;this.running=false;this.controller=null;this.abortReason='';}
  connectedCallback(){
    if(this.ready)return;this.ready=true;this.innerHTML=`
      <article class="card panel awg-speed-card" aria-labelledby="awg-speed-title">
        <div class="speed-heading"><div><div class="speed-eyebrow">ПРОВЕРКА СОЕДИНЕНИЯ</div><h2 id="awg-speed-title">Скорость до сервера</h2><p>Измерение между браузером и этой панелью</p></div><span class="speed-heading-icon" aria-hidden="true">↗</span></div>
        <div class="speed-main"><div class="speed-visual">
          <div class="speed-gauge" role="meter" aria-label="Скорость соединения" aria-valuemin="0">
            <sakuga-dial value="0.4" max="${MAX_LEVEL}" inert aria-hidden="true"></sakuga-dial>
            <div class="speed-range" aria-hidden="true"><span>0</span><span data-speed-mid></span><span data-speed-limit></span></div>
          </div>
          <div class="speed-reading" aria-hidden="true"><strong data-speed-current>—</strong><span>Мбит/с</span></div>
          <span class="speed-phase" data-speed-phase>Готово к проверке</span>
        </div>
          <sakuga-progress data-speed-progress label="Ход измерения скорости" done-label="100%"></sakuga-progress>
          <div class="speed-results"><div class="speed-result"><span class="speed-result-icon ping" aria-hidden="true">◷</span><div><small>Задержка</small><strong data-speed-ping>—</strong><em>мс</em></div></div><div class="speed-result"><span class="speed-result-icon down" aria-hidden="true">↓</span><div><small>Приём</small><strong data-speed-download>—</strong><em>Мбит/с</em></div></div><div class="speed-result"><span class="speed-result-icon up" aria-hidden="true">↑</span><div><small>Отдача</small><strong data-speed-upload>—</strong><em>Мбит/с</em></div></div></div></div>
        <div class="speed-bottom">
          <div class="speed-duration">
            <div class="speed-duration-copy"><strong class="speed-duration-label">На приём и отдачу</strong><small>Секунд на каждый этап</small></div>
            <sakuga-stepper data-speed-duration min="${MIN_SECONDS}" max="${MAX_SECONDS}" value="${DEFAULT_SECONDS}"></sakuga-stepper>
          </div>
          <div class="speed-actions"><sakuga-button class="speed-start" variant="secondary" data-speed-start>Начать проверку</sakuga-button><button class="button secondary speed-cancel" type="button" data-speed-cancel hidden>Остановить</button></div>
        </div>
        <p class="speed-note">Расход трафика зависит от скорости и длительности.</p>
        <p class="speed-message" data-speed-message role="status" aria-live="polite" aria-atomic="true">Результат зависит от вашего соединения с сервером.</p>
      </article>`;
    this.onClick=e=>{if(e.target.closest('[data-speed-start]'))this.start();if(e.target.closest('[data-speed-cancel]'))this.cancel();};this.addEventListener('click',this.onClick);
    this.gauge=this.querySelector('.speed-gauge');
    this.dial=this.querySelector('sakuga-dial');
    this.progress=this.querySelector('[data-speed-progress]');
    this.duration=this.querySelector('[data-speed-duration]');
    this.setupDuration();
    // The standalone demo has a draggable slider, presets and a unitless readout.
    // Keep only its visual gauge. Expose the measured Mbps through the outer meter.
    this.dial.shadowRoot?.querySelectorAll('.presets,.read').forEach(el=>{el.style.display='none';});
    this.limit=this.querySelector('[data-speed-limit]');
    this.mid=this.querySelector('[data-speed-mid]');
    this.current=this.querySelector('[data-speed-current]');this.phase=this.querySelector('[data-speed-phase]');this.message=this.querySelector('[data-speed-message]');this.startButton=this.querySelector('[data-speed-start]');this.cancelButton=this.querySelector('[data-speed-cancel]');
    this.resetGauge('Скорость пока не измерена');
  }
  disconnectedCallback(){this.runId++;this.abortReason='navigation';this.controller?.abort();this.progress.reset();this.controller=null;this.running=false;this.removeEventListener('click',this.onClick);this.ready=false;}
  setupDuration(){
    const root=this.duration.shadowRoot;
    root.querySelector('[role=spinbutton]').setAttribute('aria-label','Длительность каждого этапа');
    for(const [selector,verb] of [['.inc','Увеличить'],['.dec','Уменьшить']]){
      const button=root.querySelector(selector);
      button.setAttribute('aria-label',verb+' длительность этапа');
      button.part.add('cap');
    }
    for(const part of ['readout','br','num']){
      for(const node of root.querySelectorAll('.'+part))node.part.add(part);
    }
    this.duration.addEventListener('change',()=>this.updateDurationText());
    this.updateDurationText();
  }
  updateDurationText(){
    const root=this.duration.shadowRoot;
    if(!root)return;
    const value=this.duration.value;
    root.querySelector('[role=spinbutton]').setAttribute('aria-valuetext',seconds.format(value));
    root.querySelector('.num').textContent=String(value);
  }
  setDurationDisabled(disabled){
    const stepper=this.duration;
    stepper.toggleAttribute('disabled',disabled);
    stepper.inert=disabled;
    const root=stepper.shadowRoot;
    if(!root)return;
    root.querySelector('[role=spinbutton]').setAttribute('aria-disabled',String(disabled));
    root.querySelector('.dec').disabled=disabled||stepper.value<=MIN_SECONDS;
    root.querySelector('.inc').disabled=disabled||stepper.value>=MAX_SECONDS;
    this.updateDurationText();
  }
  updateStatus(phase,message,error=false){this.phase.textContent=phase;this.message.textContent=message;this.message.classList.toggle('error',error);window.AWGMotion?.result(error?this.message:this.phase,error);}
  updateResult(name,value){const el=this.querySelector(`[data-speed-${name}]`);if(el){el.textContent=name==='ping'?nfmt(value):formatSpeed(value);if(Number.isFinite(value))window.AWGMotion?.result(el);}}
  resetGauge(label){
    this.mid.textContent=String(REDLINE_MBPS);
    this.limit.textContent=String(MAX_MBPS);
    this.gauge.setAttribute('aria-valuemax',String(MAX_MBPS));
    this.current.textContent='—';
    this.setGauge(0,label,true);
  }
  setGauge(value,label,settled=false){
    // Both halves span the same angle. Keep the actual reading in the label
    // even when the pointer has reached the end of the scale.
    const v=Number.isFinite(value)?clamp(value,0,MAX_MBPS):0;
    const red=v>REDLINE_MBPS;
    const level=red
      ? 1+(v-REDLINE_MBPS)/(MAX_MBPS-REDLINE_MBPS)*(MAX_LEVEL-1)
      : v/REDLINE_MBPS;
    this.gauge.setAttribute('aria-valuenow',String(v));
    this.gauge.setAttribute('aria-valuetext',label);
    this.gauge.toggleAttribute('data-redline',red);
    this.gauge.toggleAttribute('data-max',v===MAX_MBPS);
    this.dial.setReading(level,settled);
  }
  live(value,phase,settled=false){
    const reading=formatSpeed(value);
    this.current.textContent=reading;
    this.setGauge(value,`${phase}: ${reading} Мбит/с`,settled);
  }
  cancel(){
    if(!this.running||this.controller.signal.aborted)return;
    this.abortReason='user';
    // Keep focus on Stop until the aborted request settles.
    this.cancelButton.ariaDisabled='true';
    this.controller.abort();
    this.updateStatus('Останавливаем…','Отменяем текущий запрос.');
  }
  async ping(parent){
    const scoped=scope(parent,PING_TIMEOUT_MS),times=[];
    try{for(let i=0;i<3;i++){const start=performance.now(),response=await request('/api/v1/speed/ping',{signal:scoped.signal});if(response.status!==204)throw new Error('Некорректный ответ проверки задержки');times.push(performance.now()-start);}}
    catch(e){if(parent.aborted)throw abortError();if(scoped.timedOut)throw new Error('Сервер слишком долго отвечает на проверку задержки');throw e;}finally{scoped.close();}
    return times.sort((a,b)=>a-b)[1];
  }
  download(parent,id,durationMs=DEFAULT_SECONDS*1000){return this.transfer(parent,id,false,durationMs);}
  upload(parent,id,ping,durationMs=DEFAULT_SECONDS*1000){return this.transfer(parent,id,true,durationMs,ping);}

  trackProgress(signal,start,upload,durationMs){
    // Both phases use their own transfer clock. Network reads can stall,
    // and a completed half is only reported after the transfer succeeds.
    let frame;
    const paint=()=>{
      const elapsed=performance.now()-start;
      if(signal.aborted||elapsed>=durationMs)return;
      this.progress.set((upload?0.5:0)+elapsed/(2*durationMs),true);
      frame=requestAnimationFrame(paint);
    };
    frame=requestAnimationFrame(paint);
    signal.addEventListener('abort',()=>cancelAnimationFrame(frame),{once:true});
  }

  async transfer(parent,id,upload,durationMs,ping=0){
    const payload=upload ? randomPayload(UPLOAD_MAX) : null;
    const start=performance.now(),deadline=start+durationMs;
    const scoped=scope(parent,durationMs);
    const signal=scoped.signal;
    this.trackProgress(signal,start,upload,durationMs);
    // On the shortest run, send a smaller first upload so a slow link can acknowledge it.
    let bytes=0,lastPaint=start,uploadSize=durationMs===MIN_SECONDS*1000?UPLOAD_MIN:8192;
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
          const size=Math.max(UPLOAD_MIN,Math.floor(uploadSize*fraction));
          const response=await request('/api/v1/speed/upload',{
            method:'POST',headers:{'X-AWG':'1','Content-Type':'application/octet-stream'},
            body:payload.subarray(0,size),signal
          });
          if(response.status!==204)throw new Error('Некорректный ответ проверки отдачи');
          // Subtract RTT only for sizing the next request. The measured
          // throughput still includes the entire selected interval.
          const transferMs=Math.max(1,performance.now()-now-ping);
          uploadSize=clamp(size*650/transferMs,UPLOAD_MIN,Math.min(UPLOAD_MAX,size*16));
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
    if(!bytes){
      const duration=`${durationMs/1000} с`;
      throw new Error(upload?`Сервер не подтвердил получение данных за ${duration}`:`Не удалось измерить приём за ${duration}`);
    }
    return mbps(bytes,durationMs);
  }
  async start(){
    if(this.running)return;
    const id=++this.runId,controller=new AbortController(),hadStartFocus=document.activeElement===this.startButton;
    const selected=this.duration.value;
    const duration=Number.isFinite(selected)?clamp(Math.round(selected),MIN_SECONDS,MAX_SECONDS):DEFAULT_SECONDS;
    const durationMs=duration*1000;
    this.duration.value=duration;
    this.controller=controller;this.abortReason='';this.running=true;
    this.startButton.hidden=true;this.cancelButton.hidden=false;
    if(hadStartFocus)this.cancelButton.focus();
    this.setDurationDisabled(true);
    for(const key of ['ping','download','upload'])this.updateResult(key,NaN);
    this.progress.reset();
    this.resetGauge('Скорость пока не измерена');
    this.updateStatus('Измеряем задержку…','Проверяем время ответа сервера.');
    const timeout=setTimeout(()=>{this.abortReason='timeout';controller.abort();},2*durationMs+PING_TIMEOUT_MS+RUN_TIMEOUT_MARGIN_MS);
    try{
      const ping=await this.ping(controller.signal);
      if(this.runId!==id||!this.isConnected)return;
      this.updateResult('ping',ping);
      this.updateStatus('Измеряем приём…','Получаем тестовые данные от сервера.');
      const down=await this.download(controller.signal,id,durationMs);
      if(this.runId!==id||!this.isConnected)return;
      this.progress.set(0.5,true);
      this.updateResult('download',down);
      this.live(down,'Приём',true);
      this.updateStatus('Измеряем отдачу…','Отправляем тестовые данные на сервер.');
      this.resetGauge('Измерение отдачи');
      const up=await this.upload(controller.signal,id,ping,durationMs);
      if(this.runId!==id||!this.isConnected)return;
      this.progress.set(1,true);
      this.updateResult('upload',up);
      this.live(up,'Отдача',true);
      this.updateStatus('Скорость отдачи',`Проверка завершена. Приём ${formatSpeed(down)} Мбит/с, отдача ${formatSpeed(up)} Мбит/с.`);
    }catch(e){
      if(this.runId!==id||!this.isConnected)return;
      if(controller.signal.aborted&&this.abortReason==='user')this.updateStatus('Проверка отменена','Проверку можно запустить снова.');
      else this.updateStatus('Не удалось завершить',controller.signal.aborted&&this.abortReason==='timeout'?'Превышено время проверки. Попробуйте ещё раз.':e.message||'Ошибка соединения с сервером.',true);
      this.progress.reset();
      this.resetGauge(this.phase.textContent);
    }
    finally{
      clearTimeout(timeout);
      if(this.runId===id&&this.isConnected){
        const hadFocus=document.activeElement===this.cancelButton;
        this.running=false;this.controller=null;
        this.startButton.hidden=false;this.cancelButton.hidden=true;this.cancelButton.ariaDisabled=null;
        this.setDurationDisabled(false);
        if(hadFocus)this.startButton.focus();
      }
    }
  }
}
if(!customElements.get('awg-speed'))customElements.define('awg-speed',AWGSpeed);
})();
