'use strict';
const $=id=>document.getElementById(id);let data=[],paused=false,settingsOpen=false,busy=false,serverNow=Date.now(),selected=null,csrf='',poolRows=[],poolSummary=null,fofaStatus=null,poolBusy=false,poolPage=1,poolPageSize=50,poolTotalPages=1,poolMaxPerProxy=4;
const categories={local_policy:'本地拒绝',authentication:'认证未完成',client_disconnect:'客户端断开',local_limit:'退避 / 限制',target_connect:'目标不可达',upstream:'上游代理错误',connection_limit:'连接保护',shutdown:'服务更新'};const localCategories=['local_policy','local_limit','connection_limit','shutdown'];const clientCategories=['client_disconnect','authentication'];const isFailure=r=>r.state==='failed'&&!localCategories.includes(r.error_category)&&!clientCategories.includes(r.error_category);const rowLabel=r=>r.error_category?categories[r.error_category]||'连接错误':labels[r.state];
const labels={negotiating:'握手 / 认证',queued:'等待连接',connecting:'正在连接',connected:'已连接',closed:'已结束',failed:'失败'};
function responseSummary(r){
  if(r.error)return {text:r.error,tone:'error'};
  if(r.state==='failed')return {text:'连接失败 · 未记录原始错误',tone:'error'};
  const retried=(r.attempts||[]).some(a=>a.error);
  const retryNote=retried?' · 曾重试，详情含原始错误':'';
  if(r.connected||r.state==='connected')return {text:(r.ended||r.state==='closed'?'TCP 连接成功 · 已正常结束':'TCP 连接成功 · 传输中')+retryNote,tone:'success'};
  if(r.ended||r.state==='closed')return {text:'已结束 · 未建立目标连接',tone:''};
  const pending={negotiating:'等待握手 / 认证',queued:'等待连接槽位',connecting:'正在连接目标'};
  return {text:(pending[r.state]||'等待连接结果')+retryNote,tone:''};
}
const bytes=n=>n<1024?n+' B':n<1048576?(n/1024).toFixed(1)+' KB':(n/1048576).toFixed(2)+' MB';
const duration=r=>{let n=Math.max(0,Math.floor(((r.ended?Date.parse(r.ended):serverNow)-Date.parse(r.started))/1000));return Math.floor(n/60)+':'+String(n%60).padStart(2,'0')};
const time=s=>s&&!String(s).startsWith('0001-')?new Date(s).toLocaleString():'—';
function cell(row,text,cls){const c=document.createElement('td');c.textContent=text;if(cls)c.className=cls;row.append(c);return c}
function details(r){selected=r.id;$('detailTitle').textContent='连接 #'+r.id;const result=responseSummary(r);$('detailResult').textContent=result.text;$('detailResult').className='detail-result '+result.tone;let parts=['编号：'+r.id,'来源：'+r.source,'目标：'+(r.target||'尚未提供'),'协议：'+r.protocol,'状态：'+rowLabel(r),'错误 / 响应：'+result.text,'开始：'+time(r.started),'TCP 建连：'+time(r.connected),'首连耗时：'+(r.connected?(r.connect_ms||0)+' ms':'—'),'结束：'+time(r.ended),'上传 / 下载：'+bytes(r.uploaded)+' / '+bytes(r.downloaded),'上游：'+(r.region||'尚未选择'),'辅助诊断：'+(r.diagnosis||'无额外诊断'),'','上游尝试（仅在客户端收到成功响应前重试）：'];for(const a of r.attempts||[])parts.push(time(a.started)+' · '+a.region+' · '+(a.succeeded?'成功':a.error?'失败':'进行中')+' · '+(a.duration_ms||0)+' ms'+(a.error?' · '+a.error:''));$('detailText').textContent=parts.join('\n')}
function render(){const term=$('search').value.toLowerCase(),state=$('state').value,proto=$('protocol').value;const filtered=data.filter(r=>(state==='targets'?Boolean(r.target):(state==='all'||(state==='active'?!r.ended:state==='failed'?isFailure(r):state==='rejected'?localCategories.includes(r.error_category):state==='client'?clientCategories.includes(r.error_category):state==='connected'?Boolean(r.connected):r.state===state)))&&(proto==='all'||r.protocol===proto)&&[r.source,r.target,r.error,r.diagnosis,r.region,...(r.attempts||[]).flatMap(a=>[a.region,a.error])].join(' ').toLowerCase().includes(term));const fragment=document.createDocumentFragment();for(const r of filtered.slice(0,200)){const tr=document.createElement('tr');tr.tabIndex=0;tr.setAttribute('aria-label','连接 '+r.id+' 详情');const first=cell(tr,'');const b=document.createElement('span');b.className='badge '+r.state;b.textContent=rowLabel(r)+' #'+r.id;first.append(b);cell(tr,r.source,'mono');cell(tr,r.target||'尚未提供','mono');cell(tr,r.protocol+' / '+(r.region||'—'));cell(tr,duration(r)+(r.connected?' · 首连 '+(r.connect_ms||0)+' ms':''),'mono');cell(tr,bytes(r.uploaded)+' / '+bytes(r.downloaded),'mono');const response=responseSummary(r);const reason=cell(tr,response.text,'reason '+response.tone);reason.title=reason.textContent;const open=()=>{details(r);$('detail').showModal()};tr.onclick=open;tr.onkeydown=e=>{if(e.key==='Enter')open()};fragment.append(tr)}$('rows').replaceChildren(fragment);$('empty').hidden=filtered.length>0;$('empty').textContent=data.length?'没有符合筛选条件的连接':'暂无连接。让客户端通过 SOCKS5 入口发起一次访问后，记录会显示在这里。';$('count').textContent='匹配 '+filtered.length+' 条 · 展示前 200 条 · 活跃优先';if($('detail').open){const r=data.find(x=>x.id===selected);if(r)details(r)}}
function renderRecent(){
 const items=[...data].filter(r=>r.target).sort((a,b)=>Date.parse(b.started)-Date.parse(a.started)||b.id-a.id).slice(0,6);
 const list=$('recentActivity');list.replaceChildren();
 if(!items.length){const empty=document.createElement('div');empty.className='empty';empty.textContent='暂无活动。通过代理访问后，连接会显示在这里。';list.append(empty);return}
 for(const r of items){
  const result=responseSummary(r);const item=document.createElement('button');item.type='button';item.className='activity-item';item.setAttribute('aria-label','查看连接 '+r.id+'：'+(r.target||'尚未提供目标'));
  const dot=document.createElement('span');dot.className='activity-dot '+result.tone;dot.setAttribute('aria-hidden','true');
  const copy=document.createElement('span');copy.className='activity-copy';
  const target=document.createElement('span');target.className='activity-target mono';target.textContent=r.target||'尚未提供目标';
  const meta=document.createElement('span');meta.className='activity-meta';meta.textContent=r.protocol+' · '+(r.region||'未选择上游')+' · '+result.text;meta.title=meta.textContent;
  const stamp=document.createElement('span');stamp.className='activity-time';stamp.textContent=new Date(r.started).toLocaleTimeString([], {hour:'2-digit',minute:'2-digit'});
  copy.append(target,meta);item.append(dot,copy,stamp);item.onclick=()=>{details(r);$('detail').showModal()};list.append(item);
 }
}
const proxyStatus={healthy:'已验证可用',degraded:'近期失败 · 可重试',unhealthy:'故障退避',unknown:'等待验证',disabled:'已停用'};
function proxyRow(p,index){
 const row=document.createElement('tr');row.className='proxy-row '+p.status+(p.disabled?' disabled':'')+(p.selectable?' selectable':'');
 cell(row,String((poolPage-1)*poolPageSize+index+1),'mono');
 const address=cell(row,p.id,'mono proxy-address');address.title=p.id;
 const statusCell=cell(row,'');const status=document.createElement('span');status.className='pool-status '+p.status+(p.disabled?' disabled':'')+(p.selectable?' selectable':'');const baseStatus=proxyStatus[p.status]||p.status;status.textContent=(p.disabled?'已停用 · ':'')+baseStatus+(p.selectable?' · 当前可选':p.selection_block_reason?' · '+p.selection_block_reason:'')+(p.checking?' · 检查中':'');status.title=status.textContent;statusCell.append(status);
 cell(row,p.country||'—');cell(row,p.source||'—');cell(row,'探测 '+(p.latency_ms?p.latency_ms+' ms':'—')+' · 首连 '+(p.client_latency_ms?p.client_latency_ms+' ms':'—'),'mono');cell(row,(p.active||0)+' / '+poolMaxPerProxy,'mono');
 cell(row,'探测 '+(p.successes||0)+' / '+(p.failures||0)+' / '+(p.consecutive_failures||0)+' · 客户端 '+(p.client_successes||0)+' / '+(p.client_failures||0)+' · 目标失败 '+(p.client_target_failures||0),'mono');
 cell(row,time(p.added_at),'mono');cell(row,'FOFA '+time(p.source_updated_at)+' · 发现 '+time(p.last_seen_at),'mono');cell(row,time(p.last_checked),'mono');cell(row,'探测 '+time(p.last_success)+' · 客户端 '+time(p.last_client_success),'mono');cell(row,'记录 '+time(p.last_failure)+' · 客户端 '+time(p.last_client_failure),'mono');cell(row,time(p.next_check),'mono');cell(row,time(p.blocked_until),'mono');
 cell(row,p.last_error_category||'—');
 const error=cell(row,p.last_error||'—','pool-error');error.title=p.last_error||'';
 const actions=cell(row,'','pool-actions');
 const toggle=document.createElement('button');toggle.type='button';toggle.className='text-button';toggle.textContent=p.disabled?'启用':'停用';toggle.onclick=()=>poolAction(p.id,p.disabled?'enable':'disable');
 const check=document.createElement('button');check.type='button';check.className='text-button';check.textContent='检查';check.onclick=()=>poolAction(p.id,'check');
 const remove=document.createElement('button');remove.type='button';remove.className='text-button';remove.textContent='删除';remove.onclick=()=>{if(window.confirm('从池中删除 '+p.id+'？已有连接不受影响。'))poolAction(p.id,'delete')};
 actions.append(toggle,check,remove);return row;
}
function renderPoolPagination(rows,totalRows){
 const total=Math.max(0,totalRows||0);poolTotalPages=Math.max(1,Math.ceil(total/poolPageSize));
 const start=total?(poolPage-1)*poolPageSize+1:0;const end=rows.length?start+rows.length-1:0;
 $('poolRange').textContent=total?(rows.length?'显示 '+start+'–'+end+' 条 · 共 '+total+' 条':'正在读取当前页 · 共 '+total+' 条'):'共 0 条';
 $('poolPageInput').value=poolPage;$('poolPageInput').max=poolTotalPages;$('poolPageTotal').textContent='/ '+poolTotalPages+' 页';
 $('poolPrev').disabled=poolPage<=1;$('poolNext').disabled=poolPage>=poolTotalPages;$('poolPageSize').value=String(poolPageSize);
}
function renderPoolQuality(summary){
 const selectable=summary.selectable??summary.eligible??0;
 const cards=[['实际可选',selectable+' 个','健康证据 '+(summary.eligible||0)+' 个 · 目标 '+(summary.min_healthy||100)+' 个'],['探测延迟 P50 / P90',(summary.latency_p50_ms||0)+' / '+(summary.latency_p90_ms||0)+' ms','完整 SOCKS5 + CONNECT + TLS EWMA，不是 HTTP 延迟'],['来源网段',String(summary.source_networks||0),'当前健康证据节点的 IPv4 /24 或 IPv6 /48 数量'],['剩余上游槽位',String(summary.available_slots||0),'并发已满 '+(summary.saturated||0)+' 个节点']];
 const fragment=document.createDocumentFragment();for(const [label,value,detail]of cards){const item=document.createElement('div');item.className='quality-item';const name=document.createElement('span');name.textContent=label;const number=document.createElement('strong');number.textContent=value;const note=document.createElement('small');note.textContent=detail;item.append(name,number,note);fragment.append(item)}$('poolQuality').replaceChildren(fragment);
 const states=[['已验证健康',summary.healthy||0],['可重试',summary.degraded||0],['待完整验证',summary.unknown||0],['故障退避',summary.unhealthy||0],['失败冷却',summary.cooling||0],['证据过期',summary.stale||0],['正在检查',summary.checking||0],['并发已满',summary.saturated||0],['手动停用',summary.disabled||0]];
 const chips=document.createDocumentFragment();for(const [label,value]of states){const chip=document.createElement('span');chip.textContent=label+' '+value;chips.append(chip)}$('poolStateBreakdown').replaceChildren(chips);
}
function renderHealthRuntime(h){
 const runtime=h||{};const state=runtime.state||'idle';let text={idle:'后台检查空闲',baseline:'正在检查服务器本地金丝雀',running:'后台检查运行中',deferred:'后台检查已延后',disabled:'后台检查已暂停'}[state]||state;
 if(state==='running')text+=' · 检查中 '+(runtime.checking||0)+' / '+(runtime.due||0);
 if(runtime.last_succeeded||runtime.last_failed)text+=' · 最近一批成功 '+(runtime.last_succeeded||0)+' · 失败 '+(runtime.last_failed||0);
 if(runtime.last_evicted)text+=' · 淘汰 '+runtime.last_evicted;
 $('healthRuntimeStatus').textContent=text;
 let detail='';if(runtime.defer_reason)detail=runtime.defer_reason+(runtime.defer_until?' · 恢复检查约 '+time(runtime.defer_until):'');
 else if(runtime.last_direct_canary_at)detail='服务器直连金丝雀：'+(runtime.last_direct_canary_ok?'正常':'异常')+' · '+time(runtime.last_direct_canary_at);
 else detail='等待本地 TLS 金丝雀基线检查';
 if(runtime.cycle_finished_at)detail+=' · 周期结束 '+time(runtime.cycle_finished_at);$('healthRuntimeDetail').textContent=detail;
}
function renderIssues(s,c){
 const summary=s.pool||{},f=s.fofa||{},h=s.health_runtime||{},logs=s.logging||{},issues=[];
 const add=(tone,text)=>issues.push({tone,text});
 if(s.pool_save_error)add('error','代理池状态保存失败：'+s.pool_save_error);
 if(c&&c.omitted)add('error','连接监控容量保护已省略 '+c.omitted+' 条握手记录；请检查异常连接量。');
 if(f.last_error){const quota=String(f.last_error).includes('F点余额不足');add('error',quota?'FOFA F点余额不足，请充值/更换账号或调整查询；现有池和健康检查继续运行。':'FOFA 发现问题：'+f.last_error);}
 if(h.state==='disabled')add('warning','后台健康检查已暂停，节点证据会逐渐过期。');
 if(h.state==='deferred')add('warning','健康检查延后：'+(h.defer_reason||'等待本地网络恢复'));
 if(h.last_direct_canary_ok===false&&h.state!=='deferred')add('warning','最近一次服务器直连 TLS 金丝雀失败；系统正在复查，恢复前不会据此判坏代理。');
 const logErrors=(logs.events_dropped||0)+(logs.event_write_errors||0)+(logs.operation_write_errors||0);if(logErrors)add('error','本地日志存在 '+logErrors+' 次丢弃或写入错误。');
 const selectable=summary.selectable??summary.eligible??0;
 if(!summary.total)add('error','代理池为空：检查 FOFA 凭据、查询和抓取结果。');
 else if(!selectable)add('error','当前没有可选节点：待验证 '+(summary.unknown||0)+' · 冷却 '+(summary.cooling||0)+' · 过期 '+(summary.stale||0)+' · 并发满 '+(summary.saturated||0)+'。');
 else if(summary.below_target)add('warning','实际可选 '+selectable+' 个，低于最低目标 '+(summary.min_healthy||100)+'；系统会继续探索和验证候选。');
 if(summary.saturated>0&&selectable>0)add('warning',(summary.saturated||0)+' 个健康节点的单节点并发已满；这是容量状态，不是代理故障。');
 if(s.cooling_targets>0)add('warning',(s.cooling_targets||0)+' 个目标在多个独立网段失败后暂时退避；只暂停该目标的新尝试，不判坏代理池。');
 const list=$('issueList');list.replaceChildren();if(!issues.length){const item=document.createElement('div');item.className='issue-item ok';item.textContent='当前未发现入口、发现、健康维护、日志或持久化异常。TCP 建连成功仍不代表 HTTP 或业务成功。';list.append(item);return}
 for(const issue of issues.slice(0,6)){const item=document.createElement('div');item.className='issue-item '+issue.tone;item.textContent=issue.text;list.append(item)}
}
function renderPool(s,rows,totalRows){
 const summary=s.pool||{};const n=summary.selectable??summary.eligible??0;poolMaxPerProxy=(s.pool_settings||{}).max_per_proxy||4;$('poolCount').textContent=String(n);$('poolCountDetail').textContent='健康证据 '+(summary.eligible||0)+' · 已验证健康 '+(summary.healthy||0)+' · 池内总数 '+(summary.total||0)+' · 最低目标 '+(summary.min_healthy||100);
 $('nodeSummary').textContent='池内 '+(summary.total||0)+' 个代理 · 实际可选 '+n+' 个 · 健康证据 '+(summary.eligible||0)+' 个 · 最低目标 '+(summary.min_healthy||100)+' 个';
 $('poolHealth').textContent=summary.readiness==='ready'?'入口运行中 · 可用节点达到目标':summary.readiness==='degraded'?'入口运行中 · 可用节点低于目标':summary.total?'入口运行中 · 暂无可用节点':'代理池为空';
 $('poolHealthDetail').textContent=!summary.total?'尚未发现代理。请到「设置 → FOFA 抓取」配置邮箱、API Key 和查询语句，然后立即抓取。':(summary.saturated&&n<(summary.eligible||0)?'健康证据 '+(summary.eligible||0)+' 个，但 '+(summary.saturated||0)+' 个节点并发已满；当前实际可选 '+n+' 个。':summary.below_target?'当前可选 '+n+' 个，低于目标 '+(summary.min_healthy||100)+'；系统会继续抓取并检查新节点。':'可选 '+n+' 个。健康检查执行 SOCKS5 + CONNECT + TLS 证书校验。');
 $('poolHealth').closest('section').className='health-panel '+(summary.readiness||'');renderPoolQuality(summary);
 $('nodes').replaceChildren(...rows.map(proxyRow));$('poolEmpty').hidden=rows.length>0;$('poolEmpty').textContent=(totalRows||0)?'当前页没有代理，请调整页码。':'代理池为空。配置 FOFA 后立即抓取。';renderPoolPagination(rows,totalRows);
 const seconds=s.uptime_seconds||0;$('uptime').textContent='本次连续运行 '+Math.floor(seconds/86400)+' 天 '+Math.floor(seconds%86400/3600)+' 小时 '+Math.floor(seconds%3600/60)+' 分钟';$('buildVersion').textContent='版本 '+(s.version||'未知');
 const settings=s.pool_settings||{};$('routingStatus').textContent='出口选择：'+(settings.selection==='round_robin'?'轮换':'健康度 + 延迟加权')+' · '+(s.client_rotation==='shared'?'共享选择':'每客户端避开上一节点')+' · 每上游最多 '+settings.max_per_proxy+' 个并发 · 每客户端最多 '+(s.max_per_client||16)+' 个连接 · 目标可用节点 '+(settings.min_healthy||100)+' 个 · 全局连接上限 '+(s.max_connections||64);
 const f=fofaStatus||{};let fofaText=f.enabled?'自动抓取已启用 · 每 '+(f.interval_minutes||0)+' 分钟':'自动抓取未启用 · 仍可手动抓取';
 if(f.running)fofaText+=' · 正在抓取（页窗口从 '+(f.next_page||1)+' 附近继续）';
 if(f.last_attempt)fofaText+=' · 最近尝试 '+time(f.last_attempt);
 if(f.last_success)fofaText+=' · 最近成功 '+time(f.last_success);
 if(f.last_error)fofaText+=' · 最近错误：'+f.last_error;
 if(f.next_attempt&&f.last_error)fofaText+=' · 连续失败 '+(f.failure_count||0)+' 次 · 下次自动重试 '+time(f.next_attempt)+'（手动抓取可提前验证）';
 if(f.last_attempt)fofaText+=' · 本轮有效候选 '+(f.last_total||0)+'（新增 '+(f.last_added||0)+' · 重复 '+(f.last_duplicate||0)+' · 拒绝 '+(f.last_rejected||0)+' · 容量延后 '+(f.last_deferred||0)+' · 完成页 '+(f.last_pages||0)+' · 耗时 '+((f.last_duration_ms||0)/1000).toFixed(1)+'s）';
 if(!f.running&&f.next_page)fofaText+=' · 下次从第 '+f.next_page+' 页继续';
 if(!f.api_key_set)fofaText+=' · 尚未配置 API Key';
 $('fofaStatus').textContent=fofaText;renderHealthRuntime(s.health_runtime);
}
async function json(url){const r=await fetch(new URL(url,location.origin),{cache:'no-store',credentials:'same-origin'});if(!r.ok)throw Error(r.status===401?'登录已失效，请重新打开页面登录':'监控接口返回 HTTP '+r.status);return r.json()}
async function loadCSRF(){try{const result=await json('/api/settings');csrf=result.csrf_token||''}catch{csrf=''}}
function showAction(message,error=false){$('actionStatus').hidden=false;$('actionStatus').textContent=message;$('actionStatus').className='action-status'+(error?' error':' success')}
async function postAction(path,payload){if(!csrf)await loadCSRF();if(!csrf)throw Error('配置令牌加载失败，请检查登录状态后重试');const response=await fetch(new URL(path,location.origin),{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},credentials:'same-origin',body:JSON.stringify(payload||{})});if(!response.ok)throw Error(await response.text());return response.json()}
async function poolAction(id,action){if(poolBusy)return;poolBusy=true;try{await postAction('/api/pool/action',{id,action});showAction('节点操作已完成：'+action+' · '+id);await update()}catch(e){showAction('操作失败：'+e.message,true)}finally{poolBusy=false}}
async function triggerAction(path){if(poolBusy)return;poolBusy=true;try{const result=await postAction(path,{});showAction(path==='/api/actions/scrape'?'FOFA 抓取已启动，页面会显示本轮进度和结果。':'已安排 '+(result.scheduled||0)+' 个节点检查，后台调度已唤醒。');await update()}catch(e){showAction('操作失败：'+e.message,true)}finally{poolBusy=false}}
function poolURL(){return '/api/pool?limit='+poolPageSize+'&offset='+(poolPage-1)*poolPageSize}
async function update(){if(paused||settingsOpen||busy)return;busy=true;try{const [s,c]=await Promise.all([json('/api/stats'),json('/api/connections')]);data=c.connections;serverNow=Date.parse(c.server_time);fofaStatus=s.fofa||{};poolSummary=s.pool||{};$('active').textContent=c.active;$('capacity').textContent='未结束客户端连接 · 已建立传输 '+(s.active||0)+' · 槽位 '+s.opening_or_active+' / '+s.max_connections;$('success').textContent=s.success;$('failed').textContent=data.filter(r=>r.target&&isFailure(r)).length;const ended=data.filter(r=>r.ended&&r.target);$('diagnosticSummary').textContent='保留记录中已结束 '+ended.length+' 条：曾建连 '+ended.filter(r=>r.connected).length+' · 上游/目标错误 '+ended.filter(isFailure).length+' · 本地拒绝/保护 '+ended.filter(r=>localCategories.includes(r.error_category)).length+' · 客户端断开/认证 '+ended.filter(r=>clientCategories.includes(r.error_category)).length+'。统计窗口最多 1000 条有效目标记录，不作为统一故障率；认证前探针只计数，不进入活动记录。';const logs=s.logging;if(logs){$('logStatus').textContent='本地连接日志：'+(logs.enabled?'已开启':'已关闭')+' · 每类 '+logs.max_file_mb+' MB × '+(logs.backups+1)+' 个文件 · 队列丢弃 '+(logs.events_dropped||0)+' · 写入错误 '+((logs.event_write_errors||0)+(logs.operation_write_errors||0))+' · 无上游拒绝 '+(s.rejected_no_upstream||0)+' · 入口限流 '+(s.rejected_limit||0)+' · 客户端限流 '+(s.rejected_client_limit||0)+' · 忽略无效握手 '+(s.ignored_handshakes||0)+' · 认证前失败 '+(s.authentication_failed||0);$('logStatus').style.color=(logs.events_dropped||logs.event_write_errors||logs.operation_write_errors)?'var(--red)':'';}render();renderRecent();renderIssues(s,c);
  let totalRows=poolSummary.total||0,poolFetchError='';if(!$('nodesView').hidden){try{let pool=await json(poolURL());const pages=Math.max(1,Math.ceil((pool.total_rows||0)/poolPageSize));if(poolPage>pages){poolPage=pages;pool=await json(poolURL())}poolSummary=pool.summary;poolRows=pool.proxies||[];totalRows=pool.total_rows;}catch(e){poolFetchError=e.message}}renderPool(s,poolRows,totalRows);
  $('alert').hidden=!poolFetchError;$('alert').textContent=poolFetchError?'代理列表刷新失败：'+poolFetchError+'。其他运行数据仍在更新，列表保留上一次快照。':'';
  $('live').textContent='实时更新 · '+new Date().toLocaleTimeString();$('live').className='status';$('updated').textContent='更新于 '+new Date().toLocaleTimeString()+' · 点击行查看详情'}catch(e){$('live').textContent='监控连接中断';$('live').className='status bad';$('alert').hidden=false;$('alert').textContent=e.message+'。下方保留上一次数据，不代表当前状态。'}finally{busy=false}}
