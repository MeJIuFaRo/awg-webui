import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {createContext,runInContext} from 'node:vm';

const clockSource=readFileSync(new URL('../web/clock.js',import.meta.url),'utf8');
const trafficSource=readFileSync(new URL('../web/traffic.js',import.meta.url),'utf8');
const time=Date.UTC(2026,1,16,15,37,44);

function chart(language='ru') {
  const nodes=new Map();
  const node=selector=>{
    if(!nodes.has(selector))nodes.set(selector,{
      events:{},style:{},clientWidth:600,hidden:true,classList:{toggle(){}},
      setAttribute(key,value){this[key]=value;},
      addEventListener(event,listener){this.events[event]=listener;}
    });
    return nodes.get(selector);
  };
  const daily=node('day');
  daily.dataset={period:'1440'};
  const window={AWGI18n:{tr:(ru,en)=>language==='en'?en:ru,locale:()=>language==='en'?'en-US':'ru-RU'}};
  const context=createContext({
    window, performance:{now:()=>1}, URLSearchParams,
    document:{querySelector:node,querySelectorAll:()=>[daily]},
    ResizeObserver:class {observe(){} disconnect(){}}
  });
  runInContext(clockSource,context);
  context.AWGClock=window.AWGClock;
  context.AWGClock.apply({timeZone:'UTC',nowMs:time,offsetMs:0});
  runInContext(trafficSource,context);
  return {traffic:window.AWGTraffic,node,daily,setLanguage:value=>{language=value;}};
}

test('switching languages reformats current readings, chart intervals and tooltips',async()=>{
  const {traffic,node,setLanguage}=chart();
  assert.match(traffic.controls(),/aria-label="Интервал графика"/);
  assert.match(traffic.controls(),/aria-pressed="true">12 ч/);
  traffic.mount();
  assert.equal(node('#chart-empty').textContent,'Собираем первые измерения…');
  await traffic.refresh(async path=>{
    assert.equal(path,'/traffic');
    return {now:time,points:[{time,rx:0.000001,tx:87.34}]};
  });
  const showLatest=()=>node('.chart-wrap').events.keydown({key:'End',preventDefault(){}});
  showLatest();
  assert.equal(node('#rate-rx').textContent,'< 0,00001 Мбит/с');
  assert.equal(node('#traffic-rate').textContent,'87,34 Мбит/с');
  assert.match(node('#chart-tooltip').textContent,/16\.02.*15:37:44\n↓ Приём: < 0,00001 Мбит\/с\n↑ Передача: 87,34 Мбит\/с/);
  assert.match(node('#chart-axis').innerHTML,/datetime="2026-02-16T15:37:44.000Z"/);

  setLanguage('en');
  assert.match(traffic.controls(),/aria-label="Chart time range"/);
  assert.match(traffic.controls(),/aria-pressed="true">12 h/);
  assert.match(traffic.controls(),/>30 days</);
  traffic.mount();
  showLatest();
  assert.equal(node('#rate-rx').textContent,'< 0.00001 Mbps');
  assert.equal(node('#traffic-rate').textContent,'87.34 Mbps');
  assert.match(node('#chart-tooltip').textContent,/02\/16.*15:37:44\n↓ Receive: < 0.00001 Mbps\n↑ Send: 87.34 Mbps/);
  assert.match(node('#chart-axis').innerHTML,/datetime="2026-02-16T15:37:44.000Z"/);
});

test('English strings also cover summary intervals and empty or failed history',async()=>{
  const {traffic,node,daily}=chart('en');
  traffic.reset('peer-1');
  traffic.mount();
  assert.equal(node('#chart-empty').textContent,'No measurements in this time range');
  let respond;
  // Keep the summary pending so the loading label is observable.
  await traffic.refresh(async path=>{
    if(path.includes('minutes=')){
      assert.equal(path,'/traffic?minutes=1440&client=peer-1');
      return new Promise(resolve=>{respond=resolve;});
    }
    assert.equal(path,'/traffic?client=peer-1');
    return {now:time,client:'peer-1',points:[]};
  });
  daily.events.click();
  assert.equal(node('#chart-empty').textContent,'Loading traffic history…');
  respond({now:time,stepMs:360000,client:'peer-1',points:[{time,rx:0.1,tx:0.25}]});
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(node('.chart-local').textContent,'Average over 6 min · UTC');
  assert.equal(node('#chart-note').textContent,'No recent measurements');
  assert.equal(node('#chart-empty').hidden,true);
  assert.match(node('#chart-scale').innerHTML,/<span>0\.24<\/span>/);
  await traffic.refresh(async()=>{throw new Error('test failure');});
  assert.equal(node('#chart-empty').textContent,'Traffic history is temporarily unavailable');
  assert.equal(node('#chart-note').textContent,'Could not update traffic history');
});
