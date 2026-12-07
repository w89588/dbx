'use strict';
const el = (id) => document.getElementById(id);
const fields = (form) => Object.fromEntries(new FormData(form));
const labels = {admin:'管理员',editor:'编辑',viewer:'只读'};
function show(text) { el('status').textContent = text; }
async function api(path, method='GET', body) {
  const response = await fetch('/api/team/'+path, {method, headers:body === undefined ? {} : {'Content-Type':'application/json'}, body:body===undefined ? undefined : JSON.stringify(body)});
  const value=await response.json();
  if (!response.ok) throw Error(value.error || '请求失败');
  return value;
}
function resetWorkspace() {
  el('workspace').elements.draft_sql.value = '';
  el('users').replaceChildren();
  el('admin').hidden=true;
  el('account').hidden=true;
  el('login').hidden=false;
}
async function refresh() {
  resetWorkspace();
  let me;
  try { me=await api('me'); } catch (e) { if (e.message!=='login_required') show(e.message); return; }
  el('login').hidden=true;
  el('account').hidden=false;
  el('identity').textContent = me.username + ' · ' + labels[me.role];
  const draft=await api('workspace');
  el('workspace').elements.draft_sql.value = draft.draft_sql;
  el('workspace').elements.draft_sql.readOnly=me.role==='viewer';
  el('workspace').querySelector('button').disabled=me.role==='viewer';
  if(me.role==='admin') {
    el('admin').hidden=false;
    const users=await api('users');
    for(const user of users) {
      const li=document.createElement('li');
      li.textContent=user.username+' · '+labels[user.role]+' · '+(user.enabled?'启用':'停用');
      el('users').append(li);
    }
  }
}
function bind(id, handler) {
  el(id).addEventListener('submit',async (e) => {
    e.preventDefault();
    const form=e.currentTarget, v=fields(form);
    for(const box of form.querySelectorAll('input[type=password]')) box.value='';
    try { await handler(v); show('已完成'); } catch(e) { show(e.message); }
  });
}
bind('login',async (v)=>{await api('login','POST',v);await refresh();});
bind('workspace',async(v)=>{await api('workspace','PUT',v);});
bind('create',async(v)=>{await api('users','POST',v);await refresh();});
bind('update',async(v)=>{v.enabled=v.enabled===''?undefined:v.enabled==='yes';await api('users','PATCH',v);await refresh();});
bind('password',async(v)=>{await api('password','POST',v);await refresh();});
el('logout').addEventListener('click',async()=>{try{await api('logout','POST');await refresh();show('已退出');}catch(e){show(e.message);}});
refresh().catch((e)=>show(e.message));
