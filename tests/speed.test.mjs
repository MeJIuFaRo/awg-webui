import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext,Script} from 'node:vm';

const source = readFileSync(new URL('../web/speed.js', import.meta.url), 'utf8');
const dialScript = new Script(readFileSync(new URL('../web/vendor/dial.js',import.meta.url),'utf8'));
const MiB = 1024 * 1024;
const phaseMs = 7000;

// Exercise the real dial, its spring and its frame subscription. No canvas
// drawing or wall-clock timers are needed to inspect the SVG and its red arc.
function speedDial(){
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
  dial.$=node;dial.$$=()=>[];dial.backLayer=()=>null;dial.emit=()=>{};
  dial.connectedCallback();
  return {dial,fx:window.SakugaFX};
}

// Simulate data transfers and animation frames separately so a stalled
// download or an unacknowledged POST can be tested without real timers.
function meter(bytesPerMs, pingMs=0) {
  let now = 0, alarm, Speed, frameId=0;
  const frames = new Map();
  const calls = [];
  const parent = new AbortController();
  const link = {calls, parent, bytes:0, elapsed:()=>now, document:{}, frames,
    advance(ms){
      now+=ms;
      const callbacks=[...frames.values()];
      frames.clear();
      for(const callback of callbacks)callback(now);
    }
  };
  function transmit(n, signal, delay=0) {
    const end = now + n / bytesPerMs + delay;
    if (end > alarm.time) {
      now = alarm.time;
      alarm.fire();
    } else now = end;
    signal.throwIfAborted();
    link.bytes += n;
  }
  async function fetch(url, options) {
    const up = options.method === 'POST';
    const size = up ? options.body.byteLength : Number(new URL(url,'https://panel.test').searchParams.get('bytes'));
    assert.ok(size > 0 && size <= (up ? 8 : 16) * MiB);
    assert.ok(now < phaseMs);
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
    setTimeout(fire,ms){alarm={fire,time:now+ms};return alarm;},
    clearTimeout(id){if (alarm===id) alarm=null;},
    AbortController,DOMException,document:link.document,window:{}
  });
  const control = link.control = new Speed();
  control.current={};
  control.limit={};
  control.mid={};
  control.gauge={setAttribute(key,value){this[key]=value;},toggleAttribute(key,on){this[key]=on;}};
  const {dial,fx}=speedDial();
  control.dial=dial;
  control.dialPaused=false;
  link.fx=fx;
  control.progress={
    value:0,
    set(value,instant){assert.equal(instant,true);this.value=value;},
    reset(){this.value=0;}
  };
  control.resetGauge('Нет измерения');
  link.run = phase=>control[phase](parent.signal,control.runId,pingMs);
  return link;
}

