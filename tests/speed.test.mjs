import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext,Script} from 'node:vm';

const source = readFileSync(new URL('../web/speed.js', import.meta.url), 'utf8');
const dialScript = new Script(readFileSync(new URL('../web/vendor/dial.js',import.meta.url),'utf8'));
const MiB = 1024 * 1024;
const phaseMs = 5000;

// Exercise the real dial, its spring and its frame subscription. No canvas
// drawing or wall-clock timers are needed to inspect the SVG and its red arc.
function speedDial(max='2.2'){
  const window={};
  let Dial;
  const node=()=>({
    style:{},classList:{add(key){this[key]=true;},remove(key){this[key]=false;},toggle(){}},
    setAttribute(key,value){this[key]=value;},addEventListener(){},
    getBoundingClientRect:()=>({left:0,top:0,width:176,height:148}),
    getContext:()=>({translate(){},stroke(){},fill(){}})
  });
  dialScript.runInNewContext({
    window,HTMLElement:class{attachShadow(){return {};}},
    document:{head:{append(){}},createElement:node,visibilityState:'visible'},
    customElements:{get(){},define(_,C){Dial=C;}},
    matchMedia:()=>({matches:true}),performance:{now:()=>0},requestAnimationFrame(){},
    addEventListener(){},scrollX:0,scrollY:0,Path2D:class{}
  });
  const dial=new Dial();
  dial.getAttribute=name=>name==='max'?max:null;
  dial.$=node;dial.$$=()=>[];dial.backLayer=()=>null;dial.emit=()=>{};
  dial.connectedCallback();
  return {dial,fx:window.SakugaFX};
}

// Simulate data transfers and animation frames separately so a stalled
// download or an unacknowledged POST can be tested without real timers.
function meter(bytesPerMs, pingMs=0, language) {
  let now = 0, Speed, frameId=0;
  const alarms = new Set();
  const frames = new Map();
  const calls = [];
  const parent = new AbortController();
  const link = {calls, parent, bytes:0, elapsed:()=>now, document:{}, frames, alarms, language,
    advance(ms){
      now+=ms;
      const callbacks=[...frames.values()];
      frames.clear();
      for(const callback of callbacks)callback(now);
    }
  };
  const window = {};
  if(language)window.AWGI18n={
    tr:(ru,en)=>link.language==='en'?en:ru,
    locale:()=>link.language==='en'?'en-US':'ru-RU',
    error:message=>message==='Тест уже запущен' && link.language==='en' ? 'A test is already running' : message
  };
  link.window=window;
  function transmit(n, signal, delay=0) {
    const end = now + n / bytesPerMs + delay;
    const alarm = [...alarms].sort((a,b)=>a.time-b.time)[0];
    if (alarm && end > alarm.time) {
      now = alarm.time;
      alarms.delete(alarm);
      alarm.fire();
    } else now = end;
    signal.throwIfAborted();
    link.bytes += n;
  }
  async function fetch(url, options) {
    const up = options.method === 'POST';
    const size = up ? options.body.byteLength : Number(new URL(url,'https://panel.test').searchParams.get('bytes'));
    assert.ok(size > 0 && size <= (up ? 8 : 16) * MiB);
    calls.push(size);
    if (link.onRequest) return link.onRequest(options);
    if (up) {
      assert.equal(options.headers['X-AWG'],'1');
      transmit(size,options.signal,pingMs);
      return {ok:true,status:204};
    }
    let left = size;
    const reader = {async read() {
      if (!left) return {done:true};
      const n = Math.min(left, 4096);
      transmit(n,options.signal);
      left -= n;
      return {done:false,value:{byteLength:n}};
    }};
    return {ok:true,status:200,body:{getReader:()=>reader}};
  }
  runInNewContext(source, {
    HTMLElement:class {}, customElements:{get(){},define(_,C){Speed=C;}},
    performance:{now:()=>now}, crypto:{getRandomValues(){}}, fetch,
    requestAnimationFrame(fn){frames.set(++frameId,fn);return frameId;},
    cancelAnimationFrame(id){frames.delete(id);},
    setTimeout(fire,ms){const alarm={fire,time:now+ms};alarms.add(alarm);return alarm;},
    clearTimeout(id){alarms.delete(id);},
    AbortController,DOMException,document:link.document,window
  });
  const control = link.control = new Speed();
  control.current={};
  control.limit={};
  control.mid={};
  control.gauge={setAttribute(key,value){this[key]=value;},toggleAttribute(key,on){this[key]=on;}};
  control.duration={value:5,toggleAttribute(key,on){this[key]=on;}};
  const {dial,fx}=speedDial();
  control.dial=dial;
  link.fx=fx;
  control.progress={
    value:0,
    setAttribute(key,value){this[key]=value;},
    set(value,instant){assert.equal(instant,true);this.value=value;},
    reset(){this.value=0;}
  };
  control.resetGauge();
  link.run = (phase,durationMs)=>phase==='upload'
    ? control.upload(parent.signal,control.runId,pingMs,durationMs)
    : control.download(parent.signal,control.runId,durationMs);
  return link;
}

