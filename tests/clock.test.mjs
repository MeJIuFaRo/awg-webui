import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

function panel() {
  const window = {};
  let tick = 0;
  runInNewContext(readFileSync(new URL('../web/clock.js',import.meta.url),'utf8'), {
    window, performance:{now:()=>tick}
  });
  return {clock:window.AWGClock, advance:ms=>{tick+=ms;}};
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
