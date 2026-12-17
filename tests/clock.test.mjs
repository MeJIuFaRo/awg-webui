import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

function panel(language) {
  const window = {};
  if(language)window.AWGI18n={tr:(ru,en)=>language==='en'?en:ru,locale:()=>language==='en'?'en-US':'ru-RU'};
  let tick = 0;
  runInNewContext(readFileSync(new URL('../web/clock.js',import.meta.url),'utf8'), {
    window, performance:{now:()=>tick}
  });
  return {clock:window.AWGClock, advance:ms=>{tick+=ms;}, setLanguage:value=>{language=value;}};
}

test('the panel uses the server clock, not the browser timezone or wall time',()=>{
  const {clock,advance} = panel();
  const t = Date.UTC(2026,1,1,20,59,59);
  const hhmm = {hour:'2-digit',minute:'2-digit',hourCycle:'h23'};
  clock.apply({timeZone:'Europe/Moscow',nowMs:t,offsetMs:0,defaultTimeZone:'Europe/Moscow'});
  assert.equal(clock.label(),'Europe/Moscow');
  assert.equal(clock.format(t,hhmm),'23:59');
  advance(2000);
  assert.equal(clock.format(clock.now(),hhmm),'00:00');
  clock.apply({timeZone:'UTC',nowMs:t+3000,offsetMs:3000,defaultTimeZone:'Europe/Moscow'});
  assert.equal(clock.format(t,hhmm),'21:00');
  assert.equal(clock.format(clock.now(),hhmm),'21:00');
  assert.equal(clock.now(),t);
  assert.equal(clock.label(),'UTC');
  assert.equal(clock.defaultZone(),'Europe/Moscow');
});

test('winter and summer dates use their own daylight saving rules',()=>{
  const {clock} = panel();
  clock.apply({timeZone:'Europe/Berlin',nowMs:Date.now(),offsetMs:0});
  for (const [month,expected] of [[0,'13'],[6,'14']]) {
    assert.equal(clock.format(new Date(Date.UTC(2026,month,1,12)),{hour:'2-digit',hourCycle:'h23'}),expected);
  }
  assert.equal(clock.format(NaN,{}),'Нет данных');
  clock.reset();
  assert.equal(clock.label(),'UTC');
});

test('language changes refresh date formats and preserve the UTC server clock and 24-hour time',()=>{
  const {clock,setLanguage,advance} = panel('ru');
  const t = Date.UTC(2026,11,17,17,5);
  const options = {day:'2-digit',month:'long',hour:'2-digit',minute:'2-digit'};
  clock.apply({timeZone:'UTC',nowMs:t+30000,offsetMs:30000,defaultTimeZone:'Europe/Moscow'});
  const russian = clock.format(t,options);
  assert.match(russian,/17 декабря.*17:05/);
  setLanguage('en');
  assert.match(clock.format(t,options),/December 17.*17:05/);
  assert.doesNotMatch(clock.format(t,options),/PM/);
  assert.equal(clock.format(NaN,options),'No data');
  assert.equal(clock.label(),'UTC');
  assert.equal(clock.defaultZone(),'Europe/Moscow');
  advance(60000);
  assert.equal(clock.now(),t+60000);
  assert.match(clock.format(clock.now(),options),/17:06/);
  setLanguage('ru');
  assert.equal(clock.format(t,options),russian);
});