for(const phase of ['download','upload']) {
  test(phase+' defaults to five seconds and exceeds the old byte cap',async()=>{
    const link=meter(18000);
    const value=await link.run(phase);
    assert.equal(link.elapsed(),phaseMs);
    assert.ok(link.bytes > (phase==='download'?32:16)*MiB);
    assert.equal(value,link.bytes*8/(phaseMs*1000));
    assert.ok(value>140 && value<=144.01);
    assert.equal(link.control.limit.textContent,'250');
    assert.ok(Math.abs(link.control.dial.value-1.352)<0.04);
    assert.equal(link.frames.size,0);
  });
  for(const durationMs of [1000,5000,10000]){
    test(phase+' measures a slow link with a '+durationMs+' ms phase',async()=>{
      const link=meter(8);
      const value=await link.run(phase,durationMs);
      assert.equal(link.elapsed(),durationMs);
      assert.ok(link.bytes>0 && link.bytes<=8*durationMs);
      assert.equal(value,link.bytes*8/(durationMs*1000));
      assert.equal(link.control.limit.textContent,'250');
      assert.equal(link.control.mid.textContent,'100');
      assert.ok(link.control.dial.value>0);
    });
  }
  test(phase+' cancellation is not a successful timeout',async()=>{
    const link=meter(1000);
    link.onRequest=({signal})=>{link.parent.abort(); signal.throwIfAborted();};
    await assert.rejects(link.run(phase),{name:'AbortError'});
    assert.equal(link.frames.size,0);
  });
  test(phase+' propagates HTTP failures',async()=>{
    const link=meter(1000);
    link.onRequest=()=>({ok:false,status:429,json:async()=>({error:'occupied'})});
    await assert.rejects(link.run(phase),/occupied/);
    assert.equal(link.frames.size,0);
  });
  test(phase+' advances its half of the progress bar even without any network data',async()=>{
    const link=meter(1000);
    const base=phase==='upload'?0.5:0;
    const {control}=link;
    link.onRequest=({signal})=>new Promise((_,reject)=>{
      signal.addEventListener('abort',()=>reject(signal.reason),{once:true});
    });
    const durationMs = phase==='upload'?10000:1000;
    const pending=link.run(phase,durationMs);
    link.advance(durationMs/2);
    assert.equal(control.progress.value,base+0.25);
    link.advance(durationMs/2-1);
    assert.ok(control.progress.value>base+0.499);
    link.advance(1);
    assert.ok(control.progress.value<base+0.5);
    link.parent.abort();
    await assert.rejects(pending,{name:'AbortError'});
    assert.equal(link.frames.size,0);
  });
}
test('disconnecting the widget clears progress and cancels the pending frame',async()=>{
  const link=meter(1000);
  const {control}=link;
  control.controller=link.parent;
  control.removeEventListener=()=>{};
  link.onRequest=({signal})=>new Promise((_,reject)=>{
    signal.addEventListener('abort',()=>reject(signal.reason),{once:true});
  });
  const pending=link.run('download');
  link.advance(phaseMs/2);
  assert.equal(control.progress.value,0.25);
  control.disconnectedCallback();
  await assert.rejects(pending,{name:'AbortError'});
  assert.equal(link.frames.size,0);
  link.advance(1000);
  assert.equal(control.progress.value,0);
});
function connectSpeed({control,document}){
  const element=()=>({setAttribute(key,value){this[key]=value;},part:new Set(),classList:{toggle(){}},focus(){document.activeElement=this;}});
  const fields={
    '[role=spinbutton]':element(), '.inc':element(), '.dec':element(),
    '.readout':element(), '.br':element(), '.num':element()
  };
  control.duration.shadowRoot={
    querySelector:selector=>fields[selector],
    querySelectorAll:selector=>fields[selector]?[fields[selector]]:[]
  };
  let changeDuration;
  control.duration.addEventListener=(event,listener)=>{
    assert.equal(event,'change');
    changeDuration=listener;
  };
  const nodes={
    '.speed-gauge':control.gauge, 'sakuga-dial':control.dial, '[data-speed-progress]':control.progress,
    '[data-speed-duration]':control.duration, '[data-speed-mid]':control.mid,
    '[data-speed-limit]':control.limit, '[data-speed-current]':control.current
  };
  control.querySelector=selector=>nodes[selector]??=element();
  const localized=new Map();
  control.querySelectorAll=()=>[...localized.values()];
  control.addEventListener=()=>{};
  control.isConnected=true;
  control.connectedCallback();
  for(const [,key] of control.innerHTML.matchAll(/data-speed-copy="([^"]+)"/g))localized.set(key,{dataset:{speedCopy:key}});
  return {fields,localized,nodes,changeDuration};
}
test('settings render the duration stepper with an explicit per-phase unit',()=>{
  const link=meter(1000);
  const {control}=link;
  const {fields,changeDuration}=connectSpeed(link);
  assert.match(control.innerHTML,/<sakuga-stepper data-speed-duration min="1" max="10" value="5">/);
  assert.match(control.innerHTML,/На приём и отдачу/);
  assert.match(control.innerHTML,/Секунд на каждый этап/);
  assert.match(control.innerHTML,/Расход трафика зависит от скорости и длительности/);
  assert.equal(fields['.dec'].part.has('cap'),true);
  assert.equal(fields['.num'].part.has('num'),true);
  assert.equal(fields['.num'].textContent,'5');
  assert.equal(fields['[role=spinbutton]']['aria-valuetext'],'5 секунд');
  assert.equal(fields['.dec']['aria-label'],'Уменьшить длительность этапа');
  control.duration.value=1;
  changeDuration();
  assert.equal(fields['.num'].textContent,'1');
  assert.equal(fields['[role=spinbutton]']['aria-valuetext'],'1 секунда');
  control.setDurationDisabled(true);
  assert.equal(fields['.dec'].disabled,true);
  assert.equal(fields['.inc'].disabled,true);
  control.setDurationDisabled(false);
  assert.equal(fields['.dec'].disabled,true);
  assert.equal(fields['.inc'].disabled,false);
});
test('the scale stays fixed, including at the first slow sample and above MAX',()=>{
  const {control}=meter(1000);
  for(const [rate,level,angle] of [
    [0,0,-124],[0.5,0.005,-123.38],[40,0.4,-74.4],[50,0.5,-62],[100,1,0],
    [150,1.4,124/3],[175,1.6,62],[200,1.8,248/3],[225,2,310/3],
    [250,2.2,124],[891.25,2.2,124]
  ]){
    control.live(rate,false,true);
    assert.equal(control.mid.textContent,'100');
    assert.equal(control.limit.textContent,'250');
    assert.equal(control.gauge['aria-valuemax'],'250');
    assert.equal(+control.gauge['aria-valuenow'],Math.min(250,rate));
    assert.ok(Math.abs(control.dial.value-level)<1e-10,`level at ${rate}`);
    const pointer=Number(control.dial.ptr.transform.match(/rotate\(([-.\d]+)\)/)[1]);
    assert.ok(Math.abs(pointer-angle)<0.01,`angle at ${rate}: ${pointer}`);
    assert.equal(control.gauge['data-max'],rate>=250);
  }
  assert.equal(control.current.textContent,'891,25');
  assert.equal(control.gauge['aria-valuetext'],'Приём: 891,25 Мбит/с');
});
test('the standard standalone dial keeps its 0–2 range',()=>{
  const {dial}=speedDial(null);
  dial.value=2.2;
  assert.equal(dial.value,2);
  assert.equal(dial.valToAng(1),0);
  assert.equal(dial.valToAng(2),124);
});
test('only reaching 250 triggers the full Sakuga burst and it re-arms for upload',()=>{
  const {control,fx}=meter(1000);
  const {dial}=control;
  let bursts=0;
  const burst=dial.triggerOverdriveBurst.bind(dial);
  dial.triggerOverdriveBurst=()=>{bursts++;burst();};
  for(const rate of [40,100,101,150,200,225,249.999]){
    control.live(rate,false);
    assert.ok(!dial.read.textContent.includes('MAX'));
    assert.ok(dial.value<2.2);
    fx.advance(1/60);
  }
  assert.equal(bursts,0);
  assert.equal(control.current.textContent,'<250');
  control.live(250,false);
  assert.equal(dial.value,2.2);
  assert.equal(dial.read.textContent,'2.2 · MAX');
  assert.equal(dial.gauge['aria-valuemax'],'2.2');
  assert.equal(bursts,1);
  for(let i=0;i<60;i++)fx.advance(1/60);
  control.live(525,false);
  assert.equal(bursts,1);
  control.resetGauge();
  control.live(375,true);
  assert.equal(bursts,2);
  control.live(375,true,true);
  assert.equal(bursts,2);
});
test('a late MAX in one phase does not suppress the first burst in the next',()=>{
  const {control,fx}=meter(1000);
  const {dial}=control;
  control.live(250,false);
  assert.ok(dial._burstCd>0);
  control.resetGauge();
  fx.advance(0.15);
  control.live(250,true);
  assert.ok(dial._burstShake>0);
});
test('time spent at the fixed midpoint counts towards the burst cooldown',()=>{
  const {control,fx}=meter(1000);
  control.live(250,false);
  control.live(100,false);
  for(let i=0;i<60;i++)fx.advance(1/60);
  control.live(250,false);
  assert.ok(control.dial._burstShake>0);
});
test('the first MAX can occur on the final reading, and then stays still',()=>{
  const {control,fx}=meter(1000);
  const {dial}=control;
  control.live(249.999,true);
  control.live(250,true,true);
  assert.ok(dial._burstCd>0);
  assert.equal(dial.ptr.transform,'translate(88 88) rotate(124.00)');
  fx.advance(1/60);
  assert.equal(dial.ptr.transform,'translate(88 88) rotate(124.00)');
});
test('only speeds above 100 Mbps enter the red sector, including during spring overshoot',()=>{
  const {control,fx}=meter(1000);
  const {dial}=control;
  const angle=()=>Number(dial.ptr.transform.match(/rotate\(([-.\d]+)\)/)[1]);
  const rates=[0,90,100,100.001,99.999,200,90,198,100,0,101,9800,100.01,99,0.064,1.27,50,80,144.38,201,400,401,2000,0];
  // Both the actual 150 ms sample cadence and long enough for a full overshoot.
  for(const frames of [9,60])for(const mbps of rates){
    control.live(mbps,false);
    const red=mbps>100;
    assert.equal(control.gauge['data-redline'],red);
    assert.equal(dial.arcRed.classList.show,red);
    assert.equal(dial.value>1,red);
    assert.equal(control.mid.textContent,'100');
    assert.equal(control.limit.textContent,'250');
    assert.equal(Number(control.gauge['aria-valuenow']),Math.min(250,mbps));
    if(mbps===100.001)assert.equal(control.current.textContent,'>100');
    for(let i=0;i<frames;i++){
      assert.equal(angle()>0,red,`speed ${mbps}, frame ${i}, angle ${angle()}`);
      fx.advance(1/60);
    }
  }
});
test('completed readings stay still on the correct side while the shared clock advances',()=>{
  const {control,fx}=meter(1000);
  const {dial}=control;
  for(const mbps of [0.00936,0.064,1.27,37.5,50,80,100,100.001,144.38,2000,9800]){
    control.resetGauge();
    control.live(mbps,true);
    control.live(mbps,true,true);
    const angle=dial.ptr.transform;
    const start=fx.now,local=dial._t;
    for(let i=0;i<120;i++)fx.advance(1/60);
    assert.ok(fx.now>start);
    assert.equal(dial._t,local);
    assert.equal(dial.ptr.transform,angle);
    assert.equal(dial.arcRed.classList.show,mbps>100);
    assert.equal(Number(control.gauge['aria-valuenow']),Math.min(250,mbps));
    assert.ok(dial.value>0);
  }
});
function prepareStart({control,document}){
  const results={};
  const button=()=>({focus(){document.activeElement=this;}});
  control.isConnected=true;
  control.startButton=button();
  control.cancelButton=button();
  control.startButton.focus();
  control.phase={};
  control.message={classList:{toggle(){}}};
  control.querySelector=selector=>results[selector]??={};
  return results;
}

