import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {runInNewContext} from 'node:vm';

const source = readFileSync(new URL('../web/vendor/select.js',import.meta.url),'utf8');
let Select;
const fx = {
  version:2, esc:String,
  Base:class {
    // DOM nodes expose a read-only namespace prefix.
    get prefix() {return null;}
  },
  define(tag, component) {
    assert.equal(tag,'sakuga-select');
    Select = component;
  }
};
runInNewContext(source,{window:{SakugaFX:fx}});

function choice(options,required=false) {
  const el = new Select();
  const button = () => ({setAttribute(){},removeAttribute(){}});
  el.getAttribute = () => null;
  el.hasAttribute = name => required && name==='required';
  el.querySelectorAll = () => options;
  el.render();
  el._val = el.initial;
  el.opts = options.map(o=>({...button(),dataset:{v:o.value}}));
  el.trig = button();
  el.menu = button();
  el.lbl = {};
  el.$ = () => ({});
  el.internals = {
    setValidity(flags) {el.missing=!!flags.valueMissing;},
    setFormValue(value) {el.sent=value;}
  };
  el.syncUI();
  return el;
}

test('the effective time zone is preselected, while a role must be chosen',()=>{
  const zone=choice([{value:'Europe/Moscow',label:'Europe/Moscow',defaultSelected:true},{value:'UTC',label:'UTC'}]);
  assert.equal(zone.sent,'Europe/Moscow');
  assert.equal(zone.lbl.textContent,'Europe/Moscow');
  zone.value='UTC';
  assert.equal(zone.sent,'UTC');
  zone.formResetCallback();
  assert.equal(zone.sent,'Europe/Moscow');
  const role=choice([{value:'administrator',label:'Администратор'},{value:'moderator',label:'Модератор'}],true);
  assert.equal(role.sent,null);
  assert.ok(role.missing);
  role.value='moderator';
  assert.equal(role.sent,'moderator');
  assert.ok(!role.missing);
});

test('typing and keyboard navigation move focus without changing the saved zone',()=>{
  const zone=choice(['UTC','Asia/Tokyo','Pacific/Wallis'].map((value,i)=>({label:value,value,defaultSelected:!i})));
  zone.open=true;
  let focus=0;
  zone.focusOption=i=>{focus=i;};
  let timeStamp=0;
  const press=key=>zone.key({key,timeStamp:timeStamp+=80,target:zone.opts[focus],preventDefault(){}});
  for (const key of 'tokyo') press(key);
  assert.equal(focus,1);
  press('End');
  assert.equal(focus,2);
  press('Home');
  assert.equal(focus,0);
  assert.equal(zone.sent,'UTC');
});
