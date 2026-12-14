import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/speed.js', import.meta.url), 'utf8');
const MiB = 1024 * 1024;
const phaseMs = 7000;

// Advance time only when the simulated link transfers data. A timeout can
// interrupt a download between reads, or a POST before its acknowledgement.
function meter(bytesPerMs, pingMs=0) {
  let now = 0, alarm, Speed;
  const calls = [];
  const parent = new AbortController();
  const link = {calls, parent, bytes:0, elapsed:()=>now};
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
    setTimeout(fire,ms){alarm={fire,time:now+ms};return alarm;},
    clearTimeout(id){if (alarm===id) alarm=null;},
    AbortController,DOMException
  });
  const control = new Speed();
  control.live = ()=>{};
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
  });
  test(phase+' uses a smaller volume on slow links',async()=>{
    const link=meter(8);
    const value=await link.run(phase);
    assert.equal(link.elapsed(),phaseMs);
    assert.ok(link.bytes>0 && link.bytes<=8*phaseMs);
    assert.equal(value,link.bytes*8/(phaseMs*1000));
  });
  test(phase+' cancellation is not a successful timeout',async()=>{
    const link=meter(1000);
    link.onRequest=({signal})=>{link.parent.abort(); signal.throwIfAborted();};
    await assert.rejects(link.run(phase),{name:'AbortError'});
  });
  test(phase+' propagates HTTP failures',async()=>{
    const link=meter(1000);
    link.onRequest=()=>({ok:false,status:429,json:async()=>({error:'occupied'})});
    await assert.rejects(link.run(phase),/occupied/);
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