for(const [selected,expected] of [[undefined,5],[1,1],[10,10],[0,1],[11,10],[NaN,5]]){
  test('the run locks the phase duration at '+expected+' s when the selection is '+selected,async()=>{
    const link=meter(1000);
    const {control}=link;
    prepareStart(link);
    control.duration.value=selected;
    control.ping=async()=>{
      assert.equal(control.duration.disabled,true);
      assert.equal(control.duration.inert,true);
      assert.equal(control.duration.value,expected);
      const [timeout]=link.alarms;
      assert.ok(timeout.time>2*expected*1000+5000);
      // Changing the property externally does not change this run.
      control.duration.value=7;
      return 25;
    };
    control.download=async(_signal,_id,durationMs)=>{
      assert.equal(durationMs,expected*1000);
      assert.equal(control.progress.value,0);
      return 144;
    };
    control.upload=async(_signal,_id,ping,durationMs)=>{
      assert.equal(durationMs,expected*1000);
      assert.equal(ping,25);
      assert.equal(control.progress.value,0.5);
      return 80;
    };
    await control.start();
    assert.equal(control.duration.disabled,false);
    assert.equal(control.duration.inert,false);
    assert.equal(control.progress.value,1);
    assert.equal(link.alarms.size,0);
  });
}

test('download crossing MAX in its last sample fires before upload starts',async()=>{
  const link=meter(1000);
  const {control}=link;
  prepareStart(link);
  let bursts=0;
  control.dial.triggerOverdriveBurst=()=>{bursts++;};
  control.ping=async()=>25;
  control.download=async()=>{control.live(249.8,false);return 250.1;};
  control.upload=async()=>80;
  await control.start();
  assert.equal(bursts,1);
  assert.equal(control.dial.value,0.8);
});

