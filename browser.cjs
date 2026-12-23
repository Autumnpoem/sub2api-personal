const {chromium} = require('playwright');
const assert = require('node:assert/strict');
const origin = process.argv[2];
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(origin)) throw Error('local mock only');
(async()=>{
 const b = await chromium.launch({executablePath: process.env.BROWSER_BIN || undefined, headless:true});
 try {
  const errors=[];
  async function page(name,width){
   const p=await b.newPage({viewport:{width,height:900}});p.setDefaultTimeout(6500);
   p.on('pageerror',e=>errors.push(e.message));
   p.on('console',m=>{if(m.text().includes('Content Security Policy'))errors.push(m.text())});
   await p.route('**/*',r=>r.request().url().startsWith(origin+'/')?r.continue():r.abort());
   await p.goto(origin+'/self/');
   await p.waitForSelector('#email');
   if (name==='admin') await p.screenshot({path:'login.png'});
   await p.fill('#email',name+'@example.com');await p.fill('#password','PortalDemo42!');
   await p.click('#login [type=submit]');return p;
  }
  const ad=await page('admin',1360);
  await ad.click('#open-invite');await ad.fill('#user-email','alice@example.com');
  await ad.click('#invite [type=submit]');await ad.waitForSelector('#confirm-btn');
  assert.equal(await ad.isChecked('#public-toggle'),false);
  await ad.check('#public-toggle');await ad.check('#pool-choices input:first-of-type >> nth=0');
  await ad.screenshot({path:'grant.png',animations:'disabled'});await ad.click('#confirm-btn');
  await ad.locator('#members').getByText('alice@example.com',{exact:true}).waitFor();
  await ad.locator('#toast').waitFor({state:'hidden'});await ad.screenshot({path:'admin.png'});
  const a=await page('alice',1290);await a.click('#open-add');await a.click('#switch-json');
  await a.fill('#acc-name','个人工作账号');await a.fill('#content','{"tokens":{"access_token":"fake-documentation-token"}}');
  await a.click('#add-btn');await a.locator('#accounts').getByText('个人工作账号').waitFor();
  await a.click('#open-create');assert.equal(await a.locator('#key-group option').count(),2);
  await a.fill('#key-name','笔记本 Codex');await a.click('#create [type=submit]');
  await a.waitForSelector('#new-key');const k=await a.inputValue('#new-key');
  assert.ok(k.startsWith('sk-demo-'));await a.keyboard.press('Escape');await a.reload();
  await a.waitForSelector('#open-create');assert.ok(!(await a.locator('body').innerText()).includes(k));
  await a.screenshot({path:'user.png',fullPage:true});
  await a.setViewportSize({width:390,height:844});await a.screenshot({path:'mobile.png',fullPage:true});
  assert(await a.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  const out=await page('outsider',390);await out.waitForSelector('#auth-error:not([hidden])');
  assert.equal(await out.isVisible('#open-add'),false);
  assert.deepEqual(errors,[]);console.log('PASS Chromium: login, grant, import, issue key, masked reload, mobile, denied user');
 } finally {await b.close()}
})().catch(e=>{console.error(e.message);process.exit(1)});
