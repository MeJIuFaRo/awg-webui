import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {setImmediate as settle} from 'node:timers/promises';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/events.js',import.meta.url),'utf8');

// Model just the journal's scroll geometry and newest-first HTTP pages. A
// disappearing history button changes the scroll height independently of rows.
function journal(total) {
  const document = new EventTarget(), window = {}, controller = new AbortController();
  const state = {total, selection:false, calls:[]};
  document.getSelection = () => ({isCollapsed:!state.selection, containsNode:() => state.selection});
  const controls = new Map(), rows = [];
  function control(id) {
    if (!controls.has(id)) controls.set(id, Object.assign(new EventTarget(),{
      checked:true, parentElement:{hidden:true}, label:{}, setAttribute(){}, removeAttribute(){},
      querySelector() { return this.label; }
    }));
    return controls.get(id);
  }
  const root = {querySelector:s => control(s.slice('#event-'.length))};
  const view = {querySelector:() => root};
  const list = control('list'), feed = control('feed'), more = control('more');
  const height = () => more.parentElement.hidden ? 0 : 64;
  const rowHeight = 38;
  let scroll = 0;
  Object.defineProperties(feed, {
    clientHeight:{value:300},
    scrollHeight:{get:() => Math.max(300,height() + rows.length * rowHeight)},
    scrollTop:{get:() => scroll, set:n => { scroll = Math.max(0,Math.min(n,feed.scrollHeight - 300)); }}
  });
  Object.defineProperties(list, {
    childElementCount:{get:() => rows.length},
    firstElementChild:{get:() => rows[0]}, lastElementChild:{get:() => rows.at(-1)},
    innerHTML:{set:html => { rows.length = 0; list.insertAdjacentHTML('beforeend',html); }}
  });
  list.insertAdjacentHTML = (where,html) => {
    const items = [...html.matchAll(/<li data-id="(\d+)"/g)].map(([,id]) => ({
      dataset:{id}, querySelector:() => ({textContent:id}), remove() { rows.splice(rows.indexOf(this),1); }
    }));
    if (where === 'afterbegin') rows.unshift(...items);
    else rows.push(...items);
  };
  runInNewContext(source,{
    window,document,URLSearchParams,AbortSignal,AbortController,
    AWGFields:{bind(){}},AWGClock:{label:() => 'UTC',format:String},
    setTimeout(fn) {state.timer = fn; return fn;},
    clearTimeout(fn) {if (state.timer === fn) state.timer = null;}
  });
  window.AWGEvents.render({
    view, head:() => '', icon:() => '', esc:String, signal:controller.signal,
    async api(path,method) {
      state.calls.push({path,method});
      const query = new URL(path,'https://panel.test').searchParams;
      const end = query.has('before') ? Number(query.get('before')) - 1 : state.total;
      const count = Math.min(end,Number(query.get('limit')));
      const events = Array.from({length:count},(_,i) => ({
        id:end-i,time:end-i,service:'web',level:'INFO',message:'entry'
      }));
      return {events,more:end>count};
    }
  });
  return Object.assign(state,{
    view,more,feed,ids:() => rows.map(row => Number(row.dataset.id)),
    y:id => height() + rows.findIndex(row => row.dataset.id === String(id))*rowHeight - scroll,
    atBottom:() => scroll === feed.scrollHeight - feed.clientHeight,
    scroll(top) { feed.scrollTop = top; feed.dispatchEvent(new Event('scroll')); },
    async click(id) { control(id).dispatchEvent(new Event('click')); await settle(); },
    close() { controller.abort(); }
  });
}

const range = (start,end) => Array.from({length:end-start+1},(_,i) => start+i);

test('older pages prepend in chronological order without moving visible rows',async () => {
  const log = journal(246);
  await settle();
  assert.ok(log.view.innerHTML.indexOf('id="event-more"') < log.view.innerHTML.indexOf('id="event-list"'));
  assert.deepEqual(log.ids(),range(147,246));
  assert.ok(log.atBottom());
  for (const [first,expected] of [[147,47],[47,1]]) {
    log.scroll(0);
    assert.ok(!log.timer);
    const y = log.y(first);
    await log.click('more');
    assert.deepEqual(log.calls.at(-1),{method:'GET',path:'/events?before=' + first + '&limit=100'});
    assert.deepEqual(log.ids(),range(expected,246));
    assert.equal(log.y(first),y);
  }
  assert.ok(log.more.parentElement.hidden);
  log.total += 5;
  await log.click('refresh');
  assert.deepEqual(log.ids(),range(1,251));
  assert.ok(log.atBottom());
  log.close();
  assert.ok(!log.timer);
});

test('polling follows the bottom but respects scrolling and copying during a request',async () => {
  const log = journal(150);
  await settle();
  log.total = 155;
  log.timer();
  log.scroll(80);
  await settle();
  assert.equal(log.feed.scrollTop,80);
  assert.deepEqual(log.ids(),range(51,150));
  log.scroll(log.feed.scrollHeight);
  log.selection = true;
  const requests = log.calls.length;
  log.timer();
  assert.equal(log.calls.length,requests);
  log.selection = false;
  log.timer();
  await settle();
  assert.deepEqual(log.ids(),range(51,155));
  assert.ok(log.atBottom());
  // No overlap after a long pause. A new complete page avoids a hole.
  log.total = 301;
  log.timer();
  await settle();
  assert.deepEqual(log.ids(),range(202,301));
  assert.ok(log.atBottom());
  log.close();
});
