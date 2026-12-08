'use strict';
const el = (id) => document.getElementById(id);
const fields = (form) => Object.fromEntries(new FormData(form));
const labels = {admin:'管理员',editor:'编辑',viewer:'只读'};
let workspaceGeneration = 0;
let workspaceRole = '';
let disposeWorkbench;
let workspaceContext = '';
let authBusy = false;
const sessionEvent = 'dbx-team-session-change-v1';
const sessionChannel = typeof BroadcastChannel === 'function' ? new BroadcastChannel(sessionEvent) : null;
const obsolete = Symbol('obsolete workspace');
function signalSessionChange() {
  if (sessionChannel) sessionChannel.postMessage(null);
  else {
    try { localStorage.setItem(sessionEvent, String(Date.now())); } catch { /* focus revalidates */ }
  }
}
function recoverWorkspace() { refresh().catch(error => { if (error !== obsolete) show(error.message); }); }

const nativeMessages = {workspace_worker_unavailable:'此账号尚未配置独立 DBX 空间，或独立实例暂不可用。',workspace_busy:'独立实例正在处理请求，请稍后重试。'};
function show(text) { el('status').textContent = text; }
async function api(path, method='GET', body, options={}) {
  const generation = workspaceGeneration;
  const unscoped = path === 'login' || path === 'me';
  const context = unscoped ? '' : workspaceContext;
  if (!unscoped && !context) throw obsolete;
  const headers = {...options.headers, ...(body === undefined ? {} : {'Content-Type':'application/json'})};
  if (context) headers['X-DBX-Team-Context'] = context;
  const response = await fetch('/api/team/'+path, {method, headers, cache:'no-store', body:body===undefined ? undefined : JSON.stringify(body)});
  const value = await response.json();
  if (generation !== workspaceGeneration) throw obsolete;
  if (!response.ok) {
    if (context && (response.status === 401 || value.error === 'workspace_session_changed')) {
      recoverWorkspace();
      throw obsolete;
    }
    throw Error(value.error || '请求失败');
  }
  return options.withVersion ? [value, response.headers.get('ETag')] : value;
}
function resetWorkspace() {
  ++workspaceGeneration;
  disposeWorkbench?.();
  disposeWorkbench = undefined;
  workspaceRole = '';
  workspaceContext = '';
  el('identity').replaceChildren();
  el('status').replaceChildren();
  el('query').querySelector('button').disabled = false;
  for (const id of ['login', 'password', 'create', 'update', 'workspace', 'query-grant']) el(id).reset();
  el('query-grant').onchange = null;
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
function mountWorkbench(generation) {
  const workbench = window.DBXTeamWorkbench;
  if (typeof workbench?.mount !== 'function') return;
  // The Vue view receives narrowly scoped read functions, not an API client.
  // Never read a new browser account with a previously mounted view.
  const read = async (path, options) => {
    if (generation !== workspaceGeneration) throw obsolete;
    try { return await api('native/' + path, 'GET', undefined, options); }
    catch (error) {
      if (error === obsolete) throw error;
      throw Error(nativeMessages[error.message] || '无法读取工作空间，请刷新重试。');
    }
  };
  const query = async (path, method, body) => {
    if (generation !== workspaceGeneration) throw obsolete;
    try { return await api(path, method, body); }
    catch (error) {
      if (error === obsolete) throw error;
      const messages = {
        connection_not_granted: '此数据源未授权或授权已收回。',
        query_rejected: '数据库拒绝了该查询，或者查询不符合只读限制。',
        query_busy: '当前查询较忙，请稍后重试。',
        invalid_input: '请检查数据源和 SQL 长度。',
      };
      const safe = Error(Object.hasOwn(messages, error.message) ? messages[error.message] : '无法完成查询。');
      safe.name = error.message;
      throw safe;
    }
  };
  const filePath = id => {
    if (!/^[A-Za-z0-9_-]{1,128}$/.test(id) || id === 'folders') throw Error('invalid_input');
    return 'native/saved-sql/' + id;
  };
  const changeFile = async (path, method, body, version) => {
    if (generation !== workspaceGeneration) throw obsolete;
    const headers = version ? {'If-Match':version} : {'If-None-Match':'*'};
    try { await api(path, method, body, {headers}); }
    catch (error) {
      if (error === obsolete) throw error;
      if (error.message === 'saved_sql_library_full') throw Error('已达到私有 SQL 收藏的容量上限，请删除不再使用的文件后重试。');
      throw Error(error.message === 'saved_sql_changed'
        ? '文件已变更，请重新打开后再修改。'
        : '无法保存或删除文件，请刷新后确认。');
    }
  };
  disposeWorkbench = workbench.mount(el('team-read-workbench'), {
    connections: () => read('connections'),
    library: () => read('saved-sql'),
    history: () => read('history'),
    file: async id => {
      const path = filePath(id);
      const [record, version] = await read(path.slice('native/'.length), {withVersion:true});
      if (!record) return null;
      return {record, version: version ?? ''};
    },
  }, {
    sources: () => query('query/sources', 'GET'),
    run: (id, sql) => query('query/run', 'POST', {connection_id: id, sql}),
  }, workspaceRole === 'viewer' ? undefined : {
    save: (file, version) => changeFile('native/saved-sql', 'POST', file, version),
    remove: (id, version) => version
      ? changeFile(filePath(id), 'DELETE', undefined, version)
      : Promise.reject(Error('invalid_input')),
  });
  el('team-native-legacy').hidden = true;
  el('team-query-legacy').hidden = true;
}
async function refresh() {
  resetWorkspace();
  const generation = workspaceGeneration;
  let me;
  try { me=await api('me'); } catch (e) { if (generation === workspaceGeneration && e !== obsolete && e.message !== 'login_required') show(e.message); return; }
  if (generation !== workspaceGeneration) return;
  if (typeof me.workspace_context !== 'string' || !/^[a-f0-9]{64}$/.test(me.workspace_context)) return;
  workspaceContext = me.workspace_context;
  workspaceRole = me.role;
  el('login').hidden=true;
  el('identity').textContent = me.username + ' · ' + labels[me.role];
  const draft=await api('workspace');
  if (generation !== workspaceGeneration) return;
  el('workspace').elements.draft_sql.value = draft.draft_sql;
  el('account').hidden=false;
  mountWorkbench(generation);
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
  } finally {if (generation===workspaceGeneration) button.disabled=false;}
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
    let unavailable = false;
    const optional = async path => {
      if (generation !== workspaceGeneration) throw obsolete;
      try { return await api('native/' + path); }
      catch (error) {
        if (error === obsolete) throw error;
        unavailable = true;
        return [];
      }
    };
    const history = await optional('history');
    const connections = await optional('connections');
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
    el('native-status').textContent = unavailable ? '已加载私有 SQL；原版 DBX 连接或历史暂不可用。' : '已加载独立空间。';
  } catch (e) { nativeError(e, generation); }
}
el('native-refresh').addEventListener('click', loadNative);
el('native-save').addEventListener('submit', async (event) => {
  event.preventDefault();
  const generation = workspaceGeneration;
  const v = fields(event.currentTarget), time = new Date().toISOString();
  if (!v.name.trim() || !v.sql.trim()) return;
  try {
    await api('native/saved-sql','POST',{id:crypto.randomUUID(), connectionId:'', name:v.name.trim(), database:'', sql:v.sql, createdAt:time, updatedAt:time}, {headers:{'If-None-Match':'*'}});
    if (generation !== workspaceGeneration) return;
    el('native-save').reset();
    await loadNative();
  } catch (e) { nativeError(e, generation); }
});
function bind(id, handler, {reload=false, auth=false}={}) {
  el(id).addEventListener('submit',async (e) => {
    e.preventDefault();
    if (authBusy) return;
    const generation = workspaceGeneration;
    const form=e.currentTarget, v=fields(form);
    for(const box of form.querySelectorAll('input[type=password]')) box.value='';
    if (auth) authBusy = true;
    try {
      await handler(v);
      if (generation !== workspaceGeneration) return;
      if (auth) signalSessionChange();
      if (reload) await refresh();
      else show("已保存");
    } catch(e) {
      if (generation === workspaceGeneration && e !== obsolete) show(e.message);
    } finally {
      if (auth) {
        authBusy = false;
        if (reconcilePending) { reconcilePending = false; recoverWorkspace(); }
      }
    }
  });
}
bind('login',(v)=>api('login','POST',v),{reload:true,auth:true});
bind('workspace',(v)=>api('workspace','PUT',v));
bind('create',(v)=>api('users','POST',v),{reload:true});
bind('update',(v)=>{v.enabled=v.enabled===''?undefined:v.enabled==='yes';return api('users','PATCH',v);},{reload:true});
bind('query-grant',(v)=>{v.enabled=v.enabled==='yes';return api('query/grants','PATCH',v);},{reload:true});
bind('password',(v)=>api('password','POST',v),{reload:true,auth:true});
let reconcilePending = false;
function sessionChanged() {
  if (authBusy) {
    // Allow a pending Set-Cookie response to settle, but hide workspace data now.
    reconcilePending = true;
    el('account').hidden = true;
  } else recoverWorkspace();
}
el('logout').addEventListener('click',async()=>{
  if (authBusy) return;
  authBusy = true;
  el('account').hidden = true;
  try {
    await api('logout','POST');
    signalSessionChange();
    await refresh();
  } catch(e) {
    if (e !== obsolete) show(e.message);
    // A lost response does not tell us which cookie the browser now has.
    reconcilePending = true;
  } finally {
    authBusy = false;
    if (reconcilePending) { reconcilePending = false; recoverWorkspace(); }
  }
});
if (sessionChannel) sessionChannel.onmessage = sessionChanged;
else window.addEventListener('storage', e => { if (e.key === sessionEvent) sessionChanged(); });
window.addEventListener('pagehide', resetWorkspace);
window.addEventListener('pageshow', e => { if (e.persisted) sessionChanged(); });
async function verifyFocusedSession() {
  if (authBusy || !workspaceContext) return;
  const generation = workspaceGeneration, context = workspaceContext;
  try {
    const me = await api('me');
    if (generation === workspaceGeneration && me.workspace_context !== context) sessionChanged();
  } catch(e) {
    if (generation === workspaceGeneration && e !== obsolete) sessionChanged();
  }
}
window.addEventListener('focus', verifyFocusedSession);
recoverWorkspace();
