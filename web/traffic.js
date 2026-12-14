/* Rolling traffic history. Server timestamps are epoch milliseconds. */
(() => {
  'use strict';
  const PERIODS = [15, 60, 180, 360, 720];
  const MAX_AGE = 720 * 60000;
  const GAP = 11000;
  const STALE = 18000;
  const $ = sel => document.querySelector(sel);
  const number = new Intl.NumberFormat('ru-RU', {maximumFractionDigits:2});
  const fine = new Intl.NumberFormat('ru-RU', {maximumFractionDigits:5});
  const clock = new Intl.DateTimeFormat('ru-RU', {hour:'2-digit', minute:'2-digit',hourCycle:'h23'});
  const precise = new Intl.DateTimeFormat('ru-RU', {day:'2-digit',month:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hourCycle:'h23'});
  let history = [], now = 0, period = 720, loading = false, failed = false, generation = 0;
  let observer, selected = null, displayed = [];

  function rateText(value) {
    if (!Number.isFinite(value)) return '—';
    if (value > 0 && value < 0.00001) return '< 0,00001 Мбит/с';
    return (value < 0.1 ? fine : number).format(value) + ' Мбит/с';
  }
  function chartStep(peak) {
    if (peak === 0) return 0.25;
    const target = Math.max(0.00001, peak / 4);
    const magnitude = 10 ** Math.floor(Math.log10(target));
    return ([1, 2, 2.5, 3, 4, 5, 6, 8, 10].find(n => n * magnitude >= target) || 10) * magnitude;
  }
  function reset() {
    generation++;
    observer?.disconnect();
    history = []; displayed = []; now = 0; period = 720; selected = null; failed = loading = false;
  }
  async function refresh(api) {
    if (loading) return;
    loading = true;
    const session = generation;
    try {
      const cursor = history.at(-1)?.time;
      const r = await api('/traffic' + (cursor ? '?since=' + cursor : ''));
      if (session !== generation) return;
      if (!Number.isFinite(r.now) || !Array.isArray(r.points)) throw Error('history');
      if (r.now < now) history = [];
      now = r.now;
      history = history.filter(p => p.time > now - MAX_AGE && p.time <= now);
      for (const p of r.points) {
        if (p.time > (history.at(-1)?.time || now - MAX_AGE) && p.time <= now &&
            Number.isFinite(p.rx) && Number.isFinite(p.tx) && p.rx >= 0 && p.tx >= 0) history.push(p);
      }
      failed = false;
    } catch {
      if (session === generation) failed = true;
    } finally {
      if (session === generation) {loading = false; draw();}
    }
  }

  function controls() {
    return '<div class="chart-toolbar"><div class="periods" role="group" aria-label="Интервал графика">' +
      PERIODS.map(n => '<button type="button" data-period="'+n+'" aria-pressed="'+(period===n)+'">'+(n<60?n+' мин':n/60+' ч')+'</button>').join('') +
      '</div><span class="chart-local">Местное время</span></div>';
  }
  function mount() {
    observer?.disconnect();
    const plot = $('.chart-wrap');
    selected = null;
    if (!plot) return;
    for (const btn of document.querySelectorAll('[data-period]')) btn.addEventListener('click', () => {
      period = Number(btn.dataset.period);
      for (const el of document.querySelectorAll('[data-period]')) el.setAttribute('aria-pressed',String(el===btn));
      selected = null;
      draw();
    });
    const inspect = e => {
      const box = plot.getBoundingClientRect();
      const f = Math.max(0, Math.min(1, (e.clientX - box.left) / box.width));
      selected = now - (1 - f) * period * 60000;
      showAt();
    };
    const close = () => {selected = null; showAt();};
    plot.addEventListener('pointermove',inspect);
    plot.addEventListener('pointerdown',inspect);
    plot.addEventListener('pointerleave',e=>{if(e.pointerType==='mouse')close();});
    plot.addEventListener('pointercancel',close);
    plot.addEventListener('blur',close);
    plot.addEventListener('keydown',e=>{
      if (e.key==='Escape') {close();return;}
      if (!displayed.length || !['ArrowLeft','ArrowRight','Home','End'].includes(e.key)) return;
      e.preventDefault();
      let i = selected == null ? displayed.length-1 : nearest(selected);
      if (e.key==='Home') i=0;
      else if (e.key==='End') i=displayed.length-1;
      else i=Math.min(displayed.length-1,Math.max(0,i+(e.key==='ArrowLeft'?-1:1)));
      selected = displayed[i].time;
      showAt();
    });
    observer = new ResizeObserver(draw);
    observer.observe(plot);
    draw();
  }
  function nearest(t) {
    let a=0, b=displayed.length-1;
    while(a<b) {
      const mid = Math.floor((a+b)/2);
      if (displayed[mid].time < t) a=mid+1; else b=mid;
    }
    return a>0 && Math.abs(t-displayed[a-1].time) < Math.abs(displayed[a].time-t) ? a-1 : a;
  }
  function showAt() {
    const marker = $('#chart-marker'), tip = $('#chart-tooltip');
    if (!marker || !tip) return;
    const span = period*60000, start = now-span;
    const hide = selected == null || selected<start || !displayed.length;
    marker.hidden = tip.hidden = hide;
    if (hide) return;
    const p = displayed[nearest(selected)];
    const tolerance = Math.max(GAP, span / $('.chart-wrap').clientWidth);
    const missing = Math.abs(selected-p.time)>tolerance;
    const stamp = missing ? selected : p.time;
    const left = (stamp-start)/span*100;
    marker.style.left=left+'%';
    tip.style.left=left+'%';
    tip.classList.toggle('left-of-marker',left>50);
    tip.textContent=precise.format(stamp)+'\n'+(missing ? 'Нет измерений' :
      '↓ Приём: '+rateText(p.rx)+'\n↑ Передача: '+rateText(p.tx));
  }
  // Retain peaks and troughs within each horizontal pixel, keeping real
  // timestamps. Never span a gap with a line or an area fill.
  function segments(data, start, span, pixels, key) {
    const lines=[];
    let prev, col, bucket, line;
    function flush(){
      if (!bucket) return;
      const points = [bucket.first,bucket.min,bucket.max,bucket.last];
      points.sort((a,b)=>a.time-b.time);
      for (const p of points) if(line.at(-1)!==p)line.push(p);
      bucket=null;
    }
    for (const p of data) {
      const x=Math.floor((p.time-start)*pixels/span);
      const gap=!prev || p.time-prev.time>GAP;
      if(gap||col!==x)flush();
      if(gap){line=[];lines.push(line);}
      if (!bucket)bucket={first:p,min:p,max:p};
      if (p[key]<bucket.min[key])bucket.min=p;
      if (p[key]>bucket.max[key])bucket.max=p;
      bucket.last=p;col=x;prev=p;
    }
    flush();
    return lines;
  }
  function draw() {
    const plot = $('.chart-wrap');
    if (!plot) return;
    const end = now || Date.now(), span = period*60000, start = end-span;
    const width = Math.max(plot.clientWidth,1);
    const divisions = width>=470 && period!==15 ? 6 : width>=275 || period===15 ? 3 : 2;
    const ticks = Array.from({length:divisions+1},(_,i)=>start+span*i/divisions);
    $('#chart-axis').innerHTML=ticks.map((t,i)=>'<time datetime="'+new Date(t).toISOString()+'" title="'+precise.format(t)+'" style="left:'+(100*i/divisions)+'%">'+clock.format(t)+'</time>').join('');
    $('#chart-vertical').setAttribute('d', ticks.map((_,i)=>'M'+(600*i/divisions)+' 0V200').join(' '));
    displayed = history.filter(p=>p.time>=start);
    const latest = displayed.at(-1);
    const live = !failed && latest && end-latest.time<STALE ? latest : null;
    const peak = displayed.reduce((max,p)=>Math.max(max,p.rx,p.tx),0);
    const step = chartStep(peak);
    const ceiling = step * 4;
    $('#chart-scale').innerHTML = [4,3,2,1,0].map(n=>'<span>'+fine.format(n*step)+'</span>').join('');
    const empty = $('#chart-empty');
    empty.hidden = !!displayed.length;
    empty.textContent = failed ? 'История временно недоступна' : 'Собираем первые измерения…';
    $('#chart-note').textContent=failed?'Не удалось обновить историю':latest&&!live?'Нет свежих измерений':(displayed.length && displayed[0].time-start>60000?'Данные с '+clock.format(displayed[0].time):'');
    $('#traffic-rate').textContent=live?rateText(live.rx+live.tx):'—';
    const x=p=>((p.time-start)/span*600).toFixed(3);
    for(const key of ['rx','tx']) {
      const y=p=>200*(1-p[key]/ceiling);
      const lines=segments(displayed,start,span,width,key);
      const paths=lines.map(points=>points.map((p,i)=>(i?'L':'M')+x(p)+' '+y(p).toFixed(2)).join(' ')+(points.length===1?'h0.01':''));
      $('#chart-'+key).setAttribute('d',paths.join(' '));
      if(key==='rx')$('#chart-area').setAttribute('d',lines.map((l,i)=>paths[i]+'L'+x(l.at(-1))+' 200L'+x(l[0])+' 200Z').join(' '));
      $('#rate-'+key).textContent=rateText(live?.[key]);
      const dot=$('#point-'+key);
      dot.hidden=!live;
      if(live){dot.style.left=(100*(live.time-start)/span)+'%';dot.style.top=y(live)/2+'%';}
    }
    showAt();
  }
  window.AWGTraffic={mount,controls,refresh,reset};
})();
