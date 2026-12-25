// Run after building web, with playwright and Edge installed. All HTTP traffic is intercepted.
const { chromium } = require('playwright')
const assert = require('node:assert/strict')
const path = require('node:path')
async function main() {
  const browser = await chromium.launch({ channel: 'msedge' })
  try {
    const page = await browser.newPage({ viewport: {width: 1600, height: 960} })
    page.setDefaultTimeout(5000)
    const by = name => page.getByTestId(name)
    const now = new Date().toISOString()
    const run = {id:'r', session_id:'s', status:'waiting_approval', created_at:now, updated_at:now, user_prompt:'Service recovery'}
    let a = {id:'a', session_id:'s', run_id:'r', status:'executed', summary:'Repair', previous_yaml:'kind: Service', manifest_yaml:'kind: Service', unified_diff:'-  app: old\n+  app: new', delivery_channel:'direct_apply',created_at:now}
    const spans = ['root','model'].map((name,i)=>({name,span_id:name,parent_span_id:i?'root':'',kind:i?'llm':'agent',started_at:now,latency_ms:12,status:'ok'}))
    const trace = {spans,input_tokens:100,output_tokens:20,cached_tokens:25,estimated_cost_usd:0.001,kv_cache_hit_ratio:0.25,total_latency_ms:12}
    const writes = [], cursors = []
    page.on('pageerror', e=>console.error(e.message))
    await page.route('**/*', route=>{
      const u = new URL(route.request().url())
      if(u.origin!=='http://fixture.test') return route.abort()
      if(u.pathname==='/' || /^\/assets\/[\w.-]+$/.test(u.pathname))
        return route.fulfill({path:path.join(__dirname,'../web/dist',u.pathname==='/'?'index.html':u.pathname)})
      const p = u.pathname.replace('/api/v1','')
      if(p==='/runs/r/stream'){
        const seq = u.searchParams.get('after_seq')
        cursors.push(seq)
        return route.fulfill({contentType:'text/event-stream',body:seq==='0'?'id: 7\nevent: status\ndata: {"status":"waiting_approval"}\n\n':''})
      }
      if(route.request().method()==='POST'){
        writes.push(p)
        if(p==='/approvals/a/rollback') a={...a,id:'reverse',status:'pending',summary:'Reverse'}
        else if(p==='/approvals/reverse/reject') a={...a,status:'rejected'}
        else return route.fulfill({status:409,json:{error:'resource drift'}})
        return route.fulfill({json:a})
      }
      return route.fulfill({json:({'/runs':{runs:[run]},'/runs/r':run,'/runs/r/trace':trace,'/sessions/s':{session:{id:'s'},messages:[],approvals:[a,{...a,id:'foreign',run_id:'other',summary:'unrelated'}]},'/approvals/pending':{approvals:[]}})[p] || {clusters:[],sessions:[],logs:[],status:'ok'}})
    })
    const open = ()=>page.goto('http://fixture.test/',{waitUntil:'networkidle'})
    await open()
    assert.equal(await by('approval-selector-item').count(),1)
    assert.equal(await by('unified-diff-view').locator('.added').count(),1)
    const divider=page.getByRole('button',{name:'调整任务栏宽度'})
    const width=await by('left-pane').evaluate(el=>el.clientWidth)
    await divider.press('ArrowRight')
    assert.ok(await by('left-pane').evaluate(el=>el.clientWidth)>width)
    await divider.dblclick()
    await page.getByTitle('展开面板').click()
    await page.getByTitle('还原').click()
    page.once('dialog',d=>d.dismiss())
    await by('rollback-button').click()
    assert.deepEqual(writes,[])
    page.once('dialog',d=>d.accept())
    await by('rollback-button').click()
    await by('approve-button').click().catch(async e=>{console.log(writes,cursors,(await page.locator('body').innerText()).slice(-400));throw e})
    await by('approval-action-error').waitFor()
    assert.deepEqual(writes,['/approvals/a/rollback','/approvals/reverse/approve'])
    assert.ok(cursors.includes('7'))
    if(!await by('trace-summary').isVisible()) await by('trace-toggle').click()
    assert.match(await by('trace-summary').innerText(),/25(\.0+)?%/)
    assert.match(await by('trace-summary').innerText(),/0\.0010/)
    assert.equal(await by('trace-span-row').count(),2)
    await page.screenshot({path:'bin/workbench.png'})
    await page.getByRole('button',{name:'拒绝'}).click()
    await by('approve-button').waitFor({state:'detached'})
    assert.equal(writes[2],'/approvals/reverse/reject')
    a={...a,status:'awaiting_merge',delivery_channel:'gitops_pr',pr_url:'https://fixture.test/pr/1'}
    await open()
    await by('pr-url-link').waitFor()
    assert.equal(await by('rollback-button').count()+await by('approve-button').count(),0)
    console.log('PASS',writes,cursors)
  } finally { await browser.close() }
}
main().catch(err=>{console.error(err);process.exitCode=1})
