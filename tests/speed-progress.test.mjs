import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

const source=readFileSync(new URL('../web/vendor/progress.js',import.meta.url),'utf8');

// Record which canvas receives each effect, including delayed particles.
function progress(speed=true) {
  let Progress;
  const layers=[], done=[];
  const node=()=>({style:{setProperty(){}},addEventListener(){},setAttribute(){},
    getBoundingClientRect:()=>({top:20,bottom:200}),offsetHeight:24});
  class Base {
    root={prepend(){}};
    connectedCallback(){if(!this.ready){this.ready=true;this.setup();}}
    disconnectedCallback(){}
    hasAttribute(key){return speed && key==='data-speed-progress';}
    getAttribute(key){return key==='done-label'?'100%':null;}
    backLayer(){return {c:{remove(){}},live:[]};}
    emit(event){done.push(event);}
    $(){return node();}
  }
  const add=(life,draw,layer)=>{
    const part={life,draw};
    layers.push(layer);
    layer?.live.push(part);
    return part;
  };
  const emit=(x,y,options)=>add(options.life,null,options.layer);
  const fx={version:2,Base,define:(_,cls)=>{Progress=cls;},add,
    Spring:class {constructor(x){this.x=this.to=x;} step(){return this.to;}},
    at:()=>({x:150,y:110,w:280,h:24}),clamp:v=>Math.max(0,Math.min(v,1)),
    lerp:(a,b,k)=>a+(b-a)*k,rnd:()=>0.5,P:{},words:{don:[100],gogo:[100]},
    paint:()=>({width:100,height:40}),tune:{fxScale:1,sfxSize:1},
    persist:(fn,layer)=>add(Infinity,fn,layer),burst:emit,puff:emit,lines:emit,shards:emit,
    ticks:()=>layers.push(undefined),sfx:()=>layers.push(undefined)};
  runInNewContext(source,{window:{SakugaFX:fx},innerHeight:844});
  const bar=new Progress();
  bar.connectedCallback();
  return {bar,layers,done};
}

test('speed progress and completion effects move with their own canvas',()=>{
  const {bar,layers,done}=progress();
  for(const p of [0.4,0.8]){bar.set(p,true);bar.frame(1/60);}
  const loading=bar.back.live.filter(part=>part.life!==Infinity);
  assert.ok(loading.length>0);
  bar.set(1,true);
  bar.frame(1/60);
  bar.frame(1/60);
  assert.ok(loading.every(part=>!bar.back.live.includes(part)),'loading particles outlived their phase');
  assert.deepEqual(done,['sakuga:done']);
  assert.equal(bar.pct.textContent,'100%');
  assert.ok(layers.length>8);
  assert.ok(layers.every(layer=>layer===bar.back),'an effect escaped to the fixed screen canvas');
  bar.reset();
  assert.equal(bar.back.live.length,1,'reset left particles from the previous test');
  assert.equal(bar.done,false);
  const canvas=bar.back;
  bar.disconnectedCallback();
  assert.equal(canvas.live.length,0);
  bar.connectedCallback();
  assert.equal(bar.back,canvas);
  assert.equal(bar.back.live.length,1);
});

test('restore dialog progress keeps its original viewport layer',()=>{
  const {bar,layers,done}=progress(false);
  assert.equal(layers[0],undefined);
  bar.set(1,true);
  bar.frame(1/60);
  assert.deepEqual(done,['sakuga:done']);
  assert.ok(layers.includes(bar.back));
});
