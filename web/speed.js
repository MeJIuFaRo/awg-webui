/* AWG speed test. The browser-to-server transfer drives a read-only Sakuga dial. */
(() => {
'use strict';
const tr = window.AWGI18n?.tr ?? (ru => ru);
// Per-request limits match speed.go. Total traffic depends on link speed.
const MiB=1024*1024, DOWNLOAD_MAX=16*MiB, UPLOAD_MAX=8*MiB, UPLOAD_MIN=1024;
const MIN_SECONDS=1, MAX_SECONDS=10, DEFAULT_SECONDS=5;
const PING_TIMEOUT_MS=5000, RUN_TIMEOUT_MARGIN_MS=5000;
const REDLINE_MBPS=100, MAX_MBPS=250, MAX_LEVEL=2.2;
const copy = {
  eyebrow:()=>tr('ПРОВЕРКА СОЕДИНЕНИЯ','CONNECTION TEST'),
  title:()=>tr('Скорость до сервера','Speed to the server'),
  intro:()=>tr('Измерение между браузером и этой панелью','Measures the connection between your browser and this panel'),
  mbps:()=>tr('Мбит/с','Mbps'),
  ping:()=>tr('Задержка','Latency'),
  ms:()=>tr('мс','ms'),
  download:()=>tr('Приём','Download'),
  upload:()=>tr('Отдача','Upload'),
  duration:()=>tr('На приём и отдачу','Download and upload'),
  durationUnit:()=>tr('Секунд на каждый этап','Seconds per phase'),
  start:()=>tr('Начать проверку','Start test'),
  stop:()=>tr('Остановить','Stop'),
  note:()=>tr('Расход трафика зависит от скорости и длительности.','Data usage depends on your speed and test duration.')
};
const gaugeLabel=()=>tr('Скорость соединения','Connection speed');
const progressLabel=()=>tr('Ход измерения скорости','Speed test progress');
const idlePhase=()=>tr('Готово к проверке','Ready to test');
const idleMessage=()=>tr('Результат зависит от вашего соединения с сервером.','Results depend on your connection to the server.');
const formats=new Map();
function number(value,unitDisplay=''){
  const locale=window.AWGI18n?.locale() ?? 'ru-RU';
  const key=`${locale}:${unitDisplay}`;
  if(!formats.has(key)){
    const options=unitDisplay ? {style:'unit',unit:'second',unitDisplay} : {maximumFractionDigits:2};
    formats.set(key,new Intl.NumberFormat(locale,options));
  }
  return formats.get(key).format(value);
}
const nfmt=value=>Number.isFinite(value)?number(value):'—';
function formatSpeed(value){
  const text=nfmt(value);
  if(text===String(MAX_MBPS)&&value!==MAX_MBPS)return (value<MAX_MBPS?'<':'>')+text;
  return value>REDLINE_MBPS&&text===String(REDLINE_MBPS)?'>'+text:text;
}
const mbps=(bytes,ms)=>ms>0?bytes*8/(ms*1000):0;
const clamp=(v,min,max)=>Math.max(min,Math.min(max,v));
const abortError=()=>new DOMException(tr('Проверка прервана','Test interrupted'),'AbortError');

// Keep the formatter for an error that remains visible after a language change.
class SpeedError extends Error{
  constructor(localize){super(localize());this.localize=localize;}
}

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
  catch(error){if(error.name==='AbortError')throw error;throw new SpeedError(()=>tr('Нет связи с сервером','Could not reach the server'));}
  if(!response.ok){
    let message='';try{const data=await response.json();if(typeof data.error==='string')message=data.error;}catch{}
    if(response.status===401)throw new SpeedError(()=>tr('Сессия истекла. Войдите в панель снова.','Your session expired. Sign in again.'));
    throw new SpeedError(()=>message ? window.AWGI18n?.error(message) ?? message :
      tr(`Ошибка сервера (${response.status})`,`Server error (${response.status})`));
  }
  return response;
}
class AWGSpeed extends HTMLElement{
  constructor(){super();this.runId=0;this.running=false;this.controller=null;this.abortReason='';this.readings={};}
  connectedCallback(){
    if(this.ready)return;
    this.ready=true;
    this.readings={};
    this.status={phase:idlePhase,message:idleMessage,error:false};
    this.innerHTML=`
      <article class="card panel awg-speed-card" aria-labelledby="awg-speed-title">
        <div class="speed-heading"><div><div class="speed-eyebrow" data-speed-copy="eyebrow">${copy.eyebrow()}</div><h2 id="awg-speed-title" data-speed-copy="title">${copy.title()}</h2><p data-speed-copy="intro">${copy.intro()}</p></div><span class="speed-heading-icon" aria-hidden="true">↗</span></div>
        <div class="speed-main"><div class="speed-visual">
          <div class="speed-gauge" role="meter" aria-label="${gaugeLabel()}" aria-valuemin="0">
            <sakuga-dial value="0.4" max="${MAX_LEVEL}" inert aria-hidden="true"></sakuga-dial>
            <div class="speed-range" aria-hidden="true"><span>0</span><span data-speed-mid></span><span data-speed-limit></span></div>
          </div>
          <div class="speed-reading" aria-hidden="true"><strong data-speed-current>—</strong><span data-speed-copy="mbps">${copy.mbps()}</span></div>
          <span class="speed-phase" data-speed-phase>${idlePhase()}</span>
        </div>
          <sakuga-progress data-speed-progress label="${progressLabel()}" done-label="100%"></sakuga-progress>
          <div class="speed-results"><div class="speed-result"><span class="speed-result-icon ping" aria-hidden="true">◷</span><div><small data-speed-copy="ping">${copy.ping()}</small><strong data-speed-ping>—</strong><em data-speed-copy="ms">${copy.ms()}</em></div></div><div class="speed-result"><span class="speed-result-icon down" aria-hidden="true">↓</span><div><small data-speed-copy="download">${copy.download()}</small><strong data-speed-download>—</strong><em data-speed-copy="mbps">${copy.mbps()}</em></div></div><div class="speed-result"><span class="speed-result-icon up" aria-hidden="true">↑</span><div><small data-speed-copy="upload">${copy.upload()}</small><strong data-speed-upload>—</strong><em data-speed-copy="mbps">${copy.mbps()}</em></div></div></div></div>
        <div class="speed-bottom">
          <div class="speed-duration">
            <div class="speed-duration-copy"><strong class="speed-duration-label" data-speed-copy="duration">${copy.duration()}</strong><small data-speed-copy="durationUnit">${copy.durationUnit()}</small></div>
            <sakuga-stepper data-speed-duration min="${MIN_SECONDS}" max="${MAX_SECONDS}" value="${DEFAULT_SECONDS}"></sakuga-stepper>
          </div>
          <div class="speed-actions"><sakuga-button class="speed-start" variant="secondary" data-speed-start data-speed-copy="start">${copy.start()}</sakuga-button><button class="button secondary speed-cancel" type="button" data-speed-cancel data-speed-copy="stop" hidden>${copy.stop()}</button></div>
        </div>
        <p class="speed-note" data-speed-copy="note">${copy.note()}</p>
        <p class="speed-message" data-speed-message role="status" aria-live="polite" aria-atomic="true">${idleMessage()}</p>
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
    this.resetGauge();
  }
  disconnectedCallback(){this.runId++;this.abortReason='navigation';this.controller?.abort();this.progress.reset();this.controller=null;this.running=false;this.removeEventListener('click',this.onClick);this.ready=false;}
  localize(){
    if(!this.ready)return;
    for(const node of this.querySelectorAll('[data-speed-copy]'))node.textContent=copy[node.dataset.speedCopy]();
    this.gauge.setAttribute('aria-label',gaugeLabel());
    this.progress.setAttribute('label',progressLabel());
    this.localizeDuration();
    this.renderStatus();
    this.renderGaugeText();
    for(const name of Object.keys(this.readings))this.renderResult(name);
  }
  setupDuration(){
    const root=this.duration.shadowRoot;
    root.querySelector('.inc').part.add('cap');
    root.querySelector('.dec').part.add('cap');
    for(const part of ['readout','br','num']){
      for(const node of root.querySelectorAll('.'+part))node.part.add(part);
    }
    this.duration.addEventListener('change',()=>this.updateDurationText());
    this.localizeDuration();
  }
  localizeDuration(){
    const root=this.duration.shadowRoot;
    if(!root)return;
    root.querySelector('[role=spinbutton]').setAttribute('aria-label',tr('Длительность каждого этапа','Duration per phase'));
    root.querySelector('.inc').setAttribute('aria-label',tr('Увеличить длительность этапа','Increase phase duration'));
    root.querySelector('.dec').setAttribute('aria-label',tr('Уменьшить длительность этапа','Decrease phase duration'));
    this.updateDurationText();
  }
  updateDurationText(){
    const root=this.duration.shadowRoot;
    if(!root)return;
    const value=this.duration.value;
    root.querySelector('[role=spinbutton]').setAttribute('aria-valuetext',number(value,'long'));
    root.querySelector('.num').textContent=number(value);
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
  updateStatus(phase,message,error=false){
    this.status={phase,message,error};
    this.renderStatus();
    window.AWGMotion?.result(error?this.message:this.phase,error);
  }
  renderStatus(){
    const {phase,message,error}=this.status;
    this.phase.textContent=phase();
    this.message.textContent=message();
    this.message.classList.toggle('error',error);
  }
  updateResult(name,value){
    this.readings[name]=value;
    const el=this.renderResult(name);
    if(el&&Number.isFinite(value))window.AWGMotion?.result(el);
  }
  renderResult(name){
    const el=this.querySelector(`[data-speed-${name}]`),value=this.readings[name];
    if(el)el.textContent=name==='ping'?nfmt(value):formatSpeed(value);
    return el;
  }
  resetGauge(label=()=>tr('Скорость пока не измерена','Speed has not been measured yet')){
    this.mid.textContent=String(REDLINE_MBPS);
    this.limit.textContent=String(MAX_MBPS);
    this.gauge.setAttribute('aria-valuemax',String(MAX_MBPS));
    this.currentValue=NaN;
    this.currentLabel=label;
    this.setGauge(0,true);
  }
  setGauge(value,settled=false){
    // Both halves span the same angle. Keep the actual reading in the label
    // even when the pointer has reached the end of the scale.
    const v=Number.isFinite(value)?clamp(value,0,MAX_MBPS):0;
    const red=v>REDLINE_MBPS;
    const level=red
      ? 1+(v-REDLINE_MBPS)/(MAX_MBPS-REDLINE_MBPS)*(MAX_LEVEL-1)
      : v/REDLINE_MBPS;
    this.gauge.setAttribute('aria-valuenow',String(v));
    this.renderGaugeText();
    this.gauge.toggleAttribute('data-redline',red);
    this.gauge.toggleAttribute('data-max',v===MAX_MBPS);
    this.dial.setReading(level,settled);
  }
  renderGaugeText(){
    const reading=formatSpeed(this.currentValue);
    this.current.textContent=reading;
    this.gauge.setAttribute('aria-valuetext',this.currentLabel(reading));
  }
  live(value,upload,settled=false){
    this.currentValue=value;
    this.currentLabel=reading=>`${upload?copy.upload():copy.download()}: ${reading} ${copy.mbps()}`;
    this.setGauge(value,settled);
  }
  cancel(){
    if(!this.running||this.controller.signal.aborted)return;
    this.abortReason='user';
    // Keep focus on Stop until the aborted request settles.
    this.cancelButton.ariaDisabled='true';
    this.controller.abort();
    this.updateStatus(()=>tr('Останавливаем…','Stopping…'),()=>tr('Отменяем текущий запрос.','Cancelling the current request.'));
  }
  async ping(parent){
    const scoped=scope(parent,PING_TIMEOUT_MS),times=[];
    try{
      for(let i=0;i<3;i++){
        const start=performance.now(),response=await request('/api/v1/speed/ping',{signal:scoped.signal});
        if(response.status!==204)throw new SpeedError(()=>tr('Некорректный ответ проверки задержки','Unexpected response from the latency test'));
        times.push(performance.now()-start);
      }
    }catch(error){
      if(parent.aborted)throw abortError();
      if(scoped.timedOut)throw new SpeedError(()=>tr('Сервер слишком долго отвечает на проверку задержки','The server took too long to respond to the latency test'));
      throw error;
    }finally{scoped.close();}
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
        this.live(mbps(bytes,now-start),upload);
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
          if(response.status!==204)throw new SpeedError(()=>tr('Некорректный ответ проверки отдачи','Unexpected response from the upload test'));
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
              if(read>size)throw new SpeedError(()=>tr('Сервер вернул слишком много данных для измерения','The server returned too much data for the test'));
              count(part.value.byteLength);
            }
          }else{
            read=(await response.arrayBuffer()).byteLength;
            count(read);
          }
          if(read!==size && performance.now()<deadline && !signal.aborted)
            throw new SpeedError(()=>tr('Сервер вернул неполные данные для измерения','The server returned incomplete data for the test'));
        }
      }
    }catch(error){
      if(parent.aborted)throw abortError();
      if(!scoped.timedOut || error.name!=='AbortError')throw error;
    }finally{
      scoped.close();
    }
    if(parent.aborted)throw abortError();
    if(!bytes)throw new SpeedError(()=>{
      const duration=number(durationMs/1000,'short');
      return upload ? tr(`Сервер не подтвердил получение данных за ${duration}`,`The server did not acknowledge the upload within ${duration}`) :
        tr(`Не удалось измерить приём за ${duration}`,`Could not measure download speed within ${duration}`);
    });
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
    this.resetGauge();
    this.updateStatus(()=>tr('Измеряем задержку…','Measuring latency…'),()=>tr('Проверяем время ответа сервера.','Checking the server response time.'));
    const timeout=setTimeout(()=>{this.abortReason='timeout';controller.abort();},2*durationMs+PING_TIMEOUT_MS+RUN_TIMEOUT_MARGIN_MS);
    try{
      const ping=await this.ping(controller.signal);
      if(this.runId!==id||!this.isConnected)return;
      this.updateResult('ping',ping);
      this.updateStatus(()=>tr('Измеряем приём…','Measuring download speed…'),()=>tr('Получаем тестовые данные от сервера.','Receiving test data from the server.'));
      const down=await this.download(controller.signal,id,durationMs);
      if(this.runId!==id||!this.isConnected)return;
      this.progress.set(0.5,true);
      this.updateResult('download',down);
      this.live(down,false,true);
      this.updateStatus(()=>tr('Измеряем отдачу…','Measuring upload speed…'),()=>tr('Отправляем тестовые данные на сервер.','Sending test data to the server.'));
      this.resetGauge(()=>tr('Измерение отдачи','Measuring upload speed'));
      const up=await this.upload(controller.signal,id,ping,durationMs);
      if(this.runId!==id||!this.isConnected)return;
      this.progress.set(1,true);
      this.updateResult('upload',up);
      this.live(up,true,true);
      this.updateStatus(()=>tr('Скорость отдачи','Upload speed'),()=>{
        const download=formatSpeed(down),upload=formatSpeed(up),unit=copy.mbps();
        return tr(`Проверка завершена. Приём ${download} ${unit}, отдача ${upload} ${unit}.`,
          `Test complete. Download ${download} ${unit}, upload ${upload} ${unit}.`);
      });
    }catch(e){
      if(this.runId!==id||!this.isConnected)return;
      if(controller.signal.aborted&&this.abortReason==='user'){
        this.updateStatus(()=>tr('Проверка отменена','Test cancelled'),()=>tr('Проверку можно запустить снова.','You can run the test again.'));
      }else{
        const message=controller.signal.aborted&&this.abortReason==='timeout'
          ? ()=>tr('Превышено время проверки. Попробуйте ещё раз.','The test timed out. Try again.')
          : ()=>e.localize?.() || e.message || tr('Ошибка соединения с сервером.','Could not connect to the server.');
        this.updateStatus(()=>tr('Не удалось завершить','Test could not finish'),message,true);
      }
      this.progress.reset();
      this.resetGauge(this.status.phase);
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
