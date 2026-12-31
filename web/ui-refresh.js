// Compare the page we actually loaded with the files served by web. The
// release tag and the VPN protocol version can both stay the same.
(() => {
  'use strict';
  const key='awg-ui-reload';
  const valid=value=>typeof value==='string' && /^[a-f0-9]{64}$/.test(value);
  const header=response=>response.headers?.get('X-AWG-UI-Build');

  function create(ctx) {
    const current=document.querySelector('meta[name="awg-ui-build"]')?.content;
    let target='', installed=false, timer, probing=false, loading=false, notified=false;
    let previous;
    try {
      previous=JSON.parse(sessionStorage.getItem(key));
      sessionStorage.removeItem(key);
    } catch {}
    const recent=previous && Date.now()-previous.at<60000;
    const restore=recent && (!previous.to || previous.to===current) ? previous : null;

    function schedule(delay=250) {
      if (timer || loading || document.hidden || (!target && !installed)) return;
      timer=setTimeout(run,delay);
    }

    function observe(id) {
      if (!valid(current) || !valid(id) || loading) return;
      target=id===current ? '' : id;
      if (!target) notified=false; // rollback while the user was editing
      if (!probing) schedule();
    }

    // Login and regular status requests already carry the build ID.
    // Probe only on resume or to verify a pending change before reloading.
    async function probe() {
      if (probing || loading || document.hidden || !valid(current)) return false;
      probing=true;
      try {
        const response=await fetch('/health',{method:'HEAD',credentials:'omit',
          cache:'no-store',redirect:'error',signal:AbortSignal.timeout(4000)});
        const id=header(response);
        if (!response.ok || !valid(id)) return false;
        observe(id);
        return true;
      } catch {
        return false; // web may still be starting
      } finally { probing=false; }
    }

    function hold() {
      if (ctx.busy()) return true;
      if (!ctx.editing()) return false;
      if (!notified) {
        notified=true;
        ctx.notify();
      }
      return true;
    }

    async function run(confirmed=false) {
      timer=null;
      if (loading || document.hidden || (!target && !installed)) return;
      // Avoid repeated reloads if a proxy serves stale HTML after a switch.
      if (!installed && recent && previous.from===current && previous.to===target &&
          Date.now()-previous.at<60000) return;
      if (hold()) return schedule(600);
      if (!installed && !confirmed && !(await probe())) return schedule(2000);
      if (document.hidden || loading || (!target && !installed)) return;
      if (hold()) return schedule(600);
      loading=true;
      // The URL already holds the section/client. Never copy form values,
      // credentials or session tokens into storage.
      try {
        sessionStorage.setItem(key,JSON.stringify({from:current,to:target,at:Date.now(),
          language:ctx.language(),dnsTab:ctx.dnsTab()}));
      } catch {}
      location.reload();
    }

    async function resume() {
      if (document.hidden) return;
      if (target || installed) return schedule();
      // A fresh probe already confirmed the build. If the form is busy,
      // the deferred attempt will verify it again after editing finishes.
      if (await probe() && !timer) run(true);
    }
    document.addEventListener('visibilitychange',resume);
    if (valid(current)) {
      window.addEventListener('online',()=>{if(ctx.signedIn())resume();});
      window.addEventListener('pageshow',e=>{if(e.persisted)resume();});
    }
    return {
      get pending(){return !!target || installed;},
      get restore(){return restore;},
      observe,
      // Only the confirmed installer can force a reload with unchanged assets.
      installed(){installed=true;schedule(0);}
    };
  }
  window.AWGRefresh={create};
})();
