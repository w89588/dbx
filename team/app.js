'use strict';
const el = (id) => document.getElementById(id);
const fields = (form) => Object.fromEntries(new FormData(form));
const labels = {admin:'管理员',editor:'编辑',viewer:'只读'};
let workspaceGeneration = 0;
let workspaceRole = '';
const nativeMessages = {workspace_worker_unavailable:'此账号尚未配置独立 DBX 空间，或独立实例暂不可用。',workspace_busy:'独立实例正在处理请求，请稍后重试。'};
function show(text) { el('status').textContent = text; }
async function api(path, method='GET', body) {
  const response = await fetch('/api/team/'+path, {method, headers:body === undefined ? {} : {'Content-Type':'application/json'}, body:body===undefined ? undefined : JSON.stringify(body)});
  const value=await response.json();
  if (!response.ok) throw Error(value.error || '请求失败');
  return value;
}
function resetWorkspace() {
  ++workspaceGeneration;
  workspaceRole = '';
  el('query').reset();
  el('query').hidden = true;
  el('query-grant').hidden = true;
  el('query-result').replaceChildren();
  el('query-grant-status').replaceChildren();
  for(const select of document.querySelectorAll('#query select, #query-grant select[name="user_id"], #query-grant select[name="connection_id"]')) select.replaceChildren();
  el('native-save').reset();
  el('native-save').hidden = true;
  for (const id of ['native-status','native-files','native-sql','native-history','native-connections']) el(id).replaceChildren();
  el('workspace').elements.draft_sql.value = '';
  el('users').replaceChildren();
  el('admin').hidden=true;
  el('account').hidden=true;
  el('login').hidden=false;
}
async function refresh() {
  resetWorkspace();
  const generation = workspaceGeneration;
  let me;
  try { me=await api('me'); } catch (e) { if (e.message!=='login_required') show(e.message); return; }
  if (generation !== workspaceGeneration) return;
  workspaceRole = me.role;
  el('login').hidden=true;
  el('account').hidden=false;
  el('identity').textContent = me.username + ' · ' + labels[me.role];
  const draft=await api('workspace');
  if (generation !== workspaceGeneration) return;
  el('workspace').elements.draft_sql.value = draft.draft_sql;
  el('workspace').elements.draft_sql.readOnly=me.role==='viewer';
  el('workspace').querySelector('button').disabled=me.role==='viewer';
  if(me.role==='admin') {
    el('admin').hidden=false;
    const users=await api('users');
    if (generation !== workspaceGeneration) return;
    for(const user of users) {
      const li=document.createElement('li');
      li.textContent=user.username+' · '+labels[user.role]+' · '+(user.enabled?'启用':'停用')+' · 空间 ID: '+user.id;
      el('users').append(li);
    }
    const permissions=await api('query/grants');
    if (generation !== workspaceGeneration || permissions.sources.length===0) return;
    const form=el('query-grant');
    for (const user of users) form.elements.user_id.add(new Option(user.username,user.id));
    for (const source of permissions.sources) form.elements.connection_id.add(new Option(source.name,source.id));
    const preview=()=>{el('query-grant-status').textContent=(permissions.grants[form.elements.user_id.value]||[]).includes(form.elements.connection_id.value)?'当前已授权':'当前未授权';};
    form.onchange=preview;
    preview();
    form.hidden=false;
  }
}
el('query-refresh').addEventListener('click', async () => {
  const generation=workspaceGeneration;
  try {
    const sources=await api('query/sources');
    if(generation!==workspaceGeneration) return;
    const form=el('query');
    form.elements.connection_id.replaceChildren();
    for(const source of sources) form.elements.connection_id.add(new Option(source.name,source.id));
    form.hidden=sources.length===0;
    el('query-result').textContent=sources.length?'':'当前账号没有获授权的只读连接。';
  } catch(e) {if(generation===workspaceGeneration) el('query-result').textContent=e.message;}
});
el('query').addEventListener('submit', async (event) => {
  event.preventDefault();
  const generation=workspaceGeneration;
  const form=event.currentTarget;
  const button=form.querySelector('button');
  button.disabled=true;
  el('query-result').textContent='查询中…';
  try {
    const result=await api('query/run','POST',fields(form));
    if(generation!==workspaceGeneration) return;
    el('query-result').textContent=JSON.stringify(result,null,2);
  } catch(e) {
    if(generation===workspaceGeneration) el('query-result').textContent=e.message==='query_rejected'?'查询未执行或数据库拒绝了该语句。':e.message;
  } finally {button.disabled=false;}
});
function nativeError(error, generation) {
  if (generation === workspaceGeneration) el('native-status').textContent = nativeMessages[error.message] || error.message;
}
async function loadNative() {
  const generation = workspaceGeneration;
  el('native-status').textContent = '正在读取独立空间…';
  el('native-sql').replaceChildren();
  try {
    const library = await api('native/saved-sql');
    const history = await api('native/history');
    const connections = await api('native/connections');
    if (generation !== workspaceGeneration) return;
    el('native-files').replaceChildren();
    el('native-history').replaceChildren();
    el('native-connections').replaceChildren();
    for (const connection of connections) {
      const item = document.createElement('li');
      item.textContent = connection.name+' · '+connection.db_type;
      el('native-connections').append(item);
    }
    for (const file of library.files) {
      const item = document.createElement('li');
      const button = document.createElement('button');
      button.textContent = file.name;
      button.addEventListener('click', async () => {
        try {
          const value = await api('native/saved-sql/'+encodeURIComponent(file.id));
          if (generation === workspaceGeneration) el('native-sql').textContent = value?.sql ?? '此 SQL 已不存在。';
        } catch (e) { nativeError(e, generation); }
      });
      item.append(button);
      el('native-files').append(item);
    }
    for (const entry of history) {
      const item = document.createElement('li');
      item.textContent = entry.executed_at+' · '+entry.sql;
      el('native-history').append(item);
    }
    el('native-save').hidden = workspaceRole === 'viewer';
    el('native-status').textContent = '已加载独立空间。';
  } catch (e) { nativeError(e, generation); }
}
el('native-refresh').addEventListener('click', loadNative);
el('native-save').addEventListener('submit', async (event) => {
  event.preventDefault();
  const generation = workspaceGeneration;
  const v = fields(event.currentTarget), time = new Date().toISOString();
  if (!v.name.trim() || !v.sql.trim()) return;
  try {
    await api('native/saved-sql','POST',{id:crypto.randomUUID(), connectionId:'', name:v.name.trim(), database:'', sql:v.sql, createdAt:time, updatedAt:time});
    if (generation !== workspaceGeneration) return;
    el('native-save').reset();
    await loadNative();
  } catch (e) { nativeError(e, generation); }
});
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
bind('query-grant',async(v)=>{v.enabled=v.enabled==='yes';await api('query/grants','PATCH',v);await refresh();});
bind('password',async(v)=>{await api('password','POST',v);await refresh();});
el('logout').addEventListener('click',async()=>{try{await api('logout','POST');await refresh();show('已退出');}catch(e){show(e.message);}});
refresh().catch((e)=>show(e.message));
