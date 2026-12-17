/* Rolling traffic history. Server timestamps are epoch milliseconds. */
(() => {
  'use strict';
  const tr = window.AWGI18n?.tr ?? (ru => ru);
  const PERIODS = new Map([
    [15, () => tr('15 мин','15 min')], [60, () => tr('1 ч','1 h')],
    [180, () => tr('3 ч','3 h')], [360, () => tr('6 ч','6 h')],
    [720, () => tr('12 ч','12 h')], [1440, () => tr('24 ч','24 h')],
    [10080, () => tr('7 дней','7 days')], [43200, () => tr('30 дней','30 days')]
  ]);
  const summaries = new Map();
  const numberFormats = new Map();
  const day = {format:time => AWGClock.format(time,{day:'2-digit', month:'2-digit'})};
  const MAX_AGE = 720 * 60000;
  const GAP = 11000;
  const STALE = 18000;
  const $ = sel => document.querySelector(sel);
  const clock = {format:time => AWGClock.format(time,{hour:'2-digit', minute:'2-digit',hourCycle:'h23'})};
  const precise = {format:time => AWGClock.format(time,{day:'2-digit',month:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hourCycle:'h23'})};
  let history = [], now = 0, period = 720, loading = false, failed = false, generation = 0;
  let observer, selected = null, displayed = [], request, plotEnd = 0, stepMs = 6000, client = null;

  function number(value, maximumFractionDigits = 2) {
    const locale = window.AWGI18n?.locale() ?? 'ru-RU';
    const key = `${locale}:${maximumFractionDigits}`;
    if (!numberFormats.has(key)) numberFormats.set(key,new Intl.NumberFormat(locale,{maximumFractionDigits}));
    return numberFormats.get(key).format(value);
  }
  function rateText(value) {
    if (!Number.isFinite(value)) return '—';
    const reading = value > 0 && value < 0.00001 ? '< ' + number(0.00001,5) : number(value,value < 0.1 ? 5 : 2);
    return reading + ' ' + tr('Мбит/с','Mbps');
  }
  function chartStep(peak) {
    if (peak === 0) return 0.25;
    const target = Math.max(0.00001, peak / 4);
    const magnitude = 10 ** Math.floor(Math.log10(target));
    return ([1, 2, 2.5, 3, 4, 5, 6, 8, 10].find(n => n * magnitude >= target) || 10) * magnitude;
  }
  function reset(id = null) {
    generation++;
    observer?.disconnect();
    summaries.clear();
    client = id;
    history = []; displayed = []; now = 0; period = client ? 60 : 720; selected = null; failed = loading = false;
  }
  // Keep the 6-second live readings independent of the selected time scale.
  // Each response belongs to its requested period, even after rapid clicks.
  async function loadSummary(minutes) {
    if (minutes <= 720 || !request) return;
    const cached = summaries.get(minutes);
    if (cached?.busy || (cached && performance.now() - cached.checked < 60000)) return;
    const session = generation;
    const entry = {...cached, busy:true, error:false};
    summaries.set(minutes, entry);
    try {
      const params = new URLSearchParams({minutes});
      if (client) params.set('client', client);
      const data = await request('/traffic?' + params);
      if (session !== generation) return;
      if ((data.client ?? null) !== client) throw Error('traffic scope');
      if (!Number.isFinite(data.now) || !(data.stepMs > 0) || !Array.isArray(data.points)) throw Error('history');
      Object.assign(entry, data);
    } catch { entry.error = true; }
    finally {
      entry.busy = false;
      entry.checked = performance.now();
      if (session === generation && period === minutes) draw();
    }
  }
  async function refresh(api) {
    request = api;
    loadSummary(period);
    if (loading) return;
    loading = true;
    const session = generation;
    try {
      const cursor = history.at(-1)?.time;
      const params = new URLSearchParams();
      if (client) params.set('client', client);
      if (cursor) params.set('since', cursor);
      const r = await api('/traffic' + (params.size ? '?' + params : ''));
      if (session !== generation) return;
      if ((r.client ?? null) !== client) throw Error('traffic scope');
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
    return `<div class="chart-toolbar"><div class="periods" role="group" aria-label="${tr('Интервал графика','Chart time range')}">` +
      Array.from(PERIODS, ([n,label]) => '<button type="button" data-period="'+n+'" aria-pressed="'+(period===n)+'">'+label()+'</button>').join('') +
      '</div><span class="chart-local">'+AWGClock.label()+'</span></div>';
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
      loadSummary(period);
      draw();
    });
    const inspect = e => {
      const box = plot.getBoundingClientRect();
      const f = Math.max(0, Math.min(1, (e.clientX - box.left) / box.width));
      selected = plotEnd - (1 - f) * period * 60000;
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
    const span = period*60000, start = plotEnd-span;
    const hide = selected == null || selected<start || !displayed.length;
    const opening = tip.hidden && !hide;
    marker.hidden = tip.hidden = hide;
    if (hide) return;
    const p = displayed[nearest(selected)];
    const tolerance = Math.max(GAP, stepMs, span / $('.chart-wrap').clientWidth);
    const missing = Math.abs(selected-p.time)>tolerance;
    const stamp = missing ? selected : p.time;
    const left = (stamp-start)/span*100;
    marker.style.left=left+'%';
    tip.style.left=left+'%';
    tip.classList.toggle('left-of-marker',left>50);
    if (opening) window.AWGMotion?.enter(tip,5);
    tip.textContent=precise.format(stamp)+'\n'+(missing ? tr('Нет измерений','No measurements') :
      `${tr('↓ Приём:','↓ Receive:')} ${rateText(p.rx)}\n${tr('↑ Передача:','↑ Send:')} ${rateText(p.tx)}`);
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
      const gap=!prev || (period<=720 ? p.time-prev.time>GAP :
        Math.floor(p.time/stepMs)-Math.floor(prev.time/stepMs)>1);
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
    const summary = summaries.get(period);
    const long = period > 720;
    stepMs = summary?.stepMs || 6000;
    plotEnd = Math.max(now, summary?.now || 0) || AWGClock.now();
    const end = plotEnd, span = period*60000, start = end-span;
    const width = Math.max(plot.clientWidth,1);
    const divisions = width>=470 && period!==15 ? (period===10080 ? 7 : 6) : width>=275 || period===15 ? 3 : 2;
    const ticks = Array.from({length:divisions+1},(_,i)=>start+span*i/divisions);
    const label = t => period>1440 ? day.format(t) : clock.format(t)+(period===1440?'<br>'+day.format(t):'');
    $('#chart-axis').innerHTML=ticks.map((t,i)=>'<time datetime="'+new Date(t).toISOString()+'" title="'+precise.format(t)+'" style="left:'+(100*i/divisions)+'%">'+label(t)+'</time>').join('');
    $('#chart-axis').classList.toggle('two-lines', period===1440);
    const zone = AWGClock.label();
    const minutes = number(stepMs/60000);
    $('.chart-local').textContent=long && summary?.stepMs ? `${tr(`Среднее за ${minutes} мин`,`Average over ${minutes} min`)} · ${zone}` : zone;
    $('#chart-vertical').setAttribute('d', ticks.map((_,i)=>'M'+(600*i/divisions)+' 0V200').join(' '));
    displayed = (long ? summary?.points || [] : history).filter(p=>p.time>=start && p.time<=end);
    const latest = displayed.at(-1);
    const lastSample = history.at(-1);
    const live = !failed && lastSample && end-lastSample.time<STALE ? lastSample : null;
    const peak = displayed.reduce((max,p)=>Math.max(max,p.rx,p.tx),0);
    const step = chartStep(peak);
    const ceiling = step * 4;
    $('#chart-scale').innerHTML = [4,3,2,1,0].map(n=>'<span>'+number(n*step,5)+'</span>').join('');
    const empty = $('#chart-empty');
    empty.hidden = !!displayed.length;
    empty.textContent = summary?.error || failed ? tr('История временно недоступна','Traffic history is temporarily unavailable') :
      summary?.busy || loading ? tr('Загружаем историю…','Loading traffic history…') :
      client ? tr('За этот период измерений пока нет','No measurements in this time range') : tr('Собираем первые измерения…','Collecting the first samples…');
    const first = displayed[0];
    $('#chart-note').textContent=failed || summary?.error ? tr('Не удалось обновить историю','Could not update traffic history') :
      latest&&!live?tr('Нет свежих измерений','No recent measurements'):first && first.time-start>Math.max(60000,stepMs) ?
      tr('Данные с ','Data from ')+(long?day.format(first.time)+' ':'')+clock.format(first.time):'';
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
      dot.hidden=!latest || !live;
      if(!dot.hidden){dot.style.left=(100*(latest.time-start)/span)+'%';dot.style.top=y(latest)/2+'%';}
    }
    showAt();
  }
  window.AWGTraffic={mount,controls,refresh,reset};
})();