for(const cancel of [false,true]) {
  test(cancel?'cancellation parks the dial and keeps confirmed results':'completion keeps the final upload reading on the dial',async()=>{
    const link=meter(1000);
    const {control,document}=link;
    const results=prepareStart(link);
    control.progress.set(1,true);
    control.ping=async()=>{assert.equal(control.progress.value,0);return 25;};
    control.download=async()=>{control.live(180,false);return 180;};
    control.upload=async signal=>{
      assert.equal(control.dial.value,0);
      assert.equal(control.progress.value,0.5);
      assert.equal(document.activeElement,control.cancelButton);
      control.live(80,true);
      if(cancel)control.cancel();
      signal.throwIfAborted();
      return 79.68;
    };
    await control.start();
    assert.equal(document.activeElement,control.startButton);
    assert.equal(control.phase.textContent,cancel?'Проверка отменена':'Скорость отдачи');
    assert.equal(control.gauge['aria-valuetext'],cancel?'Проверка отменена':'Отдача: 79,68 Мбит/с');
    assert.equal(control.gauge['aria-valuenow'],cancel?'0':'79.68');
    assert.equal(control.dial.value,cancel?0:79.68/100);
    assert.equal(control.progress.value,cancel?0:1);
    assert.equal(control.duration.disabled,false);
    assert.equal(control.current.textContent,cancel?'—':'79,68');
    if(!cancel)assert.match(control.message.textContent,/Проверка завершена/);
    assert.equal(results['[data-speed-download]'].textContent,'180');
    assert.equal(results['[data-speed-upload]'].textContent,control.current.textContent);
  });
}
test('after cancellation a restarted check takes the new duration and completes',async()=>{
  const link=meter(1000);
  const {control}=link;
  prepareStart(link);
  control.duration.value=10;
  control.ping=signal=>new Promise((_,reject)=>{
    signal.addEventListener('abort',()=>reject(signal.reason),{once:true});
  });
  const pending=control.start();
  assert.equal(control.duration.disabled,true);
  control.cancel();
  await pending;
  assert.equal(control.duration.disabled,false);
  control.duration.value=1;
  control.ping=async()=>25;
  await control.start();
  assert.equal(link.elapsed(),2000);
  assert.equal(control.progress.value,1);
  assert.equal(control.duration.disabled,false);
  assert.equal(link.alarms.size,0);
});
test('upload adapts to a fast link with a 200 ms round trip',async()=>{
  const link=meter(12500,200);
  const value=await link.run('upload');
  assert.equal(link.elapsed(),phaseMs);
  assert.ok(link.calls.some(n=>n>4*MiB));
  assert.ok(value>60 && value<100);
  assert.equal(value,link.bytes*8/(phaseMs*1000));
});
test('missing upload acknowledgement is not counted',async()=>{
  const link=meter(0.01);
  await assert.rejects(link.run('upload',1000),/не подтвердил получение данных за 1 с$/);
  assert.equal(link.bytes,0);
});

