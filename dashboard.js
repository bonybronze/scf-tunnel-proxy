'use strict';
const $=id=>document.getElementById(id);let data=[],paused=false,settingsOpen=false,busy=false,serverNow=Date.now(),selected=null,csrf='',poolRows=[],poolSummary=null,fofaStatus=null,poolBusy=false,poolPage=1,poolPageSize=50,poolTotalPages=1;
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
function details(r){selected=r.id;$('detailTitle').textContent='连接 #'+r.id;const result=responseSummary(r);$('detailResult').textContent=result.text;$('detailResult').className='detail-result '+result.tone;let parts=['编号：'+r.id,'来源：'+r.source,'目标：'+(r.target||'尚未提供'),'协议：'+r.protocol,'状态：'+rowLabel(r),'错误 / 响应：'+result.text,'开始：'+time(r.started),'TCP 建连：'+time(r.connected),'结束：'+time(r.ended),'上传 / 下载：'+bytes(r.uploaded)+' / '+bytes(r.downloaded),'上游：'+(r.region||'尚未选择'),'辅助诊断：'+(r.diagnosis||'无额外诊断'),'','上游尝试（仅在客户端收到成功响应前重试）：'];for(const a of r.attempts||[])parts.push(time(a.started)+' · '+a.region+' · '+(a.error||'未记录失败'));$('detailText').textContent=parts.join('\n')}
function render(){const term=$('search').value.toLowerCase(),state=$('state').value,proto=$('protocol').value;const filtered=data.filter(r=>(state==='all'||(state==='active'?!r.ended:state==='failed'?isFailure(r):state==='rejected'?localCategories.includes(r.error_category):state==='client'?clientCategories.includes(r.error_category):r.state===state))&&(proto==='all'||r.protocol===proto)&&[r.source,r.target,r.error,r.diagnosis,r.region,...(r.attempts||[]).map(a=>a.error)].join(' ').toLowerCase().includes(term));const fragment=document.createDocumentFragment();for(const r of filtered.slice(0,200)){const tr=document.createElement('tr');tr.tabIndex=0;tr.setAttribute('aria-label','连接 '+r.id+' 详情');const first=cell(tr,'');const b=document.createElement('span');b.className='badge '+r.state;b.textContent=rowLabel(r)+' #'+r.id;first.append(b);cell(tr,r.source,'mono');cell(tr,r.target||'尚未提供','mono');cell(tr,r.protocol+' / '+(r.region||'—'));cell(tr,duration(r),'mono');cell(tr,bytes(r.uploaded)+' / '+bytes(r.downloaded),'mono');const response=responseSummary(r);const reason=cell(tr,response.text,'reason '+response.tone);reason.title=reason.textContent;const open=()=>{details(r);$('detail').showModal()};tr.onclick=open;tr.onkeydown=e=>{if(e.key==='Enter')open()};fragment.append(tr)}$('rows').replaceChildren(fragment);$('empty').hidden=filtered.length>0;$('empty').textContent=data.length?'没有符合筛选条件的连接':'暂无连接。让客户端通过 SOCKS5 入口发起一次访问后，记录会显示在这里。';$('count').textContent='匹配 '+filtered.length+' 条 · 展示前 200 条 · 活跃优先';if($('detail').open){const r=data.find(x=>x.id===selected);if(r)details(r)}}
function renderRecent(){
 const items=[...data].sort((a,b)=>Date.parse(b.started)-Date.parse(a.started)||b.id-a.id).slice(0,6);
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
 const row=document.createElement('tr');row.className='proxy-row '+p.status+(p.disabled?' disabled':'');
 cell(row,String((poolPage-1)*poolPageSize+index+1),'mono');
 const address=cell(row,p.id,'mono proxy-address');address.title=p.id;
 const statusCell=cell(row,'');const status=document.createElement('span');status.className='pool-status '+p.status+(p.disabled?' disabled':'');status.textContent=(p.disabled?'已停用 · ':'')+(proxyStatus[p.status]||p.status);statusCell.append(status);
 cell(row,p.country||'—');cell(row,p.source||'—');cell(row,p.latency_ms?p.latency_ms+' ms':'—','mono');cell(row,String(p.active||0),'mono');
 cell(row,(p.successes||0)+' / '+(p.failures||0)+' / '+(p.consecutive_failures||0),'mono');
 cell(row,time(p.added_at),'mono');cell(row,time(p.last_seen_at),'mono');cell(row,time(p.last_checked),'mono');cell(row,time(p.last_success),'mono');cell(row,time(p.last_failure),'mono');cell(row,time(p.next_check),'mono');cell(row,time(p.blocked_until),'mono');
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
 $('poolRange').textContent=total?'显示 '+start+'–'+end+' 条 · 共 '+total+' 条':'共 0 条';
 $('poolPageInput').value=poolPage;$('poolPageInput').max=poolTotalPages;$('poolPageTotal').textContent='/ '+poolTotalPages+' 页';
 $('poolPrev').disabled=poolPage<=1;$('poolNext').disabled=poolPage>=poolTotalPages;$('poolPageSize').value=String(poolPageSize);
}
function renderPool(s,rows,totalRows){
 const summary=s.pool||{};const n=summary.eligible||0;$('poolCount').textContent=String(n);$('poolCountDetail').textContent='已验证健康 '+(summary.healthy||0)+' · 池内总数 '+(summary.total||0)+' · 最低目标 '+(summary.min_healthy||100);
 $('nodeSummary').textContent='池内 '+(summary.total||0)+' 个代理 · 实际可选 '+(summary.eligible||0)+' 个 · 已验证健康 '+(summary.healthy||0)+' 个 · 最低目标 '+(summary.min_healthy||100)+' 个';
 $('poolHealth').textContent=summary.readiness==='ready'?'入口运行中 · 可用节点达到目标':summary.readiness==='degraded'?'入口运行中 · 可用节点低于目标':summary.total?'入口运行中 · 暂无可用节点':'代理池为空';
 $('poolHealthDetail').textContent=!summary.total?'尚未发现代理。请到「设置 → FOFA 抓取」配置邮箱、API Key 和查询语句，然后立即抓取。':(summary.below_target?'当前可选 '+n+' 个，低于目标 '+(summary.min_healthy||100)+'；系统会继续抓取并检查新节点。':'可选 '+n+' 个。健康检查执行 SOCKS5 + CONNECT + TLS 证书校验。');
 $('poolHealth').closest('section').className='health-panel '+(summary.readiness||'');
 $('nodes').replaceChildren(...rows.map(proxyRow));$('poolEmpty').hidden=rows.length>0;$('poolEmpty').textContent=(totalRows||0)?'当前页没有代理，请调整页码。':'代理池为空。配置 FOFA 后立即抓取。';renderPoolPagination(rows,totalRows);
 const seconds=s.uptime_seconds||0;$('uptime').textContent='本次连续运行 '+Math.floor(seconds/86400)+' 天 '+Math.floor(seconds%86400/3600)+' 小时 '+Math.floor(seconds%3600/60)+' 分钟';$('buildVersion').textContent='版本 '+(s.version||'未知');
 const settings=s.pool_settings||{};$('routingStatus').textContent='出口选择：'+(settings.selection==='round_robin'?'轮换':'健康度 + 延迟加权')+' · 每个上游最多 '+settings.max_per_proxy+' 个并发 · 目标可用节点 '+(settings.min_healthy||100)+' 个 · 连接上限 '+(s.max_connections||64);
 const f=fofaStatus||{};let fofaText=f.enabled?'已启用 · 每 '+(f.interval_minutes||0)+' 分钟抓取':'未启用自动抓取';
 if(f.running)fofaText+=' · 正在抓取';
 if(f.last_success)fofaText+=' · 最近成功 '+time(f.last_success);
 if(f.last_error)fofaText+=' · 最近错误：'+f.last_error;
 if(f.last_total)fofaText+=' · 上次结果 '+(f.last_total||0)+'（新增 '+(f.last_added||0)+'）';
 if(!f.api_key_set)fofaText+=' · 尚未配置 API Key';
 $('fofaStatus').textContent=fofaText;
}
async function json(url){const r=await fetch(new URL(url,location.origin),{cache:'no-store',credentials:'same-origin'});if(!r.ok)throw Error(r.status===401?'登录已失效，请重新打开页面登录':'监控接口返回 HTTP '+r.status);return r.json()}
async function loadCSRF(){try{const result=await json('/api/settings');csrf=result.csrf_token||''}catch{}}
async function postAction(path,payload){if(!csrf)throw Error('配置令牌尚未加载，请刷新页面');const response=await fetch(new URL(path,location.origin),{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},credentials:'same-origin',body:JSON.stringify(payload||{})});if(!response.ok)throw Error(await response.text());return response.json()}
async function poolAction(id,action){if(poolBusy)return;poolBusy=true;try{await postAction('/api/pool/action',{id,action});await update()}catch(e){window.alert('操作失败：'+e.message)}finally{poolBusy=false;await update()}}
async function triggerAction(path){if(poolBusy)return;poolBusy=true;try{if(path==='/api/actions/scrape')await postAction(path,{});else await postAction(path,{});setTimeout(update,1200)}catch(e){window.alert('操作失败：'+e.message)}finally{poolBusy=false}}
function poolURL(){return '/api/pool?limit='+poolPageSize+'&offset='+(poolPage-1)*poolPageSize}
async function update(){if(paused||settingsOpen||busy)return;busy=true;try{const [s,c]=await Promise.all([json('/api/stats'),json('/api/connections')]);data=c.connections;serverNow=Date.parse(c.server_time);$('active').textContent=c.active;$('capacity').textContent='占用连接槽位 '+s.opening_or_active+' / '+s.max_connections;$('success').textContent=s.success;$('failed').textContent=data.filter(isFailure).length;const ended=data.filter(r=>r.ended);$('diagnosticSummary').textContent='近期已结束 '+ended.length+' 条：已建连 '+ended.filter(r=>r.connected).length+' · 上游/目标错误 '+ended.filter(isFailure).length+' · 本地拒绝/保护 '+ended.filter(r=>localCategories.includes(r.error_category)).length+' · 客户端断开/认证 '+ended.filter(r=>clientCategories.includes(r.error_category)).length+'。这些类别不应合并为代理故障率。';const logs=s.logging;if(logs){$('logStatus').textContent='本地连接日志：'+(logs.enabled?'已开启':'已关闭')+' · 每类 '+logs.max_file_mb+' MB × '+(logs.backups+1)+' 个文件 · 队列丢弃 '+(logs.events_dropped||0)+' · 写入错误 '+((logs.event_write_errors||0)+(logs.operation_write_errors||0));$('logStatus').style.color=(logs.events_dropped||logs.event_write_errors||logs.operation_write_errors)?'var(--red)':'';}
  let pool=await json(poolURL());let pages=Math.max(1,Math.ceil((pool.total_rows||0)/poolPageSize));if(poolPage>pages){poolPage=pages;pool=await json(poolURL())}poolSummary=pool.summary;fofaStatus=pool.fofa;poolRows=pool.proxies||[];renderPool(s,poolRows,pool.total_rows);
  if(s.pool_save_error){$('alert').hidden=false;$('alert').textContent='代理池状态写入失败：'+s.pool_save_error}
  else{$('alert').hidden=!c.omitted;$('alert').textContent='监控容量保护：已有 '+c.omitted+' 条握手未记录。请检查是否存在异常连接量。'}
  $('live').textContent='实时更新中';$('live').className='status';$('updated').textContent='更新于 '+new Date().toLocaleTimeString()+' · 点击行查看详情';render();renderRecent()}catch(e){$('live').textContent='监控连接中断';$('live').className='status bad';$('alert').hidden=false;$('alert').textContent=e.message+'。下方保留上一次数据，不代表当前状态。'}finally{busy=false}}
