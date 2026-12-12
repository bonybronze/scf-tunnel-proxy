(()=>{
 const field=id=>document.getElementById(id);
 let csrf='',loaded=false,dirty=false,saving=false,loading=false,statePath='',baseURL='https://fofa.info';
 function setDirty(value){dirty=value;field('dirtyStatus').textContent=value?'有未保存的修改':''}
 window.addEventListener('beforeunload',e=>{if(dirty){e.preventDefault();e.returnValue=''}});
 field('settingsForm').addEventListener('input',()=>setDirty(true));
 field('settingsForm').addEventListener('change',()=>setDirty(true));
 const pages={
  overview:{button:'showMonitor',view:'monitorView',title:'运行概览',description:'查看本地 SOCKS5 入口、FOFA 抓取与代理池健康。'},
  connections:{button:'showConnections',view:'connectionsView',title:'连接记录',description:'追踪来源与目标，查看连接结果和原始错误。'},
  nodes:{button:'showNodes',view:'nodesView',title:'代理池',description:'查看 FOFA 发现的代理、健康状态与实际连接表现。'},
  settings:{button:'showSettings',view:'settingsView',title:'设置',description:'管理认证、FOFA 抓取、代理池健康与访问规则。'}
 };
 function view(page){
  const current=pages[page];settingsOpen=page==='settings';
  for(const [key,item]of Object.entries(pages)){field(item.button).setAttribute('aria-pressed',String(key===page));field(item.view).hidden=key!==page}
  field('pageTitle').textContent=current.title;field('pageCrumb').textContent=current.title;field('pageDescription').textContent=current.description;
  document.title='cloudproxy · '+current.title;
  field('pause').hidden=settingsOpen;
  if(settingsOpen){field('live').textContent='配置管理';field('live').className='status paused';if(!loaded&&!loading)load()}
  else if(paused){field('live').textContent='已暂停 · 保留当前数据';field('live').className='status paused'}
  else update();
 }
 const sections={Account:'账户与认证',Fofa:'FOFA 抓取',Pool:'代理池与健康',Targets:'目标范围',Logs:'日志与网络'};
 function section(name){for(const key of Object.keys(sections)){field('settings'+key).hidden=key!==name;field('tab'+key).setAttribute('aria-pressed',String(key===name))}}
 for(const key of Object.keys(sections))field('tab'+key).onclick=()=>section(key);
 field('settingsForm').noValidate=true;
 for(const [key,item]of Object.entries(pages))field(item.button).onclick=()=>view(key);
 field('openConnections').onclick=()=>view('connections');
 field('openNodes').onclick=()=>view('nodes');
 for(const [id,name]of [['manageNodes','Fofa'],['openLogs','Logs']])field(id).onclick=()=>{section(name);view('settings')};
 const lines=value=>value.split(/\n/).map(s=>s.trim()).filter(Boolean);
 const text=id=>field(id).value.trim();
 const number=id=>Number(field(id).value);
 async function load(){
  if(loading||saving)return;loading=true;loaded=false;field('saveSettings').disabled=true;field('settingsFields').disabled=true;field('saveStatus').textContent='正在读取配置…';
  try{
   const result=await json('/api/settings');csrf=result.csrf_token;const s=result.settings;
   field('configUser').value=s.user;field('configPassword').value='';
   const pool=s.pool||{};statePath=pool.state_path||'';
   field('configPoolMaxSize').value=pool.max_size;field('configPoolMinHealthy').value=pool.min_healthy;field('configPoolMaxPerProxy').value=pool.max_per_proxy;field('configPoolSelection').value=pool.selection||'weighted';field('configPoolClientRotation').value=pool.client_rotation||'per_client';
   const fofa=s.fofa||{};baseURL=fofa.base_url||'https://fofa.info';
   field('configFofaEnabled').checked=Boolean(fofa.enabled);field('configFofaEmail').value=fofa.email||'';field('configFofaKey').value='';
   field('configFofaQuery').value=fofa.query||'';field('configFofaPageSize').value=fofa.page_size;field('configFofaMaxPages').value=fofa.max_pages;field('configFofaMaxResults').value=fofa.max_results;
   field('configFofaInterval').value=fofa.interval_minutes;field('configFofaMinRefresh').value=fofa.min_refresh_minutes;field('configFofaTimeout').value=fofa.timeout_seconds;field('configFofaMaxAge').value=fofa.max_age_days;
   const health=s.health||{};
   field('configHealthDisabled').checked=Boolean(health.disabled);field('configHealthInterval').value=health.interval_seconds;field('configHealthTimeout').value=health.timeout_seconds;field('configHealthConcurrency').value=health.concurrency;
   field('configHealthFailureThreshold').value=health.failure_threshold;field('configHealthCooldown').value=health.cooldown_seconds;field('configHealthMaxBackoff').value=health.max_backoff_seconds;
   field('configHealthEvictFailures').value=health.evict_after_failures;field('configHealthEvictHours').value=health.evict_after_hours;field('configHealthCanaries').value=(health.canaries||[]).join('\n');
   const logging=s.logging||{enabled:true,max_file_mb:5,backups:2};
   field('configLogEnabled').checked=logging.enabled;field('configLogMB').value=logging.max_file_mb;field('configLogBackups').value=logging.backups;field('configNodeNetwork').value=s.upstream_network||'auto';
   field('configAllow').value=(s.target_allow||[]).join('\n');field('configDeny').value=(s.target_deny||[]).join('\n');field('configPorts').value=(s.target_ports||[]).join(', ');
   field('saveStatus').textContent='配置已加载。密码、管理 Key 和 FOFA Key 不会回显；留空表示保留。';
   if(!result.fofa_api_key_set)field('configFofaKey').placeholder='尚未保存 FOFA Key';
   loaded=true;setDirty(false)
  }catch(e){field('saveStatus').textContent='读取失败：'+e.message}
  finally{loading=false;field('saveSettings').disabled=!loaded;field('settingsFields').disabled=!loaded}
 }
 field('reloadSettings').onclick=()=>{if(!dirty||window.confirm('重新读取会丢弃尚未保存的修改，是否继续？'))load()};
 // The management Key is independent of the login password. The plaintext is
 // only requested on demand so opening the settings page does not expose it.
 const tokenInput=field('managementToken');
 async function loadManagementToken(){
  try{const result=await json('/api/management-token');tokenInput.value=result.management_token||'';tokenInput.type='text';field('copyManagementToken').disabled=!result.management_token;field('managementTokenStatus').textContent=result.management_token_set?'已加载当前 Key。请像密码一样保管。':'尚未生成 Key；点击“生成 / 重设”创建一个。'}catch(e){field('managementTokenStatus').textContent='读取 Key 失败：'+e.message}
 }
 field('showManagementToken').onclick=()=>{if(loading)return;loadManagementToken()};
 field('copyManagementToken').onclick=async()=>{if(!tokenInput.value){field('managementTokenStatus').textContent='请先查看 Key，再复制。';return}try{await navigator.clipboard.writeText(tokenInput.value);field('managementTokenStatus').textContent='已复制到剪贴板。'}catch(e){tokenInput.type='text';tokenInput.select();let copied=false;try{copied=document.execCommand('copy')}catch{}field('managementTokenStatus').textContent=copied?'已复制到剪贴板。':'无法自动复制，请手动复制已选中的文本。'}};
 field('resetManagementToken').onclick=async()=>{if(!csrf){field('managementTokenStatus').textContent='请先等待配置加载完成。';return}if(!window.confirm('重设后旧 Key 立即失效，所有使用旧 Key 的调用会被拒绝。是否继续？'))return;field('resetManagementToken').disabled=true;try{const response=await fetch(new URL('/api/management-token/reset',location.origin),{method:'POST',headers:{'X-CSRF-Token':csrf},credentials:'same-origin'});if(!response.ok)throw Error(await response.text());const result=await response.json();tokenInput.value=result.management_token;tokenInput.type='text';field('copyManagementToken').disabled=false;field('managementTokenStatus').textContent='已生成新 Key，旧 Key 已失效。'}catch(e){field('managementTokenStatus').textContent='重设失败：'+e.message}finally{field('resetManagementToken').disabled=false}};
 field('settingsForm').onsubmit=async event=>{
  event.preventDefault();if(!loaded||saving)return;
  const invalid=field('settingsForm').querySelector('input:invalid, select:invalid, textarea:invalid');
  if(invalid){const group=invalid.closest('.settings-section');if(group)section(group.id.replace('settings',''));invalid.reportValidity();return}
  saving=true;const button=field('saveSettings');button.disabled=true;field('settingsFields').disabled=true;field('saveStatus').textContent='正在保存…';
  try{
   const ports=field('configPorts').value.trim();
   const payload={
    user:text('configUser'),password:field('configPassword').value,
    logging:{enabled:field('configLogEnabled').checked,max_file_mb:number('configLogMB'),backups:number('configLogBackups')},
    upstream_network:field('configNodeNetwork').value,
    target_allow:lines(field('configAllow').value),target_deny:lines(field('configDeny').value),
    target_ports:ports?ports.split(/[,，\s]+/).map(Number):[],
    pool:{state_path:statePath,max_size:number('configPoolMaxSize'),min_healthy:number('configPoolMinHealthy'),max_per_proxy:number('configPoolMaxPerProxy'),selection:field('configPoolSelection').value,client_rotation:field('configPoolClientRotation').value},
    fofa:{enabled:field('configFofaEnabled').checked,base_url:baseURL,email:text('configFofaEmail'),api_key:field('configFofaKey').value,query:field('configFofaQuery').value.trim(),page_size:number('configFofaPageSize'),max_pages:number('configFofaMaxPages'),max_results:number('configFofaMaxResults'),interval_minutes:number('configFofaInterval'),min_refresh_minutes:number('configFofaMinRefresh'),timeout_seconds:number('configFofaTimeout'),max_age_days:number('configFofaMaxAge')},
    health:{disabled:field('configHealthDisabled').checked,interval_seconds:number('configHealthInterval'),timeout_seconds:number('configHealthTimeout'),concurrency:number('configHealthConcurrency'),canaries:lines(field('configHealthCanaries').value),failure_threshold:number('configHealthFailureThreshold'),cooldown_seconds:number('configHealthCooldown'),max_backoff_seconds:number('configHealthMaxBackoff'),evict_after_failures:number('configHealthEvictFailures'),evict_after_hours:number('configHealthEvictHours')}
   };
   const response=await fetch(new URL('/api/settings',location.origin),{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},credentials:'same-origin',body:JSON.stringify(payload)});
   if(!response.ok)throw Error(await response.text());const result=await response.json();field('configPassword').value='';field('configFofaKey').value='';
   setDirty(false);field('saveStatus').textContent=result.reauthenticate?'已保存。账号已变化，请刷新页面，用新账号密码重新登录。':'已保存并即时生效。已有连接保持原状态，新连接使用新配置。';if(result.reauthenticate){paused=true;loaded=false}
  }catch(e){field('saveStatus').textContent='保存失败：'+e.message}finally{saving=false;button.disabled=!loaded;field('settingsFields').disabled=!loaded}
 };
})();