for(const phase of ['download','upload']) {
  test(phase+' continues for seven seconds beyond the old byte cap',async()=>{
    const link=meter(18000);
    const value=await link.run(phase);
    assert.equal(link.elapsed(),phaseMs);
    assert.ok(link.bytes > (phase==='download'?32:16)*MiB);
    assert.equal(value,link.bytes*8/(phaseMs*1000));
    assert.ok(value>140 && value<=144.01);
    assert.equal(link.control.limit.textContent,'200');
    assert.equal(link.control.dial.value,1.4);
    assert.equal(link.frames.size,0);
  });
  test(phase+' uses a smaller volume on slow links',async()=>{
    const link=meter(8);
    const value=await link.run(phase);
    assert.equal(link.elapsed(),phaseMs);
    assert.ok(link.bytes>0 && link.bytes<=8*phaseMs);
    assert.equal(value,link.bytes*8/(phaseMs*1000));
    assert.equal(link.control.limit.textContent,'0,2');
    assert.ok(link.control.dial.value>0);
  });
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
    const pending=link.run(phase);
    link.advance(phaseMs/2);
    assert.equal(control.progress.value,base+0.25);
    link.advance(phaseMs/2-1);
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
test('only the dial is rounded to a 0.1 step, while the meter reports Mbps',()=>{
  const {control}=meter(1000);
  control.live(144.38,'Приём');
  assert.equal(control.dial.value,1.4);
  assert.equal(control.current.textContent,'144,38');
  assert.equal(control.gauge['aria-valuenow'],'144.38');
  assert.equal(control.gauge['aria-valuemax'],'200');
  assert.equal(control.gauge['aria-valuetext'],'Приём: 144,38 Мбит/с');
});
test('only speeds above 100 Mbps enter the red sector, including during spring overshoot',()=>{
  const {control,fx}=meter(1000);
  const {dial}=control;
  const angle=()=>Number(dial.ptr.transform.match(/rotate\(([-.\d]+)\)/)[1]);
  const rates=[0,90,100,100.001,99.999,200,90,198,100,0,101,9800,100.01,99,0.064,1.27,50,80,144.38,201,400,401,2000,0];
  // Both the actual 150 ms sample cadence and long enough for a full overshoot.
  for(const frames of [9,60])for(const mbps of rates){
    control.live(mbps,'Приём');
    const red=mbps>100;
    assert.equal(control.gauge['data-redline'],red);
    assert.equal(dial.arcRed.classList.show,red);
    assert.equal(dial.value>1,red);
    if(mbps>=10)assert.equal(control.mid.textContent,'100');
    assert.ok(Number(control.gauge['aria-valuemax'])>=mbps);
    assert.equal(Number(control.gauge['aria-valuenow']),mbps);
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
    control.resetGauge('Измерение отдачи');
    control.live(mbps,'Отдача');
    control.live(mbps,'Отдача',true);
    const angle=dial.ptr.transform;
    const start=fx.now,local=dial._t;
    for(let i=0;i<120;i++)fx.advance(1/60);
    assert.ok(fx.now>start);
    assert.equal(dial._t,local);
    assert.equal(dial.ptr.transform,angle);
    assert.equal(dial.arcRed.classList.show,mbps>100);
    assert.equal(Number(control.gauge['aria-valuenow']),mbps);
    assert.ok(dial.value>0);
  }
});
for(const cancel of [false,true]) {
  test(cancel?'cancellation parks the dial and keeps confirmed results':'completion keeps the final upload reading on the dial',async()=>{
    const {control,document}=meter(1000);
    const results={};
    const button=()=>({
      focus(){document.activeElement=this;},
      set disabled(value){if(value&&document.activeElement===this)document.activeElement=null;}
    });
    control.isConnected=true;
    control.startButton=button();
    control.cancelButton=button();
    control.startButton.focus();
    control.phase={};
    control.message={classList:{toggle(){}}};
    control.querySelector=selector=>results[selector]??={};
    control.progress.set(1,true);
    control.ping=async()=>{assert.equal(control.progress.value,0);return 25;};
    control.download=async()=>{control.live(180,'Приём');return 180;};
    control.upload=async signal=>{
      assert.equal(control.dial.value,0);
      assert.equal(control.progress.value,0.5);
      assert.equal(document.activeElement,control.cancelButton);
      control.live(80,'Отдача');
      if(cancel)control.cancel();
      signal.throwIfAborted();
      return 79.68;
    };
    await control.start();
    assert.equal(document.activeElement,control.startButton);
    assert.equal(control.phase.textContent,cancel?'Проверка отменена':'Скорость отдачи');
    assert.equal(control.gauge['aria-valuetext'],cancel?'Проверка отменена':'Отдача: 79,68 Мбит/с');
    assert.equal(control.gauge['aria-valuenow'],cancel?'0':'79.68');
    assert.equal(control.dial.value,cancel?0:0.8);
    assert.equal(control.progress.value,cancel?0:1);
    assert.equal(control.current.textContent,cancel?'—':'79,68');
    if(!cancel)assert.match(control.message.textContent,/Проверка завершена/);
    assert.equal(results['[data-speed-download]'].textContent,'180');
    assert.equal(results['[data-speed-upload]'].textContent,control.current.textContent);
  });
}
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
  await assert.rejects(link.run('upload'),/подтвердил|отдач/);
  assert.equal(link.bytes,0);
});