for(const id of ['search','state','protocol'])$(id).addEventListener('input',render);$('pause').onclick=()=>{paused=!paused;$('pause').textContent=paused?'恢复刷新':'暂停刷新';if(paused){$('live').textContent='已暂停 · 数据不再更新';$('live').className='status paused'}else update()};$('close').onclick=()=>$('detail').close();
for(const id of ['scrapeNow','scrapeNow2'])$(id).onclick=()=>triggerAction('/api/actions/scrape');
for(const id of ['checkNow','checkNow2'])$(id).onclick=()=>triggerAction('/api/actions/check');
$('clearFilters').onclick=()=>{$('search').value='';$('state').value='all';$('protocol').value='all';render()};
$('poolPrev').onclick=()=>{if(poolPage>1){poolPage--;update()}};
$('poolNext').onclick=()=>{if(poolPage<poolTotalPages){poolPage++;update()}};
$('poolPageInput').onchange=()=>{const requested=Number.parseInt($('poolPageInput').value,10);poolPage=Number.isFinite(requested)?Math.min(poolTotalPages,Math.max(1,requested)):1;$('poolPageInput').value=poolPage;update()};
$('poolPageSize').onchange=()=>{poolPageSize=Number($('poolPageSize').value)||50;poolPage=1;update()};
loadCSRF();update();setInterval(update,2000);
