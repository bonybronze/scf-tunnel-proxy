const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
class Element {
 constructor(){this.children=[];this.textContent='';this.value='';this.style={};this.open=false;this.attributes={};this.dataset={};}
 append(...e){for(const child of e){child.parentElement=this;this.children.push(child)}}
 querySelectorAll(selector){return this.children.flatMap(child=>[...(selector==='input'?child.tag==='input':selector==='[data-name="token"]'?child.dataset.name==='token':false)?[child]:[],...child.querySelectorAll(selector)])}
 querySelector(selector){if(selector.includes(':invalid'))return this.invalidField||null;const match=selector.match(/data-name="([^"]+)"/);if(!match)return null;const name=match[1];const walk=e=>e.dataset.name===name?e:e.children.map(walk).find(Boolean);return walk(this)}
 replaceChildren(...e){this.children=e.flatMap(x=>x.fragment?x.children:[x])}
 setAttribute(k,v){this.attributes[k]=v}
 addEventListener(){}
 closest(){return this.parentElement??=new Element()}
 showModal(){this.open=true}
 set innerHTML(v){throw new Error('Unsafe HTML rendering')}
}
function page(){
 const ids=new Set([...fs.readFileSync('dashboard.html','utf8').matchAll(/id="([^"]+)"/g)].map(m=>m[1]));
 const els={};const get=id=>{assert.ok(ids.has(id),'DOM id exists: '+id);return els[id]??=new Element()};get('state').value='all';get('protocol').value='all';
 const ctx=vm.createContext({document:{getElementById:get,createElement:tag=>Object.assign(new Element(),{tag}),createTextNode:text=>Object.assign(new Element(),{textContent:text}),querySelectorAll:selector=>Object.values(els).flatMap(e=>e.querySelectorAll(selector)),createDocumentFragment:()=>Object.assign(new Element(),{fragment:true})},setInterval(){},URL,location:{origin:'http://localhost'},fetch:()=>new Promise(()=>{})});
 vm.runInContext(fs.readFileSync('dashboard.js','utf8'),ctx);return {ctx,get};
}
test('raw errors stay text; HTTP errors and unconnected closure never show success',()=>{
 const {ctx,get}=page();const stamp=new Date().toISOString();const raw='network unreachable <script>bad()</script>';
 ctx.rows=[{state:'connected',connected:stamp},{state:'closed',ended:stamp},{state:'failed',error:raw},{state:'connected',attempts:[{error:'timeout',region:'first',started:stamp}]}].map((r,i)=>({id:i+1,source:'client',target:'example.org:443',protocol:'SOCKS5',started:stamp,uploaded:0,downloaded:0,...r}));
 vm.runInContext('data=rows; render()',ctx);
 const rows=get('rows').children;assert.equal(rows[0].children[6].className,'reason success');assert.equal(rows[1].children[6].className,'reason ');assert.equal(rows[2].children[6].className,'reason error');assert.equal(rows[2].children[6].textContent,raw);rows[3].onclick();assert.match(get('detailText').textContent,/timeout/);
});
test('pool distinguishes entry uptime, selectable proxies and successful health evidence',()=>{
 const {ctx,get}=page();
 const stats={uptime_seconds:90061,version:'test',max_connections:64,opening_or_active:0,pool:{readiness:'blocked',eligible:0,healthy:0,total:1,min_healthy:100,below_target:true},pool_settings:{selection:'weighted',max_per_proxy:4,min_healthy:100}};
 const rows=[{id:'1.1.1.1:1080',host:'1.1.1.1',port:1080,country:'CN',source:'fofa',status:'unknown',successes:0,failures:0,active:0}];
 vm.runInContext('renderPool(stats,rows,1)',Object.assign(ctx,{stats,rows}));
 assert.match(get('poolHealth').textContent,/暂无可用节点/);assert.match(get('uptime').textContent,/1 天 1 小时 1 分钟/);assert.equal(get('poolCount').textContent,'0');assert.equal(get('nodes').children[0].children[2].children[0].textContent,'等待验证');
 stats.pool.eligible=1;stats.pool.healthy=1;stats.pool.readiness='ready';stats.pool.below_target=false;rows[0].status='healthy';rows[0].last_success=new Date().toISOString();rows[0].latency_ms=88;
 vm.runInContext('renderPool(stats,rows,1)',ctx);
 assert.match(get('poolHealth').textContent,/可用节点达到目标/);assert.notEqual(get('nodes').children[0].children[11].textContent,'—');assert.match(get('nodes').children[0].children[5].textContent,/探测 88 ms/);
});
test('empty pool explains how FOFA discovery starts the pool',()=>{
 const {ctx,get}=page();ctx.stats={uptime_seconds:0,version:'test',pool:{readiness:'empty',eligible:0,healthy:0,total:0,min_healthy:100,below_target:true},pool_settings:{selection:'weighted',max_per_proxy:4,min_healthy:100}};
 vm.runInContext('renderPool(stats,[],0)',ctx);
 assert.match(get('poolHealthDetail').textContent,/尚未发现代理.*设置 → FOFA 抓取/);
 assert.equal(get('nodes').children.length,0);assert.equal(get('poolEmpty').hidden,false);assert.match(get('poolEmpty').textContent,/代理池为空/);
});
test('pool table shows every proxy field and paginates the complete result set',()=>{
 const {ctx,get}=page();
 const stamp='2026-12-12T01:02:03Z';
 const stats={pool:{readiness:'ready',eligible:225,healthy:220,total:5000,min_healthy:100,below_target:false},pool_settings:{selection:'weighted',max_per_proxy:4,min_healthy:100}};
 const proxy={id:'1.2.3.4:1080',host:'1.2.3.4',port:1080,country:'CN',source:'fofa',source_updated_at:stamp,status:'degraded',disabled:false,checking:true,selectable:false,selection_block_reason:'失败冷却中',successes:12,failures:3,consecutive_failures:2,latency_ms:88,active:4,added_at:stamp,last_seen_at:stamp,last_checked:stamp,last_success:stamp,last_failure:stamp,next_check:stamp,blocked_until:stamp,client_successes:8,client_failures:1,client_latency_ms:35,last_client_success:stamp,last_client_failure:stamp,last_error_category:'upstream',last_error:'complete raw error <script>bad()</script>'};
 const rows=Array.from({length:50},()=>({...proxy}));
 vm.runInContext('poolPage=2;poolPageSize=50;renderPool(stats,rows,5000)',Object.assign(ctx,{stats,rows}));
 assert.equal(get('poolCount').textContent,'225');assert.doesNotMatch(get('poolCount').textContent,/\//);
 assert.match(get('poolCountDetail').textContent,/220.*5000.*100/);assert.equal(get('poolRange').textContent,'显示 51–100 条 · 共 5000 条');assert.equal(get('poolPageTotal').textContent,'/ 100 页');assert.equal(get('poolQuality').children.length,4);assert.equal(get('poolStateBreakdown').children.length,9);
 assert.equal(get('nodes').children.length,50);const cells=get('nodes').children[0].children;
 assert.equal(cells[0].textContent,'51');assert.equal(cells[1].textContent,proxy.id);assert.equal(cells[3].textContent,'CN');assert.equal(cells[4].textContent,'fofa');assert.equal(cells[5].textContent,'探测 88 ms · 首连 35 ms');assert.equal(cells[6].textContent,'4 / 4');assert.equal(cells[7].textContent,'探测 12 / 3 / 2 · 客户端 8 / 1 · 目标失败 0');
 assert.match(cells[2].children[0].textContent,/失败冷却中 · 检查中/);assert.match(cells[9].textContent,/FOFA .* · 发现 /);assert.match(cells[11].textContent,/探测 .* · 客户端 /);
 for(const index of [8,9,10,11,12,13,14])assert.notEqual(cells[index].textContent,'—');
 assert.equal(cells[15].textContent,'upstream');assert.equal(cells[16].textContent,proxy.last_error);assert.equal(cells[17].children.length,3);
 get('poolNext').onclick();assert.equal(vm.runInContext('poolPage',ctx),3);assert.match(vm.runInContext('poolURL()',ctx),/offset=100/);
 get('poolPageInput').value='999';get('poolPageInput').onchange();assert.equal(vm.runInContext('poolPage',ctx),100);
 get('poolPageSize').value='100';get('poolPageSize').onchange();assert.equal(vm.runInContext('poolPage',ctx),1);assert.equal(vm.runInContext('poolPageSize',ctx),100);
});

test('pool zero timestamps stay blank instead of showing year one',()=>{
 const {ctx,get}=page();const stats={pool:{readiness:'blocked',eligible:0,healthy:0,total:1,min_healthy:100},pool_settings:{}};
 const rows=[{id:'1.1.1.1:1080',status:'unknown',last_success:'0001-01-01T00:00:00Z',last_checked:'0001-01-01T00:00:00Z'}];
 vm.runInContext('renderPool(stats,rows,1)',Object.assign(ctx,{stats,rows}));
 assert.equal(get('nodes').children[0].children[10].textContent,'—');assert.equal(get('nodes').children[0].children[11].textContent,'探测 — · 客户端 —');assert.doesNotMatch(get('nodes').children[0].children[11].textContent,/0001/);
});

test('issue localization keeps independent failures visible and reports a healthy baseline',()=>{
 const {ctx,get}=page();
 const stats={pool:{total:10,eligible:3,selectable:0,healthy:3,unknown:4,cooling:2,stale:1,saturated:0,min_healthy:100,below_target:true},fofa:{last_error:'HTTP 429'},health_runtime:{state:'deferred',defer_reason:'本地金丝雀不可达'},logging:{events_dropped:1},pool_save_error:'disk full'};
 vm.runInContext('renderIssues(stats,{omitted:2})',Object.assign(ctx,{stats}));
 const issues=get('issueList').children;assert.equal(issues.length,6);assert.match(issues[0].textContent,/disk full/);assert.match(issues[1].textContent,/省略 2/);assert.match(issues[2].textContent,/HTTP 429/);assert.match(issues[3].textContent,/金丝雀/);assert.match(issues[5].textContent,/没有可选节点/);
 const healthy={pool:{total:5,eligible:5,selectable:5,healthy:5,min_healthy:1,below_target:false},fofa:{},health_runtime:{state:'idle'},logging:{}};
 vm.runInContext('renderIssues(healthy,{})',Object.assign(ctx,{healthy}));assert.equal(get('issueList').children.length,1);assert.match(get('issueList').children[0].textContent,/未发现/);
});

test('established filter includes closed TCP connections and search covers earlier attempts',()=>{
 const {ctx,get}=page();const stamp=new Date().toISOString();
 ctx.rows=[{id:1,source:'client',target:'example.org:443',protocol:'SOCKS5',started:stamp,connected:stamp,connect_ms:42,ended:stamp,state:'closed',uploaded:1,downloaded:2,attempts:[{region:'9.9.9.9:1080',started:stamp,succeeded:true,duration_ms:42}]},{id:2,source:'client',target:'example.net:443',protocol:'SOCKS5',started:stamp,state:'failed',error:'failed',attempts:[]}];
 vm.runInContext('data=rows;render()',Object.assign(ctx,{rows:ctx.rows}));get('state').value='connected';vm.runInContext('render()',ctx);assert.equal(get('rows').children.length,1);assert.match(get('rows').children[0].children[4].textContent,/首连 42 ms/);
 get('state').value='all';get('search').value='9.9.9.9';vm.runInContext('render()',ctx);assert.equal(get('rows').children.length,1);get('rows').children[0].onclick();assert.match(get('detailText').textContent,/成功 · 42 ms/);
});

test('settings script initializes and navigation opens the editable page',()=>{
 const {ctx,get}=page();ctx.window={addEventListener(){},confirm(){return false}};
 vm.runInContext(fs.readFileSync('settings.js','utf8'),ctx);
 get('showSettings').onclick();assert.equal(get('monitorView').hidden,true);assert.equal(get('settingsView').hidden,false);assert.equal(get('showSettings').attributes['aria-pressed'],'true');assert.equal(get('saveSettings').disabled,true);
 get('showMonitor').onclick();assert.equal(get('monitorView').hidden,false);assert.equal(get('settingsView').hidden,true);
});
const fixture={csrf_token:'test-csrf',fofa_api_key_set:true,socks5_password_set:true,nginx_password_set:true,settings:{
 user:'test-user',password:'',socks5_user:'test-socks',socks5_password:'',nginx:{user:'admin',password:''},target_allow:['api.example.com'],target_deny:[],target_ports:[443],upstream_network:'auto',
 pool:{state_path:'/var/lib/cloudproxypool/pool.json',max_size:5000,min_healthy:100,max_per_proxy:4,selection:'weighted'},
 fofa:{enabled:true,base_url:'https://fofa.info',email:'ops@example.com',query:'protocol="socks5" && banner="Method:No Authentication"',page_size:1000,max_pages:5,max_results:5000,interval_minutes:360,min_refresh_minutes:10,timeout_seconds:20,max_age_days:30},
 health:{disabled:false,interval_seconds:300,timeout_seconds:10,concurrency:32,canaries:['www.cloudflare.com:443','example.com:443'],failure_threshold:2,cooldown_seconds:300,max_backoff_seconds:3600,evict_after_failures:12,evict_after_hours:168},
 logging:{enabled:true,max_file_mb:5,backups:2}}};
test('configuration loads, keeps edits across views and posts the FOFA pool schema',async()=>{
 const {ctx,get}=page();ctx.window={addEventListener(){},confirm(){return false}};
 ctx.fixture=fixture;
 vm.runInContext('json=async()=>fixture',ctx);vm.runInContext(fs.readFileSync('settings.js','utf8'),ctx);
 get('showSettings').onclick();await new Promise(resolve=>setImmediate(resolve));
 assert.equal(get('saveSettings').disabled,false);assert.equal(get('configUser').value,'test-user');assert.equal(get('configPoolMinHealthy').value,100);
 assert.equal(get('configFofaEmail').value,'ops@example.com');assert.equal(get('configFofaKey').value,'');assert.match(get('configHealthCanaries').value,/www.cloudflare.com:443/);
 get('configPoolMaxSize').value='4000';get('showMonitor').onclick();get('showSettings').onclick();assert.equal(get('configPoolMaxSize').value,'4000');
 let payload;ctx.fetch=async(url,options)=>{assert.equal(url.pathname,'/api/settings');assert.equal(options.headers['X-CSRF-Token'],'test-csrf');payload=JSON.parse(options.body);return {ok:true,json:async()=>({saved:true})}};
 await get('settingsForm').onsubmit({preventDefault(){}});
 assert.equal(payload.pool.max_size,4000);assert.equal(payload.pool.state_path,'/var/lib/cloudproxypool/pool.json');assert.equal(payload.pool.selection,'weighted');assert.equal(payload.pool.client_rotation,'per_client');
 assert.equal(payload.fofa.email,'ops@example.com');assert.equal(payload.fofa.query,'protocol="socks5" && banner="Method:No Authentication"');assert.equal(payload.fofa.api_key,'');
 assert.deepEqual(payload.health.canaries,['www.cloudflare.com:443','example.com:443']);assert.equal(payload.health.concurrency,32);
 assert.deepEqual(payload.target_allow,['api.example.com']);assert.deepEqual(payload.target_ports,[443]);assert.equal(payload.socks5_user,'test-socks');assert.equal(payload.socks5_password,'');assert.deepEqual(payload.nginx,{user:'admin',password:''});assert.equal(payload.management_token,undefined);
 assert.equal(get('settingsFields').disabled,false);assert.match(get('saveStatus').textContent,/已保存/);
});
test('SOCKS5 URL is loaded on demand and copied without exposing it during settings load',async()=>{
 const {ctx,get}=page();ctx.window={addEventListener(){},confirm(){return true}};ctx.navigator={clipboard:{writeText:async text=>{ctx.copied=text}}};
 ctx.fixture=fixture;
 vm.runInContext('json=async()=>fixture',ctx);vm.runInContext(fs.readFileSync('settings.js','utf8'),ctx);
 get('showSettings').onclick();await new Promise(resolve=>setImmediate(resolve));
 assert.equal(get('socks5URL').value,'');assert.equal(get('copySocks5URL').disabled,true);
 ctx.fixture={socks5_url:'socks5://user:pass@proxy.example:10801'};
 get('showSocks5URL').onclick();await new Promise(resolve=>setImmediate(resolve));
 assert.equal(get('socks5URL').value,'socks5://user:pass@proxy.example:10801');assert.equal(get('socks5URL').type,'text');
 await get('copySocks5URL').onclick();assert.equal(ctx.copied,'socks5://user:pass@proxy.example:10801');assert.match(get('socks5PasswordStatus').textContent,/已复制/);
});
test('SOCKS5 URL copy falls back to a manual selection when the clipboard is blocked',async()=>{
 const {ctx,get}=page();ctx.window={addEventListener(){},confirm(){return false}};
 ctx.navigator={clipboard:{writeText:async()=>{throw new Error('blocked')}}};
 let selected=false;ctx.document.execCommand=command=>command==='copy';
 vm.runInContext(fs.readFileSync('settings.js','utf8'),ctx);
 const input=get('socks5URL');input.value='socks5://user:pass@proxy.example:10801';input.select=()=>{selected=true};
 await get('copySocks5URL').onclick();
 assert.equal(selected,true);assert.equal(input.type,'text');assert.match(get('socks5PasswordStatus').textContent,/已复制/);
});
test('four workspaces and settings shortcuts preserve pause state and active section',()=>{
 const {ctx,get}=page();ctx.window={addEventListener(){},confirm(){return false}};
 vm.runInContext(fs.readFileSync('settings.js','utf8'),ctx);
 for(const [button,view,title]of [['showConnections','connectionsView','连接记录'],['showNodes','nodesView','代理池'],['showMonitor','monitorView','运行概览']]){
  get(button).onclick();assert.equal(get(view).hidden,false);assert.equal(get('pageTitle').textContent,title);
  for(const other of ['monitorView','connectionsView','nodesView','settingsView'].filter(x=>x!==view))assert.equal(get(other).hidden,true);
 }
 get('manageNodes').onclick();assert.equal(get('settingsView').hidden,false);assert.equal(get('settingsFofa').hidden,false);assert.equal(get('settingsAccount').hidden,true);
 get('tabLogs').onclick();assert.equal(get('settingsLogs').hidden,false);assert.equal(get('settingsFofa').hidden,true);get('tabCanary').onclick();assert.equal(get('settingsCanary').hidden,false);assert.equal(get('settingsLogs').hidden,true);
 vm.runInContext('paused=true',ctx);get('showConnections').onclick();assert.match(get('live').textContent,/已暂停/);assert.equal(get('pause').hidden,false);
});
test('save reveals the first invalid field in a hidden settings group without posting',async()=>{
 const {ctx,get}=page();ctx.window={addEventListener(){},confirm(){return false}};
 ctx.fixture=fixture;
 vm.runInContext('json=async()=>fixture',ctx);vm.runInContext(fs.readFileSync('settings.js','utf8'),ctx);
 get('showSettings').onclick();await new Promise(resolve=>setImmediate(resolve));
 let reported=false,posted=false;const invalid={closest:()=>({id:'settingsFofa'}),reportValidity:()=>{reported=true}};
 get('settingsForm').invalidField=invalid;ctx.fetch=async()=>{posted=true};
 await get('settingsForm').onsubmit({preventDefault(){}});
 assert.equal(reported,true);assert.equal(posted,false);assert.equal(get('settingsFofa').hidden,false);assert.equal(get('settingsAccount').hidden,true);assert.equal(get('saveSettings').disabled,false);
});
test('recent activity and default target filter exclude pre-authentication probes',()=>{
 const {ctx,get}=page();const stamp=new Date().toISOString();
 vm.runInContext('data=[{id:1,started:"'+stamp+'",state:"failed",error:"EOF"},{id:2,started:"'+stamp+'",target:"example.org:443",state:"closed",protocol:"SOCKS5",source:"client",uploaded:1,downloaded:2}];renderRecent();$("state").value="targets";render()',ctx);
 assert.equal(get('recentActivity').children.length,1);assert.equal(get('rows').children.length,1);
 get('state').value='all';vm.runInContext('render()',ctx);assert.equal(get('rows').children.length,2);
});
test('recent activity is bounded, ordered and opens literal error details',()=>{
 const {ctx,get}=page();ctx.fixture=Array.from({length:10},(_,i)=>({id:i+1,started:new Date(2026,0,1,0,0,i).toISOString(),source:'client',target:'example.org:443',state:'failed',protocol:'SOCKS5',uploaded:0,downloaded:0,error:'raw <script>bad()</script>'}));
 vm.runInContext('data=fixture;renderRecent()',ctx);assert.equal(get('recentActivity').children.length,6);
 get('recentActivity').children[0].onclick();assert.equal(get('detailTitle').textContent,'连接 #10');assert.equal(get('detailResult').textContent,'raw <script>bad()</script>');assert.equal(get('detail').open,true);
 vm.runInContext('data=[];renderRecent()',ctx);assert.match(get('recentActivity').children[0].textContent,/暂无活动/);
});
