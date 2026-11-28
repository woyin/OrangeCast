window.CWPViews.define(function(view,scope){view.querySelectorAll('form[data-confirm]').forEach(form=>scope.on(form,'submit',event=>{if(!window.confirm(form.dataset.confirm))event.preventDefault();}));});
window.CWPViews.define(function(view,scope){
if(!view.querySelector('[data-view="podcast_detail"]'))return;

  // ---- 单集"处理"：AJAX，不刷新页面 ----
  view.querySelectorAll('.process-one').forEach(function(btn) {
    scope.on(btn,'click', async function() {
      const sid = btn.dataset.sourceId;
      const stype = btn.dataset.sourceType;
      const csrf = btn.dataset.csrf;
      const fd = new FormData();
      fd.append('_csrf', csrf);
      fd.append('source_type', stype);
      fd.append('source_id', sid);
      btn.disabled = true;
      btn.textContent = '入队中…';
      try {
        // handleProcess 返回 redirect，fetch 默认跟随；入队成功后 redirect 到详情页——
        // 但我们不想要跳转，所以用 redirect:'manual' 然后只看是否 ok
        const resp = await scope.fetch('/api/process', { method: 'POST', body: fd, redirect: 'manual' });
        if (resp.status === 0 || resp.status === 303) {
          // 入队成功（303 redirect 被拦截）：更新行 UI
          btn.textContent = '✓ 已入队';
          btn.classList.add('btn-secondary');
          const statusEl = view.querySelector('.status-text[data-source-id="' + sid + '"]');
          if (statusEl) statusEl.textContent = 'queued（等待处理）';
          const checkbox = view.querySelector('.batch-check[value="' + sid + '"]');
          if (checkbox) { checkbox.remove(); }
        } else {
          btn.textContent = '处理';
          btn.disabled = false;
          alert('入队失败');
        }
      } catch(e) {
        if(scope.signal.aborted)return;
        btn.textContent = '处理';
        btn.disabled = false;
        alert('请求失败');
      }
    });
  });

  // ---- 批量工具栏 ----
  const checks = view.querySelectorAll('.batch-check');
  const toolbar = view.querySelector('#' + 'batch-toolbar');
  const countEl = view.querySelector('#' + 'batch-count');
  const selectAllBtn = view.querySelector('#' + 'select-all-btn');
  const clearAllBtn = view.querySelector('#' + 'clear-all-btn');
  const submit = view.querySelector('#' + 'batch-submit');
  if (checks.length === 0) return;

  function update() {
    const n = Array.from(checks).filter(c => c.checked).length;
    if (n > 0) {
      toolbar.style.display = 'flex';
      countEl.textContent = '已选 ' + n + ' 集';
      submit.disabled = false;
    } else {
      toolbar.style.display = 'none';
      submit.disabled = true;
    }
  }
  checks.forEach(c => scope.on(c,'change', update));
  scope.on(selectAllBtn,'click', function() {
    checks.forEach(c => c.checked = true);
    update();
  });
  scope.on(clearAllBtn,'click', function() {
    checks.forEach(c => c.checked = false);
    update();
  });
  update();

});

window.CWPViews.define(function(view,scope){
  if(!view.querySelector('[data-view="progress"]'))return;

  const progress=view.querySelector('#progress-content');
  const status=view.querySelector('#progress-update-status');
  let pending=false;

  function update(next){
    next.querySelectorAll('[data-utc]').forEach(node=>{
      if(window.cwpLocalTime){node.textContent=window.cwpLocalTime(node.dataset.utc);node.title=node.dataset.utc+' UTC';}
    });
    const focused=document.activeElement?.closest('[data-progress-job]');
    const focusedID=focused?.dataset.progressJob;
    const oldSections=progress.querySelectorAll('[data-progress-section]');
    const newSections=next.querySelectorAll('[data-progress-section]');
    oldSections.forEach((section,i)=>{
      const incoming=newSections[i];
      if(section.isEqualNode(incoming))return;
      const jobs=new Map(Array.from(section.querySelectorAll('[data-progress-job]'),row=>[row.dataset.progressJob,row]));
      incoming.querySelectorAll('[data-progress-job]').forEach(row=>{
        const old=jobs.get(row.dataset.progressJob);
        if(old?.isEqualNode(row))row.replaceWith(old);
      });
      section.replaceChildren(...incoming.childNodes);
    });
    if(focusedID&&!progress.contains(document.activeElement)){
      const replacement=Array.from(progress.querySelectorAll('[data-progress-job]')).find(row=>row.dataset.progressJob===focusedID);
      (replacement?.querySelector('a')||view).focus({preventScroll:true});
    }
  }

  async function refresh(){
    if(document.hidden||pending)return;
    pending=true;
    try{
      const response=await scope.fetch('/progress',{headers:{'X-CWP-View':'1'},cache:'no-store'});
      if(response.status===401||response.status===403||response.redirected&&/\/(login|register)$/.test(new URL(response.url).pathname)){
        window.CWPNavigation.expire();return;
      }
      if(!response.ok)throw Error('progress unavailable');
      const html=await response.text();
      if(scope.signal.aborted)return;
      const next=new DOMParser().parseFromString(html,'text/html').querySelector('#progress-content');
      if(!next)throw Error('missing progress');
      update(next);
      status.hidden=true;
    }catch(error){
      if(scope.signal.aborted)return;
      status.textContent='暂时无法刷新。当前显示上次获取的进度。';
      status.hidden=false;
    }finally{pending=false;}
  }
  scope.interval(refresh,5000);
});
