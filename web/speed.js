/* AWG speed test. The browser-to-server transfer drives a read-only Sakuga dial. */
(() => {
'use strict';
// Per-request limits match speed.go. Total traffic depends on link speed.
const MiB=1024*1024, DOWNLOAD_MAX=16*MiB, UPLOAD_MAX=8*MiB;
const TRANSFER_SECONDS=7, TRANSFER_MS=TRANSFER_SECONDS*1000;
const PING_TIMEOUT_MS=5000, OVERALL_TIMEOUT_MS=30000;
const REDLINE_MBPS=100;
const nf=new Intl.NumberFormat('ru-RU',{maximumFractionDigits:2});
const nfmt=value=>Number.isFinite(value)?nf.format(value):'—';
function formatSpeed(value){
  const text=nfmt(value);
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
            <sakuga-dial inert aria-hidden="true"></sakuga-dial>
            <div class="speed-range" aria-hidden="true"><span>0</span><span data-speed-mid></span><span data-speed-limit></span></div>
          </div>
          <div class="speed-reading" aria-hidden="true"><strong data-speed-current>—</strong><span>Мбит/с</span></div>
          <span class="speed-phase" data-speed-phase>Готово к проверке</span>
        </div>
          <sakuga-progress data-speed-progress label="Ход измерения скорости" done-label="100%"></sakuga-progress>
          <div class="speed-results"><div class="speed-result"><span class="speed-result-icon ping" aria-hidden="true">◷</span><div><small>Задержка</small><strong data-speed-ping>—</strong><em>мс</em></div></div><div class="speed-result"><span class="speed-result-icon down" aria-hidden="true">↓</span><div><small>Приём</small><strong data-speed-download>—</strong><em>Мбит/с</em></div></div><div class="speed-result"><span class="speed-result-icon up" aria-hidden="true">↑</span><div><small>Отдача</small><strong data-speed-upload>—</strong><em>Мбит/с</em></div></div></div></div>
        <div class="speed-bottom"><div class="speed-note"><span aria-hidden="true">◈</span><span>По <b>${TRANSFER_SECONDS} секунд</b> на приём и отдачу. Расход трафика зависит от скорости.</span></div><div class="speed-actions"><sakuga-button class="speed-start" variant="secondary" data-speed-start>Начать проверку</sakuga-button><button class="button secondary speed-cancel" type="button" data-speed-cancel hidden>Остановить</button></div></div>
        <p class="speed-message" data-speed-message role="status" aria-live="polite" aria-atomic="true">Результат зависит от вашего соединения с сервером.</p>
      </article>`;
    this.onClick=e=>{if(e.target.closest('[data-speed-start]'))this.start();if(e.target.closest('[data-speed-cancel]'))this.cancel();};this.addEventListener('click',this.onClick);
    this.gauge=this.querySelector('.speed-gauge');
    this.dial=this.querySelector('sakuga-dial');
    this.dialPaused=false;
    this.progress=this.querySelector('[data-speed-progress]');
    // The standalone demo has a draggable slider, presets and a unitless readout.
    // Keep only its visual gauge. Expose the measured Mbps through the outer meter.
    this.dial.shadowRoot?.querySelectorAll('.presets,.read').forEach(el=>{el.style.display='none';});
    this.limit=this.querySelector('[data-speed-limit]');
    this.mid=this.querySelector('[data-speed-mid]');
    this.current=this.querySelector('[data-speed-current]');this.phase=this.querySelector('[data-speed-phase]');this.message=this.querySelector('[data-speed-message]');this.startButton=this.querySelector('[data-speed-start]');this.cancelButton=this.querySelector('[data-speed-cancel]');
    this.resetGauge('Скорость пока не измерена');
  }
  disconnectedCallback(){this.runId++;this.abortReason='navigation';this.controller?.abort();this.progress.reset();this.controller=null;this.running=false;this.removeEventListener('click',this.onClick);this.ready=false;}
  updateStatus(phase,message,error=false){this.phase.textContent=phase;this.message.textContent=message;this.message.classList.toggle('error',error);window.AWGMotion?.result(error?this.message:this.phase,error);}
  updateResult(name,value){const el=this.querySelector(`[data-speed-${name}]`);if(el){el.textContent=name==='ping'?nfmt(value):formatSpeed(value);if(Number.isFinite(value))window.AWGMotion?.result(el);}}
  resetGauge(label){
    // High dial values generate continuous effects. Park it between measurements.
    this.current.textContent='—';
    this.setGauge(0,label);
  }
  setGauge(value,label,settled=false){
    const v=Number.isFinite(value)?Math.max(0,value):0;
    // The red sector starts at twelve o'clock. Scale the halves separately
    // so increasing the upper limit cannot move a fast link out of red.
    let mid=REDLINE_MBPS;
    while(v>0&&v<mid/10&&mid>=1)mid/=10;
    let cap=2*mid;
    while(v>cap)cap*=2;
    this.mid.textContent=nfmt(mid);
    this.limit.textContent=nfmt(cap);
    this.gauge.setAttribute('aria-valuemax',String(cap));
    this.gauge.setAttribute('aria-valuenow',String(v));
    this.gauge.setAttribute('aria-valuetext',label);
    // Sakuga rounds to tenths and lights the sector at 1.05. Compare the
    // unrounded rate, then reserve the first red step for values above 100.
    const red=v>REDLINE_MBPS;
    this.gauge.toggleAttribute('data-redline',red);
    const level=red
      ? (10+Math.max(1,Math.round((v-mid)/(cap-mid)*10)))/10
      : Math.round(v/mid*10)/10;
    this.showDial(level,settled||level===1);
  }
  showDial(level,freeze){
    const dial=this.dial;
    if(dial.value===level&&this.dialPaused===freeze)return;
    // Only suspend this dial's frame subscription. A running dial shakes
    // even at the boundary, and fast final readings emit sparks forever.
    if(freeze!==this.dialPaused){
      if(freeze)dial.disconnectedCallback();
      else dial.connectedCallback();
      this.dialPaused=freeze;
    }
    if(freeze){
      // Settle the pointer at the measured angle without heat, then restore
      // the actual value and its red arc without triggering a second burst.
      dial.setValue(0,false);
      dial.ang.to=dial.valToAng(level);
      dial.frame(2);
      dial.setValue(level,false);
      return;
    }
    dial.value=level;
    // Start the spring on the correct side, within two steps of the target.
    // This leaves room for both overshoot and residual shake from MAX.
    const low=level>1?1.1:0,high=level>1?2:0.9;
    dial.ang.x=clamp(dial.ang.x,dial.valToAng(Math.max(low,level-0.2)),dial.valToAng(Math.min(high,level+0.2)));
    dial.ang.v=0;
    dial.frame(0);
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
  download(parent,id){return this.transfer(parent,id,false);}
  upload(parent,id,ping){return this.transfer(parent,id,true,ping);}

  trackProgress(signal,start,upload){
    // Both phases use their own transfer clock. Network reads can stall,
    // and a completed half is only reported after the transfer succeeds.
    let frame;
    const paint=()=>{
      const elapsed=performance.now()-start;
      if(signal.aborted||elapsed>=TRANSFER_MS)return;
      this.progress.set((upload?0.5:0)+elapsed/(2*TRANSFER_MS),true);
      frame=requestAnimationFrame(paint);
    };
    frame=requestAnimationFrame(paint);
    signal.addEventListener('abort',()=>cancelAnimationFrame(frame),{once:true});
  }

  async transfer(parent,id,upload,ping=0){
    const payload=upload ? randomPayload(UPLOAD_MAX) : null;
    const start=performance.now(),deadline=start+TRANSFER_MS;
    const scoped=scope(parent,TRANSFER_MS);
    const signal=scoped.signal;
    this.trackProgress(signal,start,upload);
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
    if(this.running)return;
    const id=++this.runId,controller=new AbortController(),hadStartFocus=document.activeElement===this.startButton;
    this.controller=controller;this.abortReason='';this.running=true;
    this.startButton.hidden=true;this.cancelButton.hidden=false;
    if(hadStartFocus)this.cancelButton.focus();
    for(const key of ['ping','download','upload'])this.updateResult(key,NaN);
    this.progress.reset();
    this.resetGauge('Скорость пока не измерена');
    this.updateStatus('Измеряем задержку…','Проверяем время ответа сервера.');
    const timeout=setTimeout(()=>{this.abortReason='timeout';controller.abort();},OVERALL_TIMEOUT_MS);
    try{
      const ping=await this.ping(controller.signal);
      if(this.runId!==id||!this.isConnected)return;
      this.updateResult('ping',ping);
      this.updateStatus('Измеряем приём…','Получаем тестовые данные от сервера.');
      const down=await this.download(controller.signal,id);
      if(this.runId!==id||!this.isConnected)return;
      this.progress.set(0.5,true);
      this.updateResult('download',down);
      this.updateStatus('Измеряем отдачу…','Отправляем тестовые данные на сервер.');
      this.resetGauge('Измерение отдачи');
      const up=await this.upload(controller.signal,id,ping);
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
        if(hadFocus)this.startButton.focus();
      }
    }
  }
}
if(!customElements.get('awg-speed'))customElements.define('awg-speed',AWGSpeed);
})();