test('switching languages keeps an active run and reformats its completed readings',async()=>{
  const link=meter(1000,0,'ru');
  const {control,document}=link;
  const {fields,localized,nodes}=connectSpeed(link);
  let markDownload, finishDownload, animations=0;
  const downloading=new Promise(resolve=>{markDownload=resolve;});
  link.window.AWGMotion={result(){++animations;}};
  control.startButton.focus();
  control.duration.value=7;
  control.ping=async()=>25.25;
  control.download=async(_signal,_id,durationMs)=>{
    assert.equal(durationMs,7000);
    control.progress.set(0.25,true);
    control.live(99.25,false);
    return new Promise(resolve=>{finishDownload=resolve;markDownload();});
  };
  control.upload=async(_signal,_id,_ping,durationMs)=>{
    assert.equal(durationMs,7000);
    return 79.68;
  };
  const pending=control.start();
  await downloading;
  assert.equal(control.phase.textContent,'Измеряем приём…');
  assert.equal(control.current.textContent,'99,25');
  const runId=control.runId,controller=control.controller,dial=control.dial.value;
  const before=animations;
  link.language='en';
  control.localize();
  assert.equal(control.runId,runId);
  assert.equal(control.controller,controller);
  assert.equal(control.progress.value,0.25);
  assert.equal(control.dial.value,dial);
  assert.equal(document.activeElement,control.cancelButton);
  assert.equal(animations,before);
  assert.equal(control.phase.textContent,'Measuring download speed…');
  assert.equal(control.current.textContent,'99.25');
  assert.equal(control.gauge['aria-label'],'Connection speed');
  assert.equal(control.gauge['aria-valuetext'],'Download: 99.25 Mbps');
  assert.equal(control.progress.label,'Speed test progress');
  assert.equal(nodes['[data-speed-ping]'].textContent,'25.25');
  assert.equal(localized.get('title').textContent,'Speed to the server');
  assert.equal(localized.get('mbps').textContent,'Mbps');
  assert.equal(fields['[role=spinbutton]']['aria-valuetext'],'7 seconds');
  assert.equal(fields['.dec']['aria-label'],'Decrease phase duration');
  assert.equal(control.duration.disabled,true);

  finishDownload(112.75);
  await pending;
  assert.equal(control.message.textContent,'Test complete. Download 112.75 Mbps, upload 79.68 Mbps.');
  assert.equal(document.activeElement,control.startButton);
  link.language='ru';
  control.localize();
  assert.equal(control.message.textContent,'Проверка завершена. Приём 112,75 Мбит/с, отдача 79,68 Мбит/с.');
  assert.equal(control.gauge['aria-valuetext'],'Отдача: 79,68 Мбит/с');
  assert.equal(nodes['[data-speed-download]'].textContent,'112,75');
  assert.equal(control.progress.value,1);
  assert.equal(control.duration.value,7);
  assert.equal(control.duration.disabled,false);
});

test('English markup and speed errors follow the panel locale',async()=>{
  const link=meter(1000,0,'en');
  const {control}=link;
  connectSpeed(link);
  assert.match(control.innerHTML,/Seconds per phase/);
  assert.match(control.innerHTML,/label="Speed test progress" done-label="100%"/);
  control.ping=async()=>25;
  link.onRequest=()=>({ok:false,status:409,json:async()=>({error:'Тест уже запущен'})});
  await control.start();
  assert.equal(control.phase.textContent,'Test could not finish');
  assert.equal(control.message.textContent,'A test is already running');
  link.language='ru';
  control.localize();
  assert.equal(control.phase.textContent,'Не удалось завершить');
  assert.equal(control.message.textContent,'Тест уже запущен');
  assert.equal(control.gauge['aria-valuetext'],'Не удалось завершить');

  link.language='en';
  link.onRequest=()=>({ok:false,status:503,json:async()=>({})});
  await assert.rejects(link.run('upload',1000),/Server error \(503\)/);
  const slow=meter(0.01,0,'en');
  await assert.rejects(slow.run('upload',1000),/did not acknowledge the upload within 1 sec$/);
});