for(const id of ['search','state','protocol'])$(id).addEventListener('input',render);$('pause').onclick=()=>{paused=!paused;$('pause').textContent=paused?'恢复刷新':'暂停刷新';if(paused){$('live').textContent='已暂停 · 数据不再更新';$('live').className='status paused'}else update()};$('close').onclick=()=>$('detail').close();
for(const id of ['scrapeNow','scrapeNow2'])$(id).onclick=()=>triggerAction('/api/actions/scrape');
for(const id of ['checkNow','checkNow2'])$(id).onclick=()=>triggerAction('/api/actions/check');
$('clearFilters').onclick=()=>{$('search').value='';$('state').value='targets';$('protocol').value='all';render()};
$('poolPrev').onclick=()=>{if(poolPage>1){poolPage--;update()}};
$('poolNext').onclick=()=>{if(poolPage<poolTotalPages){poolPage++;update()}};
$('poolPageInput').onchange=()=>{const requested=Number.parseInt($('poolPageInput').value,10);poolPage=Number.isFinite(requested)?Math.min(poolTotalPages,Math.max(1,requested)):1;$('poolPageInput').value=poolPage;update()};
$('poolPageSize').onchange=()=>{poolPageSize=Number($('poolPageSize').value)||50;poolPage=1;update()};
if(document.addEventListener)document.addEventListener('visibilitychange',()=>{if(!document.hidden)update()});
loadCSRF();update();setInterval(update,2000);
