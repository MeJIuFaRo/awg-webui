/* Interaction feedback. State, focus and network requests never await a frame. */
(() => {
  'use strict';
  const fx = window.SakugaFX;
  const dialog = document.querySelector('#modal');
  const toasts = document.querySelector('#toasts');
  const canvas = document.querySelector('canvas.sakuga-fx');
  const jobs = new Map();

  // Participate in the vendor clock (including look.mjs) only while moving.
  class MotionClock extends fx.Base {
    frame(dt) {
      for (const [el, job] of jobs) {
        const {spring, paint} = job;
        const x = spring.step(dt);
        if (!el.isConnected || fx.calm ||
            (Math.abs(x - spring.to) < .001 && Math.abs(spring.v) < .01)) {
          jobs.delete(el);
          clear(el);
          if (el.isConnected && !fx.calm && spring.to) paint(spring.to);
        } else paint(x);
      }
      if (!jobs.size) this.remove();
    }
  }
  fx.define('awg-motion-clock', MotionClock);
  const clock = document.createElement('awg-motion-clock');
  clock.hidden = true;

  function clear(el) {
    el.style.removeProperty('translate');
    el.style.removeProperty('scale');
    el.style.removeProperty('rotate');
  }
  function spring(el, paint, {from=1, to=0, k=460, damping=24}={}) {
    if (!el?.isConnected || fx.calm) return;
    if (jobs.has(el)) clear(el);
    const s = new fx.Spring(from, k, damping);
    s.to = to;
    jobs.set(el, {spring:s,paint});
    paint(from);
    if (!clock.isConnected) document.body.append(clock);
  }
  function enter(el, distance=9) {
    spring(el, x => { el.style.translate = '0 '+(-distance*x)+'px'; });
  }
  function shake(el) {
    spring(el, x => { el.style.translate = (6*x)+'px 0'; }, {k:850,damping:13});
  }
  function accent(el, kind='tick') {
    if (!el?.isConnected || fx.calm) return;
    const c = fx.at(el, 1, 0);
    if (!c.w || !c.h) return;
    const x = c.x - Math.min(7,c.w*.18), y = c.y + 2;
    if (kind==='spark') fx.kira(x,y,{r:11,life:.46});
    else if (kind==='cut') fx.slash(x-3,y,{len:33,thick:5,ang:-.72,life:.32});
    else fx.ticks(x,y,{n:3,dir:-.92,r:4,len:11,fan:.44,life:.34});
  }

  // Top-layer dialogs sit above even a fixed canvas with maximum z-index.
  // Lift the same canvas (and non-interactive notices) without moving focus.
  function lift(node, on) {
    // The global canvas also draws the speed test. Keep it and any prior
    // notices below credential dialogs, including when a field gains focus.
    if (on && dialog.querySelector('sakuga-input[type=password],#relay-auth,#native-admin-warning,.native-admin-result')) on=false;
    if (!node.showPopover) return;
    if (on && !node.hasAttribute('popover')) {
      node.setAttribute('popover','manual');
      try { node.showPopover(); } catch { node.removeAttribute('popover'); }
    } else if (!on && node.hasAttribute('popover')) {
      if (node.matches(':popover-open')) node.hidePopover();
      node.removeAttribute('popover');
    }
  }
  function protectQR() {
    const img = dialog.querySelector('.profile-qr img');
    if (!img || !dialog.open) { canvas.style.clipPath=''; return; }
    const r = img.getBoundingClientRect();
    const l=r.left-4, t=r.top-4, b=r.bottom+4, x=r.right+4;
    canvas.style.clipPath='polygon(evenodd,0 0,100% 0,100% 100%,0 100%,0 0,'+
      l+'px '+t+'px,'+x+'px '+t+'px,'+x+'px '+b+'px,'+l+'px '+b+'px,'+l+'px '+t+'px)';
  }
  let dismissAt;
  function openDialog() {
    // Animate the contents, never the outer dialog or its focus trap.
    dismissAt=fx.at(dialog,.5,.5);
    enter(dialog.querySelector('.modal-inner'),22);
    lift(canvas,!!dialog.querySelector('sakuga-input,sakuga-checkbox,sakuga-select,sakuga-progress,#certificate-files'));
    lift(toasts,toasts.childElementCount>0);
    protectQR();
  }
  // The relay selector loads asynchronously. On phones, expanding the
  // selector moves the QR below it even when the dialog is already full.
  const relaySize = new ResizeObserver(() => {
    if (!dialog.open || !dialog.querySelector('#profile-relay')) return;
    lift(canvas,true);
    protectQR();
  });
  function profile(zoom=false) {
    relaySize.disconnect();
    const picker = dialog.querySelector('.profile-relay');
    if (picker) relaySize.observe(picker);
    protectQR();
    // Never scale, smear or clone the code or the private configuration.
    enter(dialog.querySelector(zoom?'.qr-zoom-bar':'.profile-info .tabs-line'));
    accent(dialog.querySelector(zoom?'[data-action="qr-zoom-close"]':'.tabs-line .subtle'),'spark');
  }
  dialog.addEventListener('scroll',protectQR,{passive:true});
  window.addEventListener('resize',protectQR);
  dialog.addEventListener('close',()=>{
    if (dialog.open) return;
    relaySize.disconnect();
    lift(canvas,false);
    lift(toasts,false);
    canvas.style.clipPath='';
    if (dismissAt && !fx.calm) {
      fx.ring(dismissAt.x,dismissAt.y,{rx:49,ry:12,w:4,life:.33});
      fx.windRibbon(dismissAt.x,dismissAt.y,{len:64,thick:6,ang:-1.42,life:.35});
    }
    dismissAt=null;
  });

  // Delegate through the composed path so dynamic controls and sortable's
  // shadow buttons participate. The vendor button and toggle own their hits.
  function control(e) {
    const path=e.composedPath();
    if (path.some(n=>n.matches?.('sakuga-toggle,sakuga-button,sakuga-stepper,sakuga-hold-button,sakuga-dial,sakuga-tabs,sakuga-dropzone,sakuga-tooltip,sakuga-checkbox,sakuga-input,sakuga-slider,sakuga-accordion,sakuga-select,sakuga-copy,.peer-menu-trigger,.github-star'))) return;
    const el=path.find(n=>n.matches?.('button,a[href]'));
    if (!el || el.disabled || el.matches('.handle,.profile-qr-action')) return;
    return el;
  }
  const pressed=new Map();
  function compress(el, amount) {
    const height=1-amount;
    el.style.scale=(1/height)+' '+height;
  }
  function press(e, id) {
    const el=control(e);
    if (!el || fx.calm) return;
    const strength=el.matches('.small-button,.icon-button,.actions button') ? .15 : .09;
    pressed.set(id,el);
    spring(el,x=>compress(el,x*strength),{from:0,to:1,k:780,damping:36});
  }
  function release(id) {
    const el=pressed.get(id);
    if (!el) return;
    pressed.delete(id);
    if (fx.calm) clear(el);
    else spring(el,x=>compress(el,x*.085));
  }
  document.addEventListener('pointerdown',e=>{if(e.button===0)press(e,e.pointerId);},true);
  for (const event of ['pointerup','pointercancel']) document.addEventListener(event,e=>release(e.pointerId),true);
  document.addEventListener('keydown',e=>{
    if (!e.repeat && (e.key===' ' || e.key==='Enter')) press(e,e.key);
  },true);
  document.addEventListener('keyup',e=>release(e.key),true);
  window.addEventListener('blur',()=>{for(const key of pressed.keys())release(key);});
  matchMedia('(prefers-reduced-motion: reduce)').addEventListener('change',e=>{
    if (!e.matches) return;
    for(const el of pressed.values())clear(el);
    pressed.clear();
    for(const el of jobs.keys())clear(el);
    jobs.clear();
  });

  function selectTab(el,group) {
    const prev=group.querySelector('.active,.subtle,[aria-pressed="true"]');
    if (!prev || prev===el) {accent(el);return;}
    const vertical=group.matches('.navigation');
    const a=fx.at(prev,vertical ? .045 : .5,vertical ? .5 : .98);
    const b=fx.at(el,vertical ? .045 : .5,vertical ? .5 : .98);
    if (vertical) {
      fx.windRibbon(b.x,b.y,{len:Math.min(50,Math.abs(a.y-b.y)),ang:b.y>a.y?1.57:-1.57,thick:4,life:.35});
    } else {
      // Keep the trail under the label, including when a row wraps on mobile.
      const dir = b.x >= a.x ? 1 : -1;
      const travel = Math.max(22,Math.min(96,Math.abs(b.x-a.x)));
      fx.smearTrail(b.x-dir*travel,b.y+1,8,2,{dir,travel,tail:travel*.72,life:.31});
    }
    fx.later(95,()=>fx.puff(b.x,b.y+3,{size:5,n:3,vy:9,life:.32}));
  }

  document.addEventListener('click',e=>{
    if (fx.calm || e.button>0) return;
    const el=control(e);
    if (!el) return;
    if (dialog.contains(el)) {lift(canvas,true);protectQR();}
    const group=el.closest('.navigation,.mobile-nav,.periods,.tabs-line');
    const action=el.dataset.action;
    const critical=el.matches('.danger,[data-action="delete-client"],[data-action="delete"]');
    spring(el,x=>{
      compress(el,x*(group ? .075 : .125));
      if (critical) el.style.rotate=(-5*x)+'deg';
    },{k:540,damping:19});
    if (group) selectTab(el,group);
    else if (critical || action==='close-modal' || action==='rotate-client') accent(el,'cut');
    else if (action==='refresh' || action==='refresh-all' || action==='check-updates' || el.id==='theme' || action==='restart') {
      const icon=el.querySelector('svg')||el;
      spring(icon,x=>{icon.style.rotate=(-135*x)+'deg';},{k:270,damping:20});
      accent(el);
    } else if (action==='download-profile'||el.type==='submit') {
      const p=fx.at(el,.15,1);
      fx.puff(p.x,p.y,{n:4,size:7,vx:-18,vy:13,life:.43});
      accent(el);
    } else if (action==='qr-prev'||action==='qr-next'||el.classList.contains('text-link')) {
      const p=fx.at(el,.5,1);
      fx.windRibbon(p.x,p.y,{ang:action==='qr-prev'?Math.PI:0,len:44,thick:5,life:.32});
    } else accent(el);
  },true);

  document.addEventListener('focusin',e=>{
    const el=e.target;
    if (!el.matches('sakuga-input[multiline],select') || fx.calm) return;
    if (dialog.contains(el)) lift(canvas,true);
    accent(el);
  });
  const lastStroke=new WeakMap();
  document.addEventListener('input',e=>{
    const el=e.target;
    if (fx.calm || e.isComposing || !el.matches('sakuga-input[multiline]')) return;
    if (fx.now-(lastStroke.get(el)??-1)<.12) return;
    lastStroke.set(el,fx.now);
    const p=fx.at(el,.04,1);
    fx.puff(p.x,p.y+1,{n:3,size:4,vx:-9,vy:8,life:.27});
  });
  document.addEventListener('change',e=>{
    const el=e.target;
    if (fx.calm || !el.matches('select,input[type=checkbox],input[type=time],input[type=file]')) return;
    if(dialog.contains(el))lift(canvas,true);
    spring(el,x=>compress(el,x*(el.type==='checkbox' ? .23 : .045)));
    accent(el,el.type==='checkbox'?'cut':'spark');
  },true);
  document.addEventListener('invalid',e=>{if(e.target.matches('sakuga-input,sakuga-checkbox,select'))shake(e.target);},true);

  function result(el,error=false) {
    if (!el || fx.calm) return;
    if (error) shake(el);
    else { enter(el,7);accent(el,'spark'); }
  }
  function notice(node,error) {
    if (dialog.open) lift(toasts,true);
    if (error) shake(node);
    else {
      spring(node,x=>{node.style.translate=(36*x)+'px 0';compress(node,.09*x);});
      fx.later(95,()=>{
        if(!node.isConnected || fx.calm)return;
        const p=fx.at(node,.04,.8);
        fx.puff(p.x,p.y,{n:4,size:6,vx:-20,life:.4});
        accent(node,'spark');
      });
    }
    fx.later(4750,()=>{
      if (!node.isConnected) return;
      if(fx.calm){node.remove();return;}
      spring(node,x=>{node.style.scale=String(Math.max(0,1-x));},{from:0,to:1,k:500,damping:40});
      fx.later(250,()=>node.remove());
    });
  }
  window.AWGMotion={enter,openDialog,profile,result,notice,updateDialog:open=>lift(canvas,open || dialog.open)};
})();
