import { findBrowser, temporaryDirectory, reservePort, spawnServer, stopProcess } from '../browser-runtime.mjs';
import { act, assertReadingPosition, checkSuiteControls } from '../browser-controls.mjs';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { createServer as createHTTPServer } from 'node:http';
import { createServer } from 'node:net';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const { chromium } = await import(process.env.TIDINGS_PLAYWRIGHT_PATH
  ? pathToFileURL(process.env.TIDINGS_PLAYWRIGHT_PATH).href : 'playwright');
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const moduleDir = spawnSync('go',['list','-m','-f','{{.Dir}}','github.com/airencracken/comfylib'],{cwd:root,encoding:'utf8'});
assert.equal(moduleDir.status,0,moduleDir.stderr);
const { accountLayout,accountWidths,invitationLayout,invitationWidths,assertInvitationLayout } = await import(pathToFileURL(path.join(moduleDir.stdout.trim(),'ui/uitest/layout.mjs')).href);
const temporary = await temporaryDirectory('tidings');
const password = 'quiet mornings and books';
const passwordFile = path.join(temporary, 'password');
await writeFile(passwordFile, password + '\n', { mode: 0o600 });
const port = await reservePort();
const localOrigin='http://127.0.0.1:'+port;
const env = { ...process.env, TIDINGS_DATA_DIR: path.join(temporary, 'data'), TIDINGS_ADDR: '127.0.0.1:'+port, TIDINGS_BASE_URL: localOrigin, TIDINGS_SECURE_COOKIES: '', TIDINGS_SEARXNG_URL: '', TIDINGS_SEARXNG_ENGINES: '', TIDINGS_BRAVE_API_KEY: '', TIDINGS_KAGI_API_KEY: '', TIDINGS_APPS: '[{"id":"witmoot","url":"https://suite.example.org"}]' };
const binary = path.join(root, 'bin/tidings');
let server, browser, searchServer;
const errors = [];
const observed = new Set();
async function signIn(page, origin, username='host') {
  await page.goto(origin + '/login');
  await act(page.getByLabel('Username', { exact:true }), 'fill', username);
  await act(page.getByLabel('Password', { exact:true }), 'fill', password);
  await Promise.all([page.waitForURL(origin + '/'), page.getByRole('button', { name:'Sign in',exact:true }).click()]);
}
try {
  const owner = spawnSync(binary, ['create-owner','--username','host','--password-file',passwordFile], { env, encoding:'utf8' });
  assert.equal(owner.status, 0, owner.stderr);
  const seeded = spawnSync('python3', ['-c', `
import sqlite3,sys,time
db=sqlite3.connect(sys.argv[1]);now=int(time.time())
db.execute("INSERT INTO feeds(id,url,title,checked) VALUES(1,'https://example.org/test-feed','Local test source',?)",(now,))
db.execute("INSERT INTO subscriptions(user_id,feed_id,category) VALUES(1,1,'AI')")
db.execute("INSERT INTO subscription_tags(user_id,feed_id,tag) VALUES(1,1,'research')")
db.execute("INSERT INTO feeds(id,url,title,checked) VALUES(2,'https://example.org/shared-test-feed','Household test source',?)",(now,))
db.execute("INSERT INTO group_feeds(feed_id,category) VALUES(2,'Infosec')")
db.execute("INSERT INTO household_tags(feed_id,tag) VALUES(2,'security')")
db.execute("INSERT INTO feeds(id,url,title,checked) VALUES(3,'https://example.net/reporting-feed','Independent test publisher',?)",(now,))
db.execute("INSERT INTO subscriptions(user_id,feed_id) VALUES(1,3)")
for i in range(35):
 db.execute("INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(1,?,?,?,?,?)",(str(i),'Test story %02d: understanding our tools'%i,'https://example.org/story/'+str(i),'A closer look at the tools we use, the ideas behind them, and the small discoveries that make everyday work more interesting.',now-i))
db.execute("INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(2,'shared','A shared test story','https://example.org/shared-story','A household browser-test fixture.',?)",(now,))
db.execute("INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(3,'variant','Understanding our tools: test story 00','https://example.net/story/alternate','A second headline about the same story.',?)",(now-60,))
db.execute("UPDATE entries SET body_html=? WHERE id=11", ('<p><a href="https://another-site.org/lenses">A guide to vintage lenses</a></p>',))
db.execute("PRAGMA user_version=9")
db.execute("UPDATE entries SET body_html=? WHERE id=1",('<h2>Useful details</h2><p>An article with a <a href="https://example.org/reference?utm_source=feed&amp;id=4">reference</a>.</p><ul><li>A list item</li></ul><blockquote>A useful quotation.</blockquote><pre><code>  indented code</code></pre><img src="https://example.org/preview.png" alt="A cached illustration"><script>throw new Error("Publisher script ran")</script>',))
db.execute("UPDATE entries SET image_url='https://example.org/preview.png' WHERE id=1")
# A feed summary ends by pointing to the rest of the story.
db.execute("UPDATE entries SET body=body||' Continue reading' WHERE id=1")
import datetime
def day(back): return (datetime.datetime.now(datetime.timezone.utc)-datetime.timedelta(days=back)).strftime('%Y-%m-%d')
def front(source,key,back,title,site,points): db.execute("INSERT INTO frontpage_stories VALUES(?,?,?,?,?,?,?)",(source,key,day(back),title,'https://'+site+'/'+key,site,points))
for back in range(1,361): db.execute("INSERT INTO frontpage_days VALUES('hn',?)",(day(back),))
for source in ('hn','hntoday','lobsters','tildes','bear','pinboard','aldaily','longreads'): db.execute("INSERT INTO frontpage_sources(source,checked) VALUES(?,?)",(source,now))
for back in range(1,8):
 front('hn','90%d1'%back,back,'A story everyone upvoted, number %d'%back,'popular%d.org'%back,1200)
 front('hn','90%d2'%back,back,'Understanding our tools and the ideas behind them, part %d'%back,'workshop%d.org'%back,240)
front('hn','9002',0,'Understanding our tools as the day goes on','workshop0.org',60)
for n,(site,title) in enumerate([('toolnotes.org','Tool notes'),('smallideas.net','Small ideas')]):
 for month in range(6): front('hn','8%d%d'%(n,month),month*30+12,'Discoveries about everyday tools %d'%month,site,300+month)
 db.execute("INSERT INTO frontpage_sites VALUES(?,?,?,?,?)",(site,now,'https://'+site+'/feed.xml',title,'{"terms":[{"word":"tools","weight":0.8},{"word":"ideas","weight":0.5}],"weekly":2,"headlines":["A better workbench"],"stories":12,"profiled":"2026-12-29"}'))
db.commit()
`, path.join(env.TIDINGS_DATA_DIR,'reader.db')], { encoding:'utf8' });
  assert.equal(seeded.status, 0, seeded.stderr);
  const origin = localOrigin;
  server = await spawnServer(binary, ['serve'], { env, health: origin + '/healthz' });
  assert.equal((await fetch(origin + '/healthz')).status,200);
  browser = await chromium.launch({ headless:true, executablePath: await findBrowser({ required: true }) });
  const context = await browser.newContext({ viewport:{width:1440,height:1000} });
  context.on('request',request => observed.add(request.url()));
  const page=await context.newPage();page.on('pageerror',error => errors.push(String(error)));
  for(const icon of ['/favicon.ico','/static/favicon.svg','/static/apple-touch-icon.png']) {
    const response=await context.request.get(origin+icon);
    assert.equal(response.status(),200,`public favicon ${icon}`);
    assert.ok(!response.headers()['set-cookie'],'favicon starts an anonymous session');
  }

  const preview = await page.evaluate(() => {
    const canvas = document.createElement('canvas'); canvas.width=640;canvas.height=360;
    const context=canvas.getContext('2d');context.fillStyle='#dce6cf';context.fillRect(0,0,640,360);
    context.fillStyle='#355c48';context.fillRect(80,60,480,240);context.fillStyle='#fffef9';context.font='36px Georgia';context.fillText('A quieter reading table',135,195);
    return canvas.toDataURL('image/jpeg').split(',')[1];
  });
  const cacheDirectory=path.join(env.TIDINGS_DATA_DIR,'cache','images');await mkdir(cacheDirectory,{recursive:true,mode:0o700});
  await writeFile(path.join(cacheDirectory,createHash('sha256').update('https://example.org/preview.png').digest('hex')+'.jpg'),Buffer.from(preview,'base64'),{mode:0o600});
  await signIn(page,origin);
  // Story pages mark themselves read after a few seconds on screen; keep that
  // off for this reader so timing cannot change later shelf checks. The
  // finished-story checks near the end turn it back on.
  const setAutoRead=async(target,on)=>{
    await target.goto(origin+'/account');
    await target.getByLabel('Mark a story read when I reach its end',{exact:true}).setChecked(on);
    await act(target.getByRole('button',{name:'Save finished-story preference',exact:true}),'click');
  };
  await setAutoRead(page,false);
  await page.goto(origin+'/');
  await checkSuiteControls(page, { apps: true });
  await act(page.getByRole('link',{name:'Discover',exact:true}), 'click');
  assert.equal(await page.getByRole('combobox',{name:'Language',exact:true}).inputValue(), 'English');
  await page.getByLabel('Topic or publisher').fill('photography');
  await act(page.getByRole('button',{name:'Search directory'}),'click');
  const picks = page.locator('[data-finder] input[name=pick]');
  assert.ok(await picks.count() > 6);
  for(let i=0; i<6; i++) await picks.nth(i).check();
  assert.equal(await picks.nth(6).isDisabled(),true);
  await picks.first().uncheck();
  assert.equal(await picks.nth(6).isDisabled(),false);
  assert.equal(await page.locator('[data-finder-count]').innerText(),'5 of 6 selected');
  await page.setViewportSize({width:320,height:850});
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await act(page.getByRole('link',{name:'Discover',exact:true}), 'click');
  await page.getByRole('heading',{name:'Sites your sources cite',exact:true}).waitFor();
  assert.ok(await page.getByRole('heading',{name:'More ways to find sources',exact:true}).isVisible());
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await act(page.getByRole('link',{name:'See all cited sites'}),'click');
  await page.getByRole('heading',{name:'Link radar'}).waitFor();
  await page.getByLabel('Published in').selectOption('30');
  const radarPick=page.getByRole('checkbox',{name:'Select another-site.org'});
  await radarPick.check();
  assert.equal(await page.locator('[data-finder-count]').innerText(),'1 of 6 selected');
  assert.equal(await page.getByRole('button',{name:'Compare feeds'}).isEnabled(),true);
  await act(page.getByRole('button',{name:'Show results'}),'click');
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  // The front pages shelf, and the sites it leads to.
  const shots=process.env.TIDINGS_SCREENSHOT_DIR;
  if(shots) await mkdir(shots,{recursive:true});
  await page.setViewportSize({width:1280,height:900});
  await page.goto(origin+'/');
  assert.equal(await page.getByRole('link',{name:'Front pages',exact:true}).count(),0,'front pages started on');
  await page.goto(origin+'/discover');
  await act(page.getByRole('link',{name:'Turn on front pages',exact:true}),'click');
  await page.getByRole('checkbox',{name:'Read the front pages',exact:true}).check();
  await act(page.getByRole('button',{name:'Save front pages choice',exact:true}),'click');
  await page.getByText('Your choice about front pages was saved.').waitFor();
  if(shots) await page.locator('#front-pages').screenshot({path:path.join(shots,'admin-front-pages.png')});
  await page.goto(origin+'/');
  await act(page.getByRole('link',{name:'Front pages',exact:true}).first(),'click');
  await page.getByRole('heading',{name:'Front pages',exact:true}).waitFor();
  assert.equal(await page.locator('.front-day').count(),7);
  const shelf=await page.locator('main').innerText();
  assert.match(shelf,/A story everyone upvoted, number 1/);
  assert.match(shelf,/Today so far[\s\S]*Understanding our tools as the day goes on/i);
  assert.match(shelf,/The most upvoted stories join once/);
  assert.equal(await page.getByRole('button',{name:'Save for later A story everyone upvoted, number 1',exact:true}).count(),1);
  for(const width of [320,1280]) for(const route of ['/front-pages','/discover/recurring']){
    await page.setViewportSize({width,height:900});
    await page.goto(origin+route);
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),route+' overflows at '+width);
    if(shots) await page.screenshot({path:path.join(shots,route.split('/').pop()+'-'+width+'.png')});
  }
  await page.goto(origin+'/front-pages');
  assert.equal(await page.locator('main').innerText(),shelf,'a chosen day changed on a second visit');
  await page.goto(origin+'/discover/recurring');
  await act(page.getByRole('button',{name:'Not for me Small ideas',exact:true}),'click');
  await page.getByText('Tidings will not suggest that site again.').waitFor();
  assert.equal(await page.locator('.finder-card').count(),1);
  await page.getByText('Sites you turned down (1)').click();
  await act(page.getByRole('button',{name:'Show again smallideas.net',exact:true}),'click');
  await page.getByText('Tidings can suggest that site again.').waitFor();
  assert.equal(await page.locator('.finder-card').count(),2);
  await page.getByRole('checkbox',{name:'Select Tool notes',exact:true}).check();
  assert.equal(await page.locator('[data-finder-count]').innerText(),'1 of 6 selected');
  await page.setViewportSize({width:320,height:850});
  await page.goto(origin+'/discover');
  await page.getByRole('heading',{name:'Sites that keep coming up',exact:true}).waitFor();
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await page.locator('.finder-sites summary').click();
  // A card's own button works with nothing ticked; the shared ones do not.
  assert.equal(await page.locator('[data-finder] button[name=only]').first().isEnabled(),true);
  assert.equal(await page.getByRole('button',{name:'Try for two weeks'}).isEnabled(),false);
  await page.locator('[data-finder] input[name=pick]').first().check();
  assert.equal(await page.getByRole('button',{name:'Try for two weeks'}).isEnabled(),true);
  await page.getByRole('heading',{name:'See who a site reads',exact:true}).waitFor();
  assert.ok(await page.getByLabel('Website',{exact:true}).isVisible());
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  // Keep one trial, and follow again after another has ended.
  const trials=spawnSync('python3',['-c',`
import sqlite3,sys,time
db=sqlite3.connect(sys.argv[1],timeout=10);now=int(time.time())
db.execute("INSERT INTO source_trials(user_id,feed_id,ends) VALUES(1,3,?)",(now+86400,))
db.execute("INSERT INTO feeds(id,url,title,checked,next_check,gone) VALUES(90,'https://example.net/tried-feed','A source tried for two weeks',?,?,1)",(now,now+86400))
db.execute("INSERT INTO source_trials(user_id,feed_id,ends,ended) VALUES(1,90,?,1)",(now-60,))
db.commit()
`,path.join(env.TIDINGS_DATA_DIR,'reader.db')],{encoding:'utf8'});
  assert.equal(trials.status,0,trials.stderr);
  await page.goto(origin+'/');
  await page.getByRole('heading',{name:'A trial is about to end',exact:true}).waitFor();
  assert.ok(await page.getByRole('button',{name:'Unfollow now Independent test publisher'}).isVisible());
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  if(process.env.TIDINGS_SCREENSHOT_DIR) { await mkdir(process.env.TIDINGS_SCREENSHOT_DIR,{recursive:true}); await page.locator('.trials-ending').screenshot({path:path.join(process.env.TIDINGS_SCREENSHOT_DIR,'reminder-320.png')}); }
  await page.goto(origin+'/sources');
  await page.getByRole('heading',{name:'Trials that ended',exact:true}).waitFor();
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  if(process.env.TIDINGS_SCREENSHOT_DIR) {
    await mkdir(process.env.TIDINGS_SCREENSHOT_DIR,{recursive:true});
    await page.locator('#your-sources').screenshot({path:path.join(process.env.TIDINGS_SCREENSHOT_DIR,'trials-320.png')});
  }
  await act(page.getByRole('button',{name:'Keep Independent test publisher'}),'click');
  assert.equal(await page.getByText('On trial until').count(),0);
  assert.ok(await page.getByText('You now follow this source for good.').isVisible());
  await page.goto(origin+'/discover');
  await page.locator('h1').scrollIntoViewIfNeeded();
  await page.setViewportSize({width:1440,height:1000});
  await page.goto(origin+'/');
  // Coverage of one story from two publishers is one stacked card that
  // lists the other publisher's headline without expanding anything.
  const stack=page.locator('.story-stack');
  assert.equal(await stack.count(),1);
  assert.equal(await stack.getAttribute('data-stack'),'1');
  assert.notEqual(await stack.evaluate(card=>getComputedStyle(card).boxShadow),'none');
  assert.equal(await stack.locator('.story-coverage-count').innerText(),'2 sources');
  const versions=stack.getByRole('region',{name:'Other coverage of this story'});
  const alternate=versions.getByRole('link',{name:'Understanding our tools: test story 00',exact:true});
  assert.ok(await alternate.isVisible());
  assert.ok(await versions.getByText('Independent test publisher').isVisible());
  await act(alternate,'click');
  assert.ok(await page.getByRole('heading',{name:'Understanding our tools: test story 00',exact:true}).isVisible());
  await page.goto(origin+'/');
  const spacing = page.locator('[data-density-controls]');
  const layout = page.locator('.display-settings > summary');
  assert.equal(await spacing.isVisible(), false);
  await layout.click();
  await act(spacing.locator('[data-density-choice="compact"]'), 'click');
  assert.equal(await page.locator('html').getAttribute('data-density'), 'compact');
  await page.reload();
  assert.equal(await page.locator('html').getAttribute('data-density'), 'compact');
  assert.equal(await spacing.locator('[data-density-choice="compact"]').getAttribute('aria-pressed'), 'true');
  await layout.click();
  await act(spacing.locator('[data-density-choice="comfortable"]'), 'click');
  const viewport = page.viewportSize();
  await page.setViewportSize({width:1920,height:viewport.height});
  const saveWidth = async value => {
    if (!await page.getByLabel('Page width', {exact:true}).isVisible()) await layout.click();
    await page.getByLabel('Page width', {exact:true}).selectOption(value);
    await act(page.getByRole('button',{name:'Save page width',exact:true}), 'click');
    await page.locator('html[data-page-width="'+value+'"]').waitFor();
  };
  const mainWidth = async () => (await page.locator('#main').boundingBox()).width;
  // The story page follows the width chosen on the shelves: standard keeps a
  // narrow reading column, wide and full width fill the page like the shelves.
  const storyWidth = async () => {
    await act(page.locator('[data-story-open]').first(),'click');
    await page.locator('.reading-paper').waitFor();
    const paper = (await page.locator('.reading-paper').boundingBox()).width;
    const main = await mainWidth();
    await page.goBack();
    await page.locator('[data-story-open]').first().waitFor();
    return {paper, main};
  };
  assert.equal(await mainWidth(),1200);
  assert.equal((await storyWidth()).paper,800);
  await saveWidth('wide');
  assert.equal(await mainWidth(),1800);
  let story = await storyWidth();
  assert.equal(story.main,1800);
  assert.equal(story.paper,1800-64);
  await saveWidth('full');
  assert.ok(await mainWidth() > 1800);
  story = await storyWidth();
  assert.equal(story.paper,story.main-64);
  await saveWidth('standard');
  assert.equal((await storyWidth()).paper,800);
  await page.goto(origin+'/');
  await page.setViewportSize({width:320,height:780});
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  await page.setViewportSize(viewport);
  await saveWidth('standard');
  const administration = page.getByRole('navigation', { name: 'Main navigation', exact: true }).getByRole('link', { name: 'Admin', exact: true });
  assert.equal(await administration.isVisible(), true);
  await act(administration, 'click');
  await page.getByRole('heading', { name: 'Admin settings', exact: true }).waitFor();
  for (const name of ['Suggested sources', 'Feed images', 'Feed fetching', 'Household members', 'Instance backups']) {
    assert.equal(await page.getByRole('heading', { name, exact: true }).isVisible(), true);
  }
  assert.ok(await page.locator('input[name="category"]:checked').count() >= 42);
  await act(page.getByRole('button', { name: 'Save suggested categories', exact: true }), 'click');
  assert.equal(new URL(page.url()).pathname, '/admin');
  await page.goto(origin + '/');

  assert.equal(await page.locator('link[rel="icon"][type="image/svg+xml"]').getAttribute('href'),'/static/favicon.svg?v=town-crier');
  assert.equal(await page.locator('link[rel="apple-touch-icon"]').getAttribute('href'),'/static/apple-touch-icon.png?v=town-crier');
  await page.evaluate(async()=>{const icon=new Image();icon.src='/static/favicon.svg?v=town-crier';await icon.decode();const canvas=document.createElement('canvas');canvas.width=32;canvas.height=32;const context=canvas.getContext('2d');context.drawImage(icon,0,0,32,32);const pixels=context.getImageData(0,0,32,32).data;if(!pixels.some((value,index)=>index%4===3&&value>200))throw new Error('Mascot favicon did not render under the content security policy');});
  assert.ok(await page.locator('.brand-mark').evaluate(image=>image.tagName==='IMG'&&image.complete&&image.naturalWidth>0));

  // A saved theme must be applied before the body is parsed, even when the
  // operating-system preference is the opposite and script delivery is slow.
  for (const [saved,system] of [['dark','light'],['light','dark']]) {
    const firstPaintContext=await browser.newContext({colorScheme:system});
    await firstPaintContext.addInitScript(value=>{
      localStorage.setItem('tidings-theme',value);
      new MutationObserver((_,observer)=>{
        if(document.body){window.firstBodyTheme=document.documentElement.dataset.theme;observer.disconnect();}
      }).observe(document,{childList:true,subtree:true});
    },saved);
    const firstPaint=await firstPaintContext.newPage();
    await firstPaint.route('**/static/comfyware/theme.js',async route=>{await new Promise(resolve=>setTimeout(resolve,150));await route.continue();});
    for(const route of ['/login','/join','/login']) {
      await firstPaint.goto(origin+route);
      assert.equal(await firstPaint.evaluate(()=>window.firstBodyTheme),saved,'theme changed after body parsing on '+route);
      assert.equal(await firstPaint.locator('html').getAttribute('data-theme'),saved);
    }
    await firstPaintContext.close();
  }
  // Fetch progress stays off the reading table and articles unless the reader asked for it.
  assert.equal(await page.locator('[data-fetch-status]').count(),0);
  assert.equal(await page.locator('details.filter-disclosure').evaluate(disclosure=>disclosure.open),false);
  const source = page.locator('.story-meta a[href^="/source/"]').first();
  const sourcePath = await source.getAttribute('href');
  await act(source, 'click');
  assert.equal(new URL(page.url()).pathname,sourcePath);
  assert.ok(await page.getByRole('button',{name:'Unfollow source',exact:true}).isVisible());
  assert.ok(await page.getByRole('link',{name:'Source rules',exact:true}).isVisible());
  assert.ok(await page.getByLabel('Tags, separated by commas').isVisible());
  await act(page.getByRole('link',{name:'View stories',exact:true}),'click');
  assert.equal(new URL(page.url()).searchParams.get('feed'),sourcePath.split('/').pop());
  await page.goto(origin+'/sources');
  await act(page.getByRole('link', {name:'Mute phrases', exact:true}).first(), 'click');
  await act(page.getByLabel('Phrases to mute, one per line'), 'fill', 'automatic transmission\ndual clutch');
  await act(page.getByRole('button', {name:'Save source rules', exact:true}), 'click');
  await page.getByText('Muted phrases saved.', {exact:true}).waitFor();
  assert.equal(await page.getByLabel('Phrases to mute, one per line').inputValue(), 'automatic transmission\ndual clutch');
  await act(page.getByLabel('Phrases to keep, one per line'), 'fill', 'an unseen test phrase');
  await act(page.getByRole('button', {name:'Preview rules', exact:true}), 'click');
  await page.getByRole('heading', {name:'Preview of recent stories', exact:true}).waitFor();
  assert.ok(await page.getByText('Unclear', {exact:true}).count() > 0);
  await act(page.getByLabel('Phrases to keep, one per line'), 'fill', '');
  await act(page.getByLabel('Phrases to mute, one per line'), 'fill', '');
  await act(page.getByRole('button', {name:'Save source rules', exact:true}), 'click');
  await page.getByText('Muted phrases saved.', {exact:true}).waitFor();
  await page.goto(origin+'/sources');
  assert.ok(await page.locator('[data-fetch-status]').isVisible());
  const statusResponse=await context.request.get(origin+'/api/v1/fetch-status');assert.equal(statusResponse.status(),200);
  assert.ok((await statusResponse.json()).next_check.startsWith('Next automatic check'));
  const initialCheck=Number(await page.locator('[data-fetch-status]').getAttribute('data-checked'));
  let fetchStage=0;
  await page.route('**/api/v1/fetch-status',route => route.fulfill({json:{state:['queued','fetching','idle'][Math.min(fetchStage++,2)],message:['Your sources are queued for fetching.','Fetching your sources.','Feeds checked just now.'][Math.min(fetchStage-1,2)],detail:'',checked:initialCheck+1,next_check:'Next automatic check in 30 minutes.'}}));
  await page.reload();
  await page.getByText('Your sources are queued for fetching.',{exact:true}).waitFor();
  await page.getByText('Fetching your sources.',{exact:true}).waitFor();
  await page.getByText('Feeds checked just now.',{exact:true}).waitFor();
  assert.ok(await page.getByRole('link',{name:'Show updated stories',exact:true}).isVisible());
  await page.unroute('**/api/v1/fetch-status');
  await page.goto(origin+'/admin');
  assert.equal(await page.getByLabel('Show feed images',{exact:true}).isChecked(),false);
  await page.getByLabel('Show feed images',{exact:true}).check();await act(page.getByRole('button',{name:'Save image settings',exact:true}), 'click');
  await page.goto(origin+'/');
  await page.locator('[data-feed-image]').first().evaluate(image=>image.decode());
  assert.equal((await context.request.get(origin+'/story/1/image')).status(),200);
  await page.goto(origin+'/story/1');assert.equal(await page.locator('.story-hero img').count(),0,'the lead image already opens the story body, so no hero repeats it');
  assert.equal(await page.locator('.reader-body h2').textContent(),'Useful details');
  assert.equal(await page.locator('.reader-body pre code').textContent(),'  indented code');
  assert.equal(await page.locator('.reader-body a').getAttribute('href'),'https://example.org/reference?id=4');
  await page.locator('.reader-body img').evaluate(image=>image.decode());
  assert.ok((await page.locator('.reader-body img').getAttribute('src')).startsWith('/story/1/image/'));
  assert.equal(await page.locator('.reader-body script').count(),0);
  assert.ok(!(await page.locator('body').innerText()).includes('The text supplied by this feed'));
  await page.goto(origin+'/admin');await page.getByLabel('Show feed images',{exact:true}).uncheck();await act(page.getByRole('button',{name:'Save image settings',exact:true}), 'click');
  assert.equal((await context.request.get(origin+'/story/1/image')).status(),404);
  await page.goto(origin+'/story/1');assert.equal(await page.locator('.reader-body img').count(),0);
  assert.equal(await page.locator('[data-fetch-status]').count(),0);
  assert.equal(await page.locator('.reading-paper header a.button').count(),0);
  // A feed summary offers the fetch in the header and again where its text ends.
  assert.equal(await page.locator('.reading-paper header').getByRole('button',{name:'Get full story',exact:true}).count(),1);
  assert.equal(await page.locator('.story-partial').getByRole('button',{name:'Get full story',exact:true}).count(),1);
  assert.equal(await page.getByRole('heading',{name:'This is the feed’s summary',exact:true}).count(),1);
  await page.goto(origin+'/');
  assert.equal(await page.locator('.story-row').count(),30);
  await act(page.getByRole('link',{name:'Next page',exact:true}), 'click');
  assert.equal(await page.locator('.story-row').count(),5);
  await page.goto(origin+'/');
  await act(page.locator('.story-row').first().getByRole('button',{name:'Save for later',exact:true}), 'click');
  await act(page.getByRole('link',{name:'Saved for later',exact:true}), 'click');
  assert.equal(await page.locator('.story-row').count(),1);
  for (const javaScriptEnabled of [true,false]) {
    const packContext = await browser.newContext({storageState:await context.storageState(),javaScriptEnabled});
    const packPage = await packContext.newPage();
    await packPage.goto(origin+'/?view=saved');
    await packPage.getByText('Download a reading pack',{exact:true}).click();
    await packPage.locator('input[name="story"]').check();
    const downloadEvent = packPage.waitForEvent('download');
    await packPage.getByRole('button',{name:'Download EPUB',exact:true}).click();
    const download = await downloadEvent;
    assert.equal(download.suggestedFilename(),'tidings-reading-pack.epub');
    const book = await readFile(await download.path());
    assert.equal(book.subarray(30,58).toString(),'mimetypeapplication/epub+zip');
    await packContext.close();
  }
  await act(page.locator('.story-row h2 a').first(), 'click');
  const storyBeforeFollowing = page.url();
  assert.equal(await page.getByRole('button',{name:'Follow updates',exact:true}).isVisible(),false);
  await page.locator('.story-more > summary').click();
  await page.getByRole('button',{name:'Follow updates',exact:true}).click();
  await page.waitForURL(/\/following\/\d+$/);
  await page.getByText('Original story',{exact:true}).waitFor();
  await page.getByRole('link',{name:'All followed stories',exact:true}).click();
  await page.getByText('No new articles',{exact:false}).waitFor();
  await page.goto(storyBeforeFollowing);
  await act(page.getByRole('link',{name:'View followed story',exact:true}), 'click');
  await act(page.getByRole('button',{name:'Stop following',exact:true}), 'click');
  await page.getByText('Open a story and choose',{exact:false}).waitFor();
  await page.getByRole('textbox',{name:'Name',exact:true}).fill('Wren Institute');
  await act(page.getByRole('button',{name:'Follow',exact:true}), 'click');
  await page.waitForURL(/\/following\/names\/\d+$/);
  await page.getByRole('heading',{name:'Wren Institute',exact:true}).waitFor();
  await page.getByRole('link',{name:'Everything you follow',exact:true}).click();
  await act(page.getByRole('link',{name:'Wren Institute',exact:true}), 'click');
  await act(page.getByRole('button',{name:'Stop following',exact:true}), 'click');
  await page.getByText('Follow a name here',{exact:false}).waitFor();
  await page.goto(storyBeforeFollowing);
  await act(page.getByRole('button',{name:'Mark read and return',exact:true}), 'click');
  assert.equal(new URL(page.url()).searchParams.get('view'),'saved');
  assert.equal(await page.locator('article#reading-position.is-read').count(),1);
  await act(page.getByRole('navigation',{name:'Main navigation'}).getByRole('link',{name:'Search',exact:true}), 'click');
  await act(page.getByRole('searchbox',{name:'Search stories'}), 'fill', 'local story 00');
  await page.getByLabel('Reading status', { exact: true }).selectOption('read');
  await act(page.getByRole('button',{name:'Search',exact:true}), 'click');
  assert.equal(await page.locator('.story-row.is-read').count(),1);
  await act(page.locator('.story-row h2 a').first(), 'click');
  await act(page.getByRole('link',{name:/back to/i}).first(), 'click');
  assert.equal(new URL(page.url()).searchParams.get('view'),'search');
  assert.equal(new URL(page.url()).searchParams.get('q'),'local story 00');
  assert.equal(new URL(page.url()).searchParams.get('status'),'read');
  assert.equal(await page.getByLabel('Reading status', { exact: true }).inputValue(), 'read');
  await page.getByLabel('Reading status', { exact: true }).selectOption('unread');
  await act(page.getByRole('button',{name:'Search',exact:true}), 'click');
  await page.getByRole('heading',{name:'No stories match your search',exact:true}).waitFor();
  await page.goto(origin + '/account#reading-preferences');
  await act(page.getByRole('link', { name: 'Connect your reading shelf to Overlook', exact: true }), 'click');
  await act(page.getByLabel('Your current password', { exact: true }), 'fill', password);
  await act(page.getByRole('button', { name: 'Create reading token', exact: true }), 'click');
  const readingToken = await page.getByLabel('New reading token', { exact: true }).inputValue();
  assert.match(readingToken, /^tds_[a-f0-9]{64}$/);
  const readShelf = () => context.request.get(origin + '/api/v1/reading-shelf?shelf=saved&limit=2', {
    headers: { Authorization: `Bearer ${readingToken}` },
  });
  const savedReading = await readShelf();
  assert.equal(savedReading.status(), 200);
  assert.equal((await savedReading.json()).stories.length, 1);
  await page.goto(origin + '/account/reading-token');
  assert.equal(await page.getByLabel('New reading token', { exact: true }).count(), 0);
  await act(page.getByRole('button', { name: 'Revoke reading token', exact: true }), 'click');
  await page.getByText('Reading token revoked.', { exact: true }).waitFor();
  assert.equal((await readShelf()).status(), 401);

  // Topic mutes apply to shelves while the source and direct search stay available.
  await page.setViewportSize({width:390,height:850});
  await page.goto(origin+'/?view=interests#muted-topics'); // the old address
  assert.equal(new URL(page.url()).pathname,'/worth-a-look');
  await page.getByLabel('Topic',{exact:true}).fill('test story');
  await act(page.getByRole('button',{name:'Mute topic',exact:true}), 'click');
  assert.ok(await page.getByRole('button',{name:'Unmute test story',exact:true}).isVisible());
  assert.ok(await page.locator('#muted-topics').evaluate(section=>section.scrollWidth<=section.clientWidth));
  // Hiding stories that seem to be about it is off until someone asks.
  assert.equal(await page.getByRole('button',{name:/^Only hide stories that name/}).count(),0);
  await act(page.getByRole('button',{name:'Also hide stories that seem to be about test story',exact:true}), 'click');
  assert.ok(await page.getByRole('button',{name:'Only hide stories that name test story',exact:true}).isVisible());
  assert.ok(await page.locator('#muted-topics').evaluate(section=>section.scrollWidth<=section.clientWidth));
  await page.getByRole('link',{name:'look over what it hid'}).click();
  assert.equal(new URL(page.url()).pathname,'/interests/hidden');
  assert.ok(await page.getByRole('heading',{name:'Stories hidden by topic',exact:true}).isVisible());
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await page.goto(origin+'/?view=unread&feed=1');
  assert.equal(await page.locator('.story-row').count(),0);
  await page.goto(origin+'/?view=search&q=test+story+00');
  assert.equal(await page.locator('.story-row').count(),1);
  await page.goto(origin+'/worth-a-look');
  await act(page.getByRole('button',{name:'Unmute test story',exact:true}), 'click');
  await page.goto(origin+'/?view=unread&feed=1');
  assert.equal(await page.locator('.story-row').count(),30);
  await page.setViewportSize({width:1440,height:1000});

  await act(page.getByRole('link',{name:'Feed groups',exact:true}), 'click');
  await act(page.getByLabel('Name',{exact:true}), 'fill', 'AI research');
  await act(page.getByLabel('How it gathers feeds'), 'selectOption', 'tag');
  await act(page.getByLabel('Tag to match, for a tag-based group'), 'fill', 'research');
  await act(page.getByRole('button',{name:'Create feed group',exact:true}), 'click');
  await act(page.getByRole('link',{name:'Read this group',exact:true}), 'click');
  assert.equal(await page.locator('.story-row').count(),30);
  await act(page.getByRole('link',{name:'Your account',exact:true}), 'click');
  assert.equal(await page.getByLabel('Follow the household table').isChecked(),false);
  await page.getByLabel('Follow the household table').check();
  await act(page.getByRole('button',{name:'Save your choice',exact:true}), 'click');
  await page.goto(origin+'/?view=group');
  assert.equal(await page.getByRole('heading',{name:'A shared test story',exact:true}).count(),1);

  // Browse a large default directory and choose which categories members see.
  await page.goto(origin+'/sources');
  assert.ok(await page.locator('.catalog-discover').getByRole('link',{name:'Discover',exact:true}).isVisible());
  const subscriptionFilter = page.getByLabel('Filter subscriptions');
  await subscriptionFilter.fill('no-such-source-unique');
  assert.equal(await page.locator('#your-sources .source-row:visible').count(), 0);
  await page.locator('[data-source-clear]').click();
  assert.ok(await page.locator('#your-sources .source-row:visible').count() > 0);
  const starter = page.locator('details.starter').filter({hasText:'ServeTheHome'});
  await starter.locator('summary').click();
  assert.equal(await starter.locator('[name=pick]:checked').count(),4);
  await page.setViewportSize({width:320,height:850});
  assert.ok(await starter.evaluate(el=>el.scrollWidth<=el.clientWidth));
  await page.setViewportSize({width:1440,height:1000});
  await act(page.getByRole('link',{name:/^East Asia .* sources$/}), 'click');
  assert.ok(await page.getByRole('heading',{name:'SoraNews24 (formerly RocketNews24)',exact:true}).isVisible());
  assert.ok(await page.getByRole('button',{name:'Preview SoraNews24 (formerly RocketNews24)',exact:true}).isVisible());
  await page.setViewportSize({width:390,height:850});
  assert.ok(await page.locator('#suggested-sources').evaluate(section => section.scrollWidth <= section.clientWidth));
  await page.setViewportSize({width:1440,height:1000});
  await page.getByLabel('Language',{exact:true}).selectOption('Japanese');
  await page.getByLabel('Hide followed',{exact:true}).check();
  await act(page.getByRole('button',{name:'Find sources',exact:true}), 'click');
  assert.ok(await page.getByRole('heading',{name:'RocketNews24 Japan',exact:true}).isVisible());
  assert.equal(await page.getByRole('heading',{name:'SoraNews24 (formerly RocketNews24)',exact:true}).count(),0);
  await page.goto(origin+'/sources');
  assert.ok(await page.locator('.catalog-topics').isVisible());
  await act(page.getByRole('link',{name:/^Newsletters .* sources$/}), 'click');
  const catalogSearch = page.getByLabel('Search suggested sources',{exact:true});
  await catalogSearch.fill('nam wee');
  await page.getByRole('heading',{name:'Vietnam Weekly',exact:true}).waitFor();
  assert.equal(await page.locator('.catalog-card').count(),1);
  assert.equal(new URL(page.url()).searchParams.get('catalog_q'),'nam wee');
  assert.equal(await catalogSearch.evaluate(input => input === document.activeElement),true);
  await catalogSearch.clear();
  await page.waitForURL(url => !url.searchParams.has('catalog_q'));
  assert.ok(await page.locator('.catalog-card').count() > 1);
  await page.goto(origin+'/sources');
  await act(page.getByRole('link',{name:/^Local News .* sources$/}), 'click');
  const country = page.getByLabel('Country or territory',{exact:true});
  assert.equal(await country.inputValue(),'');
  assert.equal(await page.locator('.catalog-card').count(),0);
  await page.setViewportSize({width:320,height:850});
  await country.selectOption('France');
  await act(page.getByRole('button',{name:'Find sources',exact:true}), 'click');
  assert.equal(await country.inputValue(),'France');
  assert.ok(await page.getByText('Marseille · France',{exact:true}).isVisible());
  assert.equal(await page.getByRole('heading',{name:'CalMatters',exact:true}).count(),0);
  assert.ok(await page.locator('#suggested-sources').evaluate(section => section.scrollWidth <= section.clientWidth));
  await act(page.getByRole('link',{name:'Add a source',exact:true}), 'click');
  assert.equal(new URL(page.url()).hash,'#add-source');
  await page.setViewportSize({width:1440,height:1000});
  await page.goto(origin+'/admin');
  for(const box of await page.locator('input[name="category"]').all()) await box.uncheck();
  for(const category of ['Tech','Science']) await page.locator(`input[name="category"][value="${category}"]`).check();
  await act(page.getByRole('button',{name:'Save suggested categories',exact:true}), 'click');
  await page.goto(origin+'/sources');
  assert.equal(await page.locator('.catalog-topic').count(),2);
  await act(page.getByRole('link',{name:/^Science .* sources$/}), 'click');
  assert.ok(await page.locator('.catalog-card').count()>0);
  assert.equal(await page.getByRole('heading',{name:'Simon Willison',exact:true}).count(),0);
  await page.goto(origin+'/');
  await act(page.getByRole('link',{name:'Worth a look',exact:true}), 'click');
  assert.equal(await page.locator('.recommendation-reason').count(),0);
  await page.goto(origin+'/story/2');
  await page.goto(origin+'/worth-a-look');
  assert.match(await page.locator('.recommendation-reason').first().innerText(), /like stories you opened or saved/);
  await page.getByLabel('Interest',{exact:true}).fill('understanding our tools');
  await act(page.getByRole('button',{name:'Add interest',exact:true}), 'click');
  assert.equal(new URL(page.url()).hash,'#saved-interests');
  assert.equal(await page.getByRole('heading',{name:'Worth a look',exact:true}).count(),1);
  assert.match(await page.locator('.recommendation-reason').first().innerText(), /Mentions “understanding our tools”/);
  const worthALook = await page.locator('.look-story').count();
  assert.ok(worthALook > 0 && worthALook <= 12);
  assert.equal(await page.getByRole('link',{name:'Next page',exact:true}).count(),0);
  // Less like this says what it did, can be undone, and marks nothing read.
  const unreadStories = async () => { await page.goto(origin+'/?view=unread&feed=1'); return page.locator('.story-row').count(); };
  const unreadBefore = await unreadStories();
  for (const width of [375,1280]) {
    await page.setViewportSize({width,height:900});
    await page.goto(origin+'/worth-a-look');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth));
    const turnedDown = await page.locator('.look-story h2 a').first().innerText();
    await act(page.getByRole('button',{name:'Less like this '+turnedDown,exact:true}), 'click');
    assert.ok((await page.locator('.look-did').innerText()).includes(turnedDown));
    assert.equal(await page.locator('.look-story h2 a').filter({hasText:turnedDown}).count(),0);
    await page.goto(origin+'/worth-a-look/choices');
    assert.equal(await page.locator('.look-choices li').count(),1);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth));
    await act(page.getByRole('button',{name:'Undo '+turnedDown,exact:true}), 'click');
    assert.equal(await page.locator('.look-choices li').count(),0);
    await page.goto(origin+'/worth-a-look');
    assert.equal(await page.locator('.look-story').count(),worthALook);
  }
  assert.equal(await unreadStories(),unreadBefore);
  await page.setViewportSize({width:1440,height:1000});
  await page.goto(origin+'/?view=all&feed=1');
  const shelfStories = page.locator('.story-row h2 a');
  const firstShelfStory = await shelfStories.first().getAttribute('href');
  const secondShelfStory = await shelfStories.nth(1).getAttribute('href');
  await act(shelfStories.first(), 'click');
  await act(page.getByRole('link', { name: 'Next story', exact: true }), 'click');
  assert.equal(new URL(page.url()).pathname, new URL(secondShelfStory, origin).pathname);
  await act(page.getByRole('link', { name: 'Previous story', exact: true }), 'click');
  assert.equal(new URL(page.url()).pathname, new URL(firstShelfStory, origin).pathname);
  await act(page.getByRole('link', { name: 'Next story', exact: true }), 'click');
  await act(page.getByRole('link', { name: 'Back to your reading table', exact: true }), 'click');
  assert.equal(await page.locator('#reading-position h2 a').getAttribute('href'), secondShelfStory);
  await page.goto(origin+'/account#reading-preferences');
  const fullStoryPreference = page.getByRole('checkbox', { name:'Fetch the full story when I open one' });
  assert.equal(await fullStoryPreference.isChecked(), false);
  await fullStoryPreference.check();
  await act(page.getByRole('button',{name:'Save full-story preference',exact:true}), 'click');
  await page.goto(origin+'/');
  assert.ok(await page.getByRole('link',{name:'Read here',exact:true}).count()>0);
  await page.goto(origin+'/account#reading-preferences');
  await fullStoryPreference.uncheck();
  await act(page.getByRole('button',{name:'Save full-story preference',exact:true}), 'click');
  await page.goto(origin+'/account/invitations');
  for(const theme of ['light','dark']) {
    await act(page.getByLabel('Color theme',{exact:true}), 'selectOption', theme);
    for(const width of invitationWidths) {
      await page.setViewportSize({width,height:1000});
      assertInvitationLayout(await page.evaluate(invitationLayout),width,theme+' invitations');
    }
  }
  await page.setViewportSize({width:1440,height:1000});

  // An invitation is redeemed in a genuinely separate browser context.
  await page.goto(origin+'/account/invitations');
  await act(page.getByRole('button',{name:'Create an invitation',exact:true}), 'click');
  const invitation = await page.locator('#invitation').inputValue();
  const newcomer=await browser.newContext();
  const member=await newcomer.newPage();
  assert.ok(invitation.startsWith(origin+"/join?code="));
  await member.goto(invitation);
  await act(member.getByLabel('Choose a username'), 'fill', 'alice');
  await act(member.getByLabel('Choose a password'), 'fill', password);
  await act(member.getByRole('button',{name:'Create your account',exact:true}), 'click');
  await signIn(member,origin,'alice');
  assert.equal(await member.locator('.story-row').count(),0);
  await member.goto(origin+'/?view=saved');
  assert.equal(await member.locator('.story-row').count(),0);
  await member.goto(origin+'/account');
  assert.equal(await member.getByLabel('Follow the household table').isChecked(),false);
  await member.getByLabel('Follow the household table').check();
  await act(member.getByRole('button',{name:'Save your choice',exact:true}), 'click');
  await member.goto(origin+'/?view=group');
  assert.equal(await member.locator('.story-row').count(),1);
  await act(member.locator('.story-row').getByRole('button',{name:'Mark read',exact:true}), 'click');
  await page.goto(origin+'/?view=group');
  assert.equal(await page.getByRole('button',{name:'Mark read',exact:true}).count(),1);

  // Pass a story along: the recipient reads that story without following its source.
  // Topics can be corrected without a script, and the choice shows at once.
  await page.goto(origin+'/story/3');
  await page.locator('#topics summary').click();
  for(const box of await page.locator('#topics input[type=checkbox]:checked').all()) await box.uncheck();
  await page.locator('#topics').getByLabel('Science',{exact:true}).check();
  await Promise.all([page.waitForURL(/\/story\/3/),page.locator('#topics').getByRole('button',{name:'Save topics'}).click()]);
  await page.getByText('(your choice)').waitFor();
  assert.match(await page.locator('#topics > p').innerText(),/^Topics: Science/);
  await page.goto(origin+'/story/3');
  await act(page.getByLabel('alice',{exact:true}), 'check');
  await act(page.getByLabel('A short note (optional)',{exact:true}), 'fill', 'For your Sunday <b>coffee</b>');
  await act(page.getByRole('button',{name:'Send story',exact:true}), 'click');
  assert.ok(await page.getByText('Sent. It will wait on their From your people shelf.',{exact:true}).isVisible());
  await member.goto(origin+'/');
  await act(member.getByRole('link',{name:'From your people (new)',exact:true}), 'click');
  const sharedRow=member.locator('.shared-list li').first();
  assert.ok(await sharedRow.getByText('For your Sunday <b>coffee</b>',{exact:true}).isVisible());
  assert.match(await sharedRow.locator('.eyebrow').textContent(),/^From host/);
  await act(sharedRow.getByRole('link',{name:'Test story 02: understanding our tools',exact:true}), 'click');
  assert.ok(await member.getByRole('heading',{name:'Test story 02: understanding our tools',exact:true}).isVisible());
  assert.equal(await member.getByRole('button',{name:'Follow updates',exact:true}).count(),0);
  assert.equal((await member.request.get(origin+'/story/4')).status(),404);
  await act(member.getByRole('link',{name:'Back to From your people',exact:true}), 'click');
  await page.goto(origin+'/shared/sent');
  assert.match(await page.locator('.shared-list li .eyebrow').first().textContent(),/Opened$/);
  assert.equal(await page.getByRole('button',{name:/^Withdraw/}).count(),0);
  await act(member.getByRole('button',{name:'Dismiss Test story 02: understanding our tools from this shelf',exact:true}), 'click');
  assert.ok(await member.getByRole('heading',{name:'Nothing waiting',exact:true}).isVisible());


  const exported=await context.request.get(origin+'/api/v1/export');
  const data=await exported.json();
  assert.equal(data.username,'host');assert.equal(data.version,1);assert.equal(data.stories.length,1);assert.equal(data.feed_groups[0].name,'AI research');
  await member.goto(origin+'/account');
  await act(member.getByLabel('Tidings JSON file, up to 16 MiB'), 'setInputFiles', {name:'tidings.json',mimeType:'application/json',buffer:Buffer.from(JSON.stringify(data))});
  await member.getByLabel('Merge this file into my personal reading data').check();
  await act(member.getByRole('button',{name:'Merge reading data',exact:true}), 'click');
  await member.goto(origin+'/?view=saved');
  assert.equal(await member.locator('.story-row').count(),1);

  for (const javaScriptEnabled of [true, false]) {
    const readingContext = await browser.newContext({
      storageState: await context.storageState(), javaScriptEnabled, viewport: {width: 390, height: 600},
    });
    try {
      const reader = await readingContext.newPage();
      await reader.goto(origin + '/?view=unread&feed=1');
      await reader.getByRole('link', {name: 'Next page', exact: true}).click();
      const list = new URL(reader.url());
      assert.equal(list.searchParams.get('page'), '1');
      const cards = reader.locator('.story-row');
      const headline = cards.nth(2).locator('h2 a');
      const title = await headline.innerText();
      const nextTitle = await cards.nth(3).locator('h2 a').innerText();
      const storyPath = new URL(await headline.getAttribute('href'), origin).pathname;
      await headline.evaluate(link => link.scrollIntoView({block: 'center'}));
      const scroll = await reader.evaluate(() => scrollY);
      assert.ok(scroll > 400);
      await headline.click();
      await reader.getByRole('heading', {name: title, exact: true}).waitFor();
      await reader.goBack();
      await reader.waitForFunction(y => Math.abs(scrollY - y) < 8, scroll);
      assert.equal(reader.url(), list.href);

      async function checkResume(expectedHeadline) {
        const returned = new URL(reader.url());
        returned.searchParams.delete('resume');
        returned.hash = '';
        assert.equal(returned.href, list.href, 'reading action lost the page cursor or filter');
        assert.equal(new URL(reader.url()).hash, '#reading-position');
        const positioned = reader.locator('article#reading-position h2 a');
        assert.equal(await positioned.innerText(), expectedHeadline);
        await assertReadingPosition(reader, 'article#reading-position h2 a');
      }

      await headline.click();
      await reader.getByRole('link', {name: 'Back to your reading table'}).click();
      await checkResume(title);
      const current = reader.locator('article#reading-position');
      await current.getByRole('button', {name: 'Skip', exact: true}).click();
      await checkResume(nextTitle);
      assert.equal(await reader.getByRole('link', {name: title, exact: true}).count(), 0);

      await reader.goto(origin + '/?view=skipped');
      const skippedStory = reader.locator('.story-row').filter({has: reader.getByRole('link', {name: title, exact: true})});
      await skippedStory.getByRole('button', {name: 'Undo skip', exact: true}).click();
      await reader.goto(list.href);
      await reader.getByRole('link', {name: title, exact: true}).click();
      await reader.getByRole('button', {name: 'Mark read and return', exact: true}).click();
      await checkResume(nextTitle);
      await reader.goto(origin + '/?view=all&feed=1&q=' + encodeURIComponent(title));
      const readStory = reader.locator('.story-row').filter({has: reader.locator('a[href^="' + storyPath + '?"]')});
      await readStory.getByRole('button', {name: 'Mark unread', exact: true}).click();
    } finally {
      await readingContext.close();
    }
  }

  await member.goto(origin+'/account');
  assert.equal(await member.getByRole('heading',{name:'Instance backups',exact:true}).count(),0);
  assert.equal(await member.getByRole('link', { name: 'Admin', exact: true }).count(), 0);
  assert.equal((await member.context().request.get(origin + '/admin')).status(), 403);

  assert.equal(await member.getByRole('button',{name:'Fetch all feeds now',exact:true}).count(),0);
  assert.equal(await member.getByRole('button',{name:'Save suggested categories',exact:true}).count(),0);
  await page.goto(origin+'/admin');
  let alice=page.locator('details.admin-row').filter({has:page.locator('summary').filter({hasText:'alice'})});
  await act(alice.locator('summary'), 'click');
  await act(alice.getByLabel('Your current password',{exact:true}), 'fill', password);
  await act(alice.getByRole('button',{name:'Apply member action',exact:true}), 'click');
  await member.goto(origin+'/');
  assert.equal(new URL(member.url()).pathname,'/login');
  alice=page.locator('details.admin-row').filter({has:page.locator('summary').filter({hasText:'alice'})});
  await act(alice.locator('summary'), 'click');
  await act(alice.getByLabel('Your current password',{exact:true}), 'fill', password);
  await act(alice.getByRole('button',{name:'Apply member action',exact:true}), 'click');
  await signIn(member,origin,'alice');
  await newcomer.close();
  await page.goto(origin+'/');
  assert.equal(await page.locator('script[src="/static/keyboard.js"]').count(),0);
  await page.keyboard.press('j');assert.equal(await page.locator('.keyboard-selected').count(),0);
  await page.goto(origin+'/account');
  assert.equal(await page.getByLabel('Enable keyboard shortcuts',{exact:true}).isChecked(),false);
  await page.getByLabel('Enable keyboard shortcuts',{exact:true}).check();
  await act(page.getByRole('button',{name:'Save reading preferences',exact:true}), 'click');
  await page.goto(origin+'/');
  await page.keyboard.press('j');assert.equal(await page.locator('.keyboard-selected').count(),1);
  const firstStory=await page.locator('.keyboard-selected [data-story-open]').getAttribute('href');
  await page.keyboard.press('j');assert.notEqual(await page.locator('.keyboard-selected [data-story-open]').getAttribute('href'),firstStory);
  await page.keyboard.press('k');assert.equal(await page.locator('.keyboard-selected [data-story-open]').getAttribute('href'),firstStory);
  await page.keyboard.press('?');assert.equal(await page.locator('#keyboard-help').evaluate(dialog=>dialog.open),true);
  await page.keyboard.press('Escape');assert.equal(await page.locator('#keyboard-help').evaluate(dialog=>dialog.open),false);
  await page.keyboard.press('/');assert.equal(await page.locator('#search').evaluate(input=>input===document.activeElement),true);
  await page.keyboard.type('jkms');assert.equal(await page.locator('#search').inputValue(),'jkms');
  await act(page.locator('#search'), 'fill', '');await page.locator('#search').blur();
  const modifiers=await page.evaluate(()=>['ctrlKey','altKey','metaKey','isComposing'].map(flag=>{const event=new KeyboardEvent('keydown',{key:'j',bubbles:true,cancelable:true,[flag]:true});document.body.dispatchEvent(event);return event.defaultPrevented;}));
  assert.deepEqual(modifiers,[false,false,false,false]);
  await page.keyboard.press('j');
  const selectedStory=await page.locator('.keyboard-selected [data-story-open]').getAttribute('href');
  const selectedPath=new URL(selectedStory,origin).pathname;
  await Promise.all([page.waitForURL(origin+selectedStory),page.keyboard.press('Enter')]);
  await Promise.all([page.waitForNavigation(),page.keyboard.press('s')]);
  assert.equal(await page.getByRole('button',{name:'Remove from saved',exact:true}).count(),1);
  await act(page.locator('body'), 'click', {position:{x:5,y:5}});
  await Promise.all([page.waitForNavigation(),page.keyboard.press('x')]);
  assert.equal(await page.getByRole('button',{name:'Undo skip',exact:true}).count(),1);
  // Skip leaves the reading table without marking the story read.
  await page.goto(origin+'/');
  assert.equal(await page.locator(`.story-row a[href^="${selectedPath}?"]`).count(),0);
  await act(page.getByRole('link',{name:'Skipped stories',exact:true}), 'click');
  const skipped=page.locator('.story-row').filter({has:page.locator(`a[href^="${selectedPath}?"]`)});
  assert.equal(await skipped.getByRole('button',{name:'Mark read',exact:true}).count(),1);
  await act(skipped.getByRole('button',{name:'Undo skip',exact:true}), 'click');
  assert.equal(await page.locator(`.story-row a[href^="${selectedPath}?"]`).count(),0);
  await page.goto(origin+selectedStory);
  await Promise.all([page.waitForURL(url => url.pathname==='/' && url.hash==='#reading-position'),page.keyboard.press('m')]);
  // On a read story, m marks it unread again.
  await page.goto(origin+selectedStory);
  await page.keyboard.press('m');
  await page.locator('[data-read-status]').filter({hasText:'Marked unread.'}).waitFor();
  await page.keyboard.press('m');
  await page.waitForURL(url => url.pathname==='/' && url.hash==='#reading-position');
  await page.goto(origin+'/account');await page.getByLabel('Enable keyboard shortcuts',{exact:true}).uncheck();
  await act(page.getByRole('button',{name:'Save reading preferences',exact:true}), 'click');await page.goto(origin+'/');
  assert.equal(await page.locator('script[src="/static/keyboard.js"]').count(),0);
  await page.keyboard.press('j');assert.equal(await page.locator('.keyboard-selected').count(),0);
  await page.goto(origin+'/sources');
  await act(page.getByLabel('Search suggested sources',{exact:true}), 'fill', 'zzzzabsent');
  await act(page.getByRole('button',{name:'Find sources',exact:true}), 'click');
  assert.equal(await page.locator('.catalog-card').count(),0);
  // Tags are a source's only organization; the first one leads.
  assert.equal(await page.getByLabel('Topic',{exact:true}).count(),0);
  await act(page.locator('summary').filter({hasText:'Edit tags'}).first(), 'click');
  await act(page.locator('.source-row').first().getByLabel('Tags, separated by commas',{exact:false}), 'fill', 'Research, weekend');
  await act(page.getByRole('button',{name:'Save tags',exact:true}).first(), 'click');
  assert.equal(await page.locator('.source-row .feed-tags span').first().textContent(),'research');
  // An old Topic bookmark lands on the equivalent tag filter.
  await page.goto(origin+'/?view=all&topic=Research');
  assert.equal(new URL(page.url()).searchParams.get('tag'),'research');
  assert.equal(await page.locator('details.filter-disclosure').evaluate(disclosure=>disclosure.open),true);
  assert.equal(await page.locator('#tag').inputValue(),'research');
  assert.ok(await page.locator('.story-row').count()>0);
  // Highlights: select text with a pointer, by touch, or type the passage.
  await page.setViewportSize({width:1440,height:1000});
  await page.goto(origin+'/story/6');
  assert.equal(await page.locator('script[src="/static/highlights.js"]').count(),0);
  assert.ok(await page.getByText('Save this story for later to highlight passages',{exact:false}).isVisible());
  await act(page.getByRole('button',{name:'Save for later',exact:true}), 'click');
  await page.goto(origin+'/story/6');
  const selectWords = async (target, words) => target.evaluate(words => {
    const body = document.querySelector('[data-highlight-root]');
    const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const at = node.data.indexOf(words);
      if (at < 0) continue;
      const range = document.createRange(); range.setStart(node, at); range.setEnd(node, at + words.length);
      const selection = getSelection(); selection.removeAllRanges(); selection.addRange(range);
      return true;
    }
    return false;
  }, words);
  assert.ok(await selectWords(page, 'the ideas behind them'));
  const highlightBar = page.getByRole('button',{name:'Highlight selection',exact:true});
  await highlightBar.waitFor({state:'visible'});
  await highlightBar.click();
  assert.equal(await page.getByLabel('Passage',{exact:true}).inputValue(),'the ideas behind them');
  assert.ok(await page.evaluate(() => document.activeElement?.id === 'highlight-note'));
  await page.keyboard.type('Ask about this <em>at lunch</em>');
  await act(page.getByRole('button',{name:'Save highlight',exact:true}), 'click');
  assert.match(new URL(page.url()).hash,/^#highlight-\d+$/);
  assert.equal(await page.locator('mark.highlight').textContent(),'the ideas behind them');
  assert.ok(await page.locator('.story-highlights .highlight-note').getByText('Ask about this <em>at lunch</em>',{exact:true}).isVisible());
  // Keyboard only: open the form, type the passage, and submit.
  await page.locator('#add-highlight > summary').focus();
  await page.keyboard.press('Enter');
  await page.getByLabel('Passage',{exact:true}).focus();
  await page.keyboard.type('small discoveries');
  await page.keyboard.press('Tab');
  await page.keyboard.type('Typed by hand');
  await page.keyboard.press('Tab');
  const firstHighlight = page.url();
  await Promise.all([page.waitForURL(url => /#highlight-\d+$/.test(url.hash) && url.href !== firstHighlight), page.keyboard.press('Enter')]);
  assert.equal(await page.locator('mark.highlight').count(),2);
  const touchContext = await browser.newContext({storageState:await context.storageState(),hasTouch:true,isMobile:true,viewport:{width:375,height:800}});
  const touch = await touchContext.newPage();
  touch.on('pageerror',error=>errors.push(String(error)));
  await touch.goto(origin+'/story/6');
  assert.ok(await selectWords(touch, 'everyday work'));
  const touchBar = touch.getByRole('button',{name:'Highlight selection',exact:true});
  await touchBar.waitFor({state:'visible'});
  await touchBar.tap();
  assert.equal(await touch.getByLabel('Passage',{exact:true}).inputValue(),'everyday work');
  assert.ok(await touch.evaluate(() => document.documentElement.scrollWidth<=innerWidth+1),'story with highlights overflows on a phone');
  await touchContext.close();
  await page.goto(origin+'/highlights');
  assert.ok(await page.getByRole('link',{name:'Test story 05: understanding our tools',exact:true}).isVisible());
  assert.equal(await page.locator('.highlight-stories .highlight-quote').count(),2);
  const highlightPack = await page.request.post(origin+'/account/reading-pack',{form:{csrf:await page.locator('input[name="csrf"]').first().inputValue(),story:'6'}});
  assert.equal(highlightPack.status(),200);
  assert.equal(highlightPack.headers()['content-type'],'application/epub+zip');
  // Podcasts: the episode plays from the publisher in the browser's own
  // player, in a separate context whose publisher host is simulated.
  const episode = spawnSync('python3', ['-c', `
import sqlite3,sys
db=sqlite3.connect(sys.argv[1],timeout=10)
db.execute("UPDATE entries SET audio_url='https://media.example.org/episodes/six.wav',audio_type='audio/wav',audio_duration=40 WHERE id=6")
db.commit()
`, path.join(env.TIDINGS_DATA_DIR,'reader.db')], { encoding:'utf8' });
  assert.equal(episode.status, 0, episode.stderr);
  const silence = (() => {
    const rate = 8000, seconds = 40, data = rate * seconds, wav = Buffer.alloc(44 + data, 128);
    wav.write('RIFF',0); wav.writeUInt32LE(36 + data,4); wav.write('WAVEfmt ',8); wav.writeUInt32LE(16,16); wav.writeUInt16LE(1,20); wav.writeUInt16LE(1,22);
    wav.writeUInt32LE(rate,24); wav.writeUInt32LE(rate,28); wav.writeUInt16LE(1,32); wav.writeUInt16LE(8,34); wav.write('data',36); wav.writeUInt32LE(data,40);
    return wav;
  })();
  const audioContext = await browser.newContext({storageState:await context.storageState(),viewport:{width:1200,height:900}});
  const mediaRequests = [];
  await audioContext.route('https://media.example.org/**', route => {
    mediaRequests.push(route.request());
    const range = /^bytes=(\d+)-(\d*)$/.exec(route.request().headers()['range'] || '');
    if (!range) return route.fulfill({status:200,contentType:'audio/wav',body:silence,headers:{'Accept-Ranges':'bytes'}});
    const start = Number(range[1]), end = range[2] ? Math.min(Number(range[2]), silence.length-1) : silence.length-1;
    return route.fulfill({status:206,contentType:'audio/wav',body:silence.subarray(start,end+1),headers:{'Accept-Ranges':'bytes','Content-Range':`bytes ${start}-${end}/${silence.length}`}});
  });
  const listener = await audioContext.newPage();

  listener.on('pageerror',error=>errors.push(String(error)));
  const episodeResponse = await listener.goto(origin+'/story/6');
  assert.ok(episodeResponse.headers()['content-security-policy'].endsWith("; media-src https:"));
  assert.equal(mediaRequests.length,0,'episode audio loaded before the member pressed play');
  assert.ok(await listener.getByRole('heading',{name:'Episode 0:40',exact:true}).isVisible());
  const player = listener.locator('audio[data-listening]');
  await Promise.all([listener.waitForResponse(response => response.url().endsWith('/story/6/listening') && response.status()===204),
    player.evaluate(async audio => { audio.muted = true; await audio.play(); audio.currentTime = 12; await new Promise(done => audio.addEventListener('seeked', done, {once:true})); audio.pause(); })]);
  assert.ok(mediaRequests.length>0 && mediaRequests.every(request => !request.headers()['referer'] && !request.headers()['cookie']),'episode request carried a referrer or cookie');
  assert.ok(await listener.getByRole('button',{name:'Set speed',exact:true}).isHidden(),'speed button shown with JavaScript');
  await Promise.all([listener.waitForResponse(response => response.url().endsWith('/account/listening') && response.status()===204), listener.getByLabel('Playback speed',{exact:true}).selectOption('1.5')]);
  assert.equal(await player.evaluate(audio => audio.playbackRate),1.5);
  await listener.goto(origin+'/story/6');
  assert.ok(await listener.getByText('You stopped at 0:12.',{exact:false}).isVisible());
  assert.equal(await listener.getByLabel('Playback speed',{exact:true}).inputValue(),'1.5');
  const resumed = await player.evaluate(async audio => { audio.muted = true; await audio.play(); await new Promise(done => setTimeout(done, 300)); audio.pause(); return {time: audio.currentTime, rate: audio.playbackRate}; });
  assert.ok(resumed.time >= 12 && resumed.time < 20, `episode resumed at ${resumed.time}`);
  assert.equal(resumed.rate,1.5);
  await listener.goto(origin+'/listening');
  assert.ok(await listener.getByRole('link',{name:'Test story 05: understanding our tools',exact:true}).isVisible());
  assert.ok(await listener.getByText('0:12 of 0:40',{exact:false}).isVisible());
  // Listening to the end finishes the episode and empties the shelf.
  await listener.goto(origin+'/story/6');
  await Promise.all([listener.waitForResponse(response => response.url().endsWith('/story/6/listening') && response.request().postData().includes('position=40') && response.status()===204),
    player.evaluate(async audio => { audio.muted = true; await audio.play(); audio.currentTime = 39.5; await new Promise(done => audio.addEventListener('ended', done, {once:true})); })]);
  await listener.goto(origin+'/listening');
  assert.ok(await listener.getByText('Nothing in progress.',{exact:false}).isVisible());
  await audioContext.close();
  const screenshotDir = process.env.TIDINGS_SCREENSHOT_DIR;
  if(screenshotDir) await mkdir(screenshotDir,{recursive:true});
  const welcomeContext=await browser.newContext();
  const welcome=await welcomeContext.newPage();
  welcome.on('pageerror',error=>errors.push(String(error)));
  await welcome.goto(origin+'/login');
  for(const theme of ['light','dark']) {
    await act(welcome.getByLabel('Color theme',{exact:true}), 'selectOption', theme);
    for(const width of [375,1440]) {
      await welcome.setViewportSize({width,height:1000});
      assert.ok(await welcome.locator('.welcome-mascot').evaluate(img=>img.complete&&img.naturalWidth>0),'mascot did not load');
      assert.ok(await welcome.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1),`welcome overflows at ${width} in ${theme}`);
      if(screenshotDir) await welcome.screenshot({path:path.join(screenshotDir,`welcome-${theme}-${width}.png`),fullPage:true});
    }
  }
  for(const width of accountWidths){await welcome.setViewportSize({width,height:1000});assert.ok(await welcome.evaluate(accountLayout),`shared account layout at ${width}`);}
  await welcomeContext.close();
  for (const theme of ['light','dark']) {
    await page.goto(origin+'/');
    await act(page.getByLabel('Color theme',{exact:true}), 'selectOption', theme);
    for(const width of [375,768,1024,1440]) {
      await page.setViewportSize({width,height:1000});
      for(const route of ['/','/sources','/groups','/account','/admin','/account/invitations','/story/1','/story/6','/shared','/shared/sent','/highlights','/listening','/reading?days=90','/sources/fetching','/source/1','/names?days=7','/names/review','/following','/?view=all']) {
        await page.goto(origin+route);
        assert.ok(await page.evaluate(() => document.documentElement.scrollWidth<=innerWidth+1),`${route} overflows at ${width} in ${theme}`);
        if(screenshotDir && route==='/account/invitations' && [375,1440].includes(width))await page.screenshot({path:path.join(screenshotDir,`invitations-${theme}-${width}.png`),fullPage:true});
        if(screenshotDir && route==='/sources/fetching' && [375,1440].includes(width))await page.screenshot({path:path.join(screenshotDir,`fetching-${theme}-${width}.png`),fullPage:true});
        if(screenshotDir && route==='/account' && [375,1440].includes(width))await page.screenshot({path:path.join(screenshotDir,`account-${theme}-${width}.png`),fullPage:true});
      }
      if(screenshotDir && (width===375 || width===1440)) {
        await page.goto(origin+'/');await page.screenshot({path:path.join(screenshotDir,`reader-${theme}-${width}.png`),fullPage:false});
      }
    }
  }
  const plainContext=await browser.newContext({javaScriptEnabled:false});
  const plain=await plainContext.newPage();
  await plain.goto(origin+'/login');for(const width of accountWidths){await plain.setViewportSize({width,height:1000});assert.ok(await plain.evaluate(accountLayout),`shared account layout without JavaScript at ${width}`);}
  await signIn(plain,origin);
  assert.equal(await plain.getByRole('heading',{name:'Your reading table',exact:true}).count(),1);
  for (const width of [320, 1280]) {
    await plain.setViewportSize({ width, height: 1000 });
    await act(plain.getByRole('navigation', { name: 'Main navigation', exact: true }).getByRole('link', { name: 'Admin', exact: true }), 'click');
    assert.equal(await plain.getByRole('heading', { name: 'Admin settings', exact: true }).isVisible(), true);
    assert.equal(await plain.getByRole('button', { name: 'Save suggested categories', exact: true }).isVisible(), true);
    assert.ok(await plain.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
    await plain.goto(origin + '/');
  }

  await plain.goto(origin+'/admin');
  await plain.locator('input[name="category"][value="Local News"]').check();
  await act(plain.getByRole('button',{name:'Save suggested categories',exact:true}), 'click');
  await plain.goto(origin+'/sources?catalog_category=Local+News');
  await plain.getByLabel('Country or territory',{exact:true}).selectOption('Philippines');
  await act(plain.getByRole('button',{name:'Find sources',exact:true}), 'click');
  assert.ok(await plain.getByRole('heading',{name:'Cebu Daily News',exact:true}).isVisible());
  assert.equal(await plain.getByRole('heading',{name:'CalMatters',exact:true}).count(),0);

  // Highlights work without JavaScript by typing the passage.
  await plain.goto(origin+'/story/6');
  await act(plain.getByLabel('Passage',{exact:true}), 'fill', 'A closer look');
  await act(plain.getByLabel('A private note (optional)',{exact:true}), 'fill', 'No script needed');
  await act(plain.getByRole('button',{name:'Save highlight',exact:true}), 'click');
  assert.equal(await plain.locator('mark.highlight').count(),3);
  await plain.goto(origin+'/highlights');
  assert.ok(await plain.getByText('No script needed',{exact:true}).isVisible());
  // Playback speed works without JavaScript.
  await plain.goto(origin+'/story/6');
  await act(plain.getByLabel('Playback speed',{exact:true}), 'selectOption', '0.75');
  await act(plain.getByRole('button',{name:'Set speed',exact:true}), 'click');
  assert.equal(new URL(plain.url()).pathname,'/story/6');
  assert.equal(await plain.getByLabel('Playback speed',{exact:true}).inputValue(),'0.75');
  await plain.goto(origin+'/groups');
  await act(plain.getByLabel('Name',{exact:true}), 'fill', 'Without JavaScript');
  await act(plain.getByRole('button',{name:'Create feed group',exact:true}), 'click');
  await plain.getByLabel('Local test source',{exact:false}).check();
  await act(plain.getByRole('button',{name:'Save chosen feeds',exact:true}), 'click');
  await act(plain.getByRole('link',{name:'Read this group',exact:true}), 'click');
  assert.equal(await plain.locator('.story-row').count(),30);
  await plain.goto(origin+'/groups');
  await act(plain.getByRole('link',{name:'Without JavaScript',exact:true}), 'click');
  await act(plain.getByLabel('Name',{exact:true}), 'fill', 'Quiet reading');
  await act(plain.getByRole('button',{name:'Save group name',exact:true}), 'click');
  assert.equal(await plain.getByRole('link',{name:'Quiet reading',exact:true}).count(),1);

  // Share a story by link: create, copy, visit signed out (the full story
  // when the sharer fetched it, otherwise a preview and the original), revoke,
  // and the owner's switch.
  const shareSeed=spawnSync('python3',['-c',`
import sqlite3,sys,time
db=sqlite3.connect(sys.argv[1]);now=int(time.time())
ids=[]
for key,title,summary in (('share-full','A story to share in full','Feed summary of the full story.'),('share-preview','A story to share as a preview','Only the <b>feed</b> summary.')):
 cur=db.execute("INSERT INTO entries(feed_id,key,title,url,body,published) VALUES(3,?,?,?,?,?)",(key,title,'https://example.net/story/'+key,summary,now-30))
 ids.append(cur.lastrowid)
db.execute("INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) VALUES(1,?,?,?,?)",(ids[0],'Fetched article text.','<h2>Fetched article heading</h2><p>Fetched article text.</p><img src="https://example.org/preview.png" alt="Article picture"><script>throw new Error("article script ran")</script>',now))
db.commit();print(ids[0],ids[1])
`,path.join(env.TIDINGS_DATA_DIR,'reader.db')],{encoding:'utf8'});
  assert.equal(shareSeed.status,0,shareSeed.stderr);
  const [fullStory,previewStory]=shareSeed.stdout.trim().split(' ');
  await context.grantPermissions(['clipboard-read','clipboard-write'],{origin});
  const sharer=await context.newPage();sharer.on('pageerror',error => errors.push(String(error)));
  const makeShareLink=async (story,note) => {
    await sharer.goto(origin+'/story/'+story);
    const panel=sharer.locator('#share-by-link');
    if(!await panel.getAttribute('open')) await panel.locator('summary').click();
    await panel.getByLabel('Link works for',{exact:true}).selectOption('30');
    await act(panel.getByLabel('Note',{exact:false}),'fill',note);
    await act(panel.getByRole('button',{name:'Make a link',exact:true}),'click');
    await sharer.getByRole('heading',{name:'Copy this link now',exact:true}).waitFor();
    await act(sharer.getByRole('button',{name:'Copy link',exact:true}),'click');
    await sharer.getByText('Link copied.',{exact:true}).waitFor();
    const copied=await sharer.evaluate(() => navigator.clipboard.readText());
    assert.equal(copied,await sharer.getByLabel('Share link',{exact:true}).inputValue());
    assert.match(copied,new RegExp('^'+origin.replace(/[.]/g,'\\.')+'/share/tdl_[0-9a-z]{12}_[0-9a-z]{32}$'));
    return copied;
  };
  const fullLink=await makeShareLink(fullStory,'Read the whole thing');
  const previewLink=await makeShareLink(previewStory,'Just the gist');
  const visitorContext=await browser.newContext({viewport:{width:375,height:800}});
  const visitor=await visitorContext.newPage();visitor.on('pageerror',error => errors.push(String(error)));
  const visitorRequests=[];visitor.on('request',request => visitorRequests.push(request.url()));
  let response=await visitor.goto(fullLink);
  assert.equal(response.status(),200);
  assert.equal(response.headers()['x-robots-tag'],'noindex, nofollow');
  assert.ok(!response.headers()['set-cookie'],'the public page set a cookie');
  assert.ok(await visitor.getByRole('heading',{name:'A story to share in full',exact:true}).isVisible());
  assert.ok(await visitor.getByRole('heading',{name:'Fetched article heading',exact:true}).isVisible());
  assert.ok(await visitor.getByText('Read the whole thing',{exact:true}).isVisible());
  assert.equal(await visitor.locator('img, script').count(),0);
  assert.equal(await visitor.getByText('Feed summary of the full story.').count(),0);
  assert.ok(await visitor.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  for(const forbidden of ['Local test source','Household test source','research','Test story 00']) assert.equal((await visitor.content()).includes(forbidden),false,'the public page shows '+forbidden);
  response=await visitor.goto(previewLink);
  assert.equal(response.status(),200);
  assert.ok(await visitor.getByText('Only the <b>feed</b> summary.',{exact:true}).isVisible());
  assert.equal(await visitor.getByRole('link',{name:'Read the original article',exact:true}).getAttribute('href'),'https://example.net/story/share-preview');
  assert.ok(await visitor.getByText('Shared by host.',{exact:false}).isVisible());
  assert.ok(visitorRequests.every(address => address.startsWith(origin+'/')),'the public page contacted a third party');
  await sharer.goto(origin+'/shared/links');
  assert.equal(await sharer.locator('.comfy-share-link').count(),2);
  await act(sharer.getByRole('button',{name:/Revoke the link to A story to share as a preview/}),'click');
  assert.ok(await sharer.getByText('Link revoked. It no longer works.',{exact:true}).isVisible());
  response=await visitor.goto(previewLink);
  assert.equal(response.status(),404);
  assert.ok(await visitor.getByRole('heading',{name:'This link has expired or is no longer available',exact:true}).isVisible());
  await sharer.goto(origin+'/admin');
  const sharingSwitch=sharer.locator('#share-links');
  await act(sharingSwitch.getByLabel('Let members share items by link',{exact:false}),'uncheck');
  await act(sharingSwitch.getByRole('button',{name:'Save',exact:true}),'click');
  assert.equal((await visitor.goto(fullLink)).status(),404);
  await sharer.goto(origin+'/story/'+fullStory);
  assert.ok(await sharer.getByText('Your household owner has turned off sharing by link.',{exact:false}).isVisible());
  await sharer.goto(origin+'/admin');
  await act(sharingSwitch.getByLabel('Let members share items by link',{exact:false}),'check');
  await act(sharingSwitch.getByRole('button',{name:'Save',exact:true}),'click');
  assert.equal((await visitor.goto(fullLink)).status(),200);
  // Revoke all asks for a ticked box before it stops anything.
  await sharer.goto(origin+'/shared/links');
  const revokeAll=sharer.locator('.comfy-share-revoke-all');
  // The form sits in a closed disclosure, out of the accessibility tree.
  await revokeAll.locator('summary',{hasText:'Revoke all my links'}).click();
  await revokeAll.getByRole('button',{name:'Revoke all my links',exact:true}).click();
  assert.equal(new URL(sharer.url()).pathname,'/shared/links');
  assert.equal(await revokeAll.getByRole('checkbox').evaluate(box => box.validity.valueMissing),true);
  assert.equal((await visitor.goto(fullLink)).status(),200,'an unconfirmed revoke-all stopped a link');
  await revokeAll.getByRole('checkbox').check();
  await act(revokeAll.getByRole('button',{name:'Revoke all my links',exact:true}),'click');
  await sharer.getByText('Revoked 1 link. Anyone holding it will see that it is no longer available.',{exact:true}).waitFor();
  assert.equal((await visitor.goto(fullLink)).status(),404);
  assert.equal(await sharer.locator('.comfy-share-revoke-all form').count(),0);
  await visitorContext.close();
  await sharer.close();

  // Requests to join: off by default, so the form is closed and the
  // sign-in page offers only invitations.
  const askContext=await browser.newContext({viewport:{width:1024,height:900}});
  const asker=await askContext.newPage();asker.on('pageerror',error => errors.push(String(error)));
  assert.equal((await asker.goto(origin+'/ask')).status(),404);
  await asker.goto(origin+'/login');
  assert.equal(await asker.getByRole('link',{name:'Ask to join',exact:true}).count(),0);
  await page.goto(origin+'/admin');
  const joinPanel=page.locator('#join-requests');
  await joinPanel.getByLabel('Let people ask to join',{exact:true}).check();
  await act(joinPanel.getByRole('button',{name:'Save request choice',exact:true}),'click');
  await page.getByText('Your choice about requests to join was saved.',{exact:true}).waitFor();
  // The owner's limits form refuses values outside its bounds and saves new ones.
  await joinPanel.locator('details.join-limits > summary').click();
  const waitingLimit=joinPanel.getByLabel('Requests that may wait at once',{exact:true});
  await waitingLimit.fill('0');
  assert.equal(await waitingLimit.evaluate(input => input.validity.rangeUnderflow),true);
  await waitingLimit.fill('20');
  await joinPanel.getByLabel('Requests one visitor may send an hour',{exact:true}).fill('30');
  await act(joinPanel.getByRole('button',{name:'Save',exact:true}),'click');
  await page.getByText('Limits saved.',{exact:true}).waitFor();
  assert.equal(await page.locator('#join-requests').getByLabel('Requests that may wait at once',{exact:true}).inputValue(),'20');
  // A stranger asks through the link on the sign-in page.
  const askToJoin=async (who,username,message)=>{
    await who.goto(origin+'/login');
    await act(who.getByRole('link',{name:'Ask to join',exact:true}),'click');
    assert.equal(new URL(who.url()).pathname,'/ask');
    await who.getByLabel('Username',{exact:true}).fill(username);
    await who.getByLabel('Password',{exact:true}).fill(password);
    await who.getByLabel('Password again',{exact:true}).fill(password);
    await who.getByLabel('Message to the owners (optional)',{exact:true}).fill(message);
    await Promise.all([who.waitForURL(origin+'/ask/waiting'),who.getByRole('button',{name:'Send request',exact:true}).click()]);
    await who.getByRole('heading',{name:'Your request is waiting for an owner to approve it',exact:true}).waitFor();
  };
  await askToJoin(asker,'newcomer','Hello, I am the new lodger.');
  assert.ok(await asker.getByText('Hello, I am the new lodger.',{exact:true}).isVisible());
  await asker.goto(origin+'/');
  assert.equal(new URL(asker.url()).pathname,'/ask/waiting','a pending account reached the reading table');
  await act(asker.getByRole('button',{name:'Sign out',exact:true}),'click');
  assert.equal(new URL(asker.url()).pathname,'/login');
  // Signing in again with the pending account's password shows only the waiting page.
  await asker.getByLabel('Username',{exact:true}).fill('newcomer');
  await asker.getByLabel('Password',{exact:true}).fill(password);
  await Promise.all([asker.waitForURL(origin+'/ask/waiting'),asker.getByRole('button',{name:'Sign in',exact:true}).click()]);
  await asker.getByRole('heading',{name:'Your request is waiting for an owner to approve it',exact:true}).waitFor();
  const strangerContext=await browser.newContext();
  const stranger=await strangerContext.newPage();stranger.on('pageerror',error => errors.push(String(error)));
  await askToJoin(stranger,'stranger','Let me in.');
  // The owner sees the badge and the queue, approves one and declines the other.
  await page.goto(origin+'/admin');
  assert.equal(await page.locator('nav .comfy-join-badge').getAttribute('title'),'2 requests to join');
  assert.ok(await joinPanel.getByText('Hello, I am the new lodger.',{exact:true}).isVisible());
  await act(joinPanel.getByRole('button',{name:'Approve newcomer',exact:true}),'click');
  await page.getByText('Request approved. They can sign in now.',{exact:true}).waitFor();
  assert.equal(await page.locator('nav .comfy-join-badge').getAttribute('title'),'1 request to join');
  await act(page.locator('#join-requests').getByRole('button',{name:'Decline and delete stranger',exact:true}),'click');
  await page.getByText('Request declined. The account was deleted.',{exact:true}).waitFor();
  assert.equal(await page.locator('nav .comfy-join-badge').count(),0);
  assert.ok(await page.locator('#join-requests').getByText('No requests are waiting.',{exact:true}).isVisible());
  const entry=page.locator('details.admin-row',{has:page.locator('summary',{hasText:'newcomer'})});
  await entry.locator('summary').click();
  assert.ok(await entry.getByText('Joined by request on',{exact:false}).isVisible());
  assert.ok(await entry.getByText('Hello, I am the new lodger.',{exact:true}).isVisible());
  // The approved member can now use the app; the declined account is gone.
  await asker.reload();
  await asker.getByRole('heading',{name:'Your request was approved',exact:true}).waitFor();
  await signIn(asker,origin,'newcomer');
  assert.equal(await asker.locator('a[href="/admin"]').count(),0,'an approved account became an owner');
  await asker.goto(origin+'/sources');
  assert.equal(new URL(asker.url()).pathname,'/sources');
  await stranger.reload();
  await stranger.getByRole('heading',{name:'No request is waiting',exact:true}).waitFor();
  await stranger.goto(origin+'/login');
  await stranger.getByLabel('Username',{exact:true}).fill('stranger');
  await stranger.getByLabel('Password',{exact:true}).fill(password);
  await act(stranger.getByRole('button',{name:'Sign in',exact:true}),'click');
  assert.ok(await stranger.getByText('check your username and password',{exact:true}).isVisible());
  await askContext.close();
  await strangerContext.close();

  const searches=[];
  searchServer=createHTTPServer((request,response)=>{
    let body='';
    request.setEncoding('utf8');
    request.on('data',chunk=>body+=chunk);
    request.on('end',()=>{
      searches.push({ method:request.method, path:request.url, fields:Object.fromEntries(new URLSearchParams(body)) });
      response.writeHead(200,{'Content-Type':'application/json'});
      response.end('{"results":[]}');
    });
  });
  searchServer.listen(0,'127.0.0.1');
  await once(searchServer,'listening');
  await stopProcess(server);
  server=undefined;
  const searchEnv={...env,TIDINGS_SEARXNG_URL:'http://127.0.0.1:'+searchServer.address().port+'/search',TIDINGS_SEARXNG_ENGINES:'google,bing,duckduckgo'};
  server=await spawnServer(binary,['serve'],{env:searchEnv,health:origin+'/healthz'});
  await plain.setViewportSize({width:320,height:1000});
  await plain.goto(origin+'/sources');
  assert.ok(await plain.getByRole('heading',{name:'Find feeds by interest',exact:true}).isVisible());
  assert.equal(await plain.locator('.catalog-topics').count(),0);
  assert.equal(searches.length,0);
  assert.ok(await plain.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
  await plain.getByLabel('Source tag',{exact:true}).selectOption('research');
  await act(plain.getByRole('button',{name:'Find more feeds',exact:true}),'click');
  assert.ok(await plain.getByText('No working feeds found.',{exact:false}).isVisible());
  await plain.getByLabel('Interest',{exact:true}).fill('community news in Cebu');
  const searchForm=plain.locator('form').filter({has:plain.locator('input#interest')});
  await searchForm.getByLabel('Search provider',{exact:true}).selectOption('searxng:google');
  await act(plain.getByRole('button',{name:'Find feeds',exact:true}),'click');
  assert.equal(await searchForm.getByLabel('Search provider',{exact:true}).inputValue(),'searxng:google');
  assert.deepEqual(searches,[
    {method:'POST',path:'/search',fields:{q:'research RSS',format:'json',language:'all'}},
    {method:'POST',path:'/search',fields:{q:'community news in Cebu RSS',format:'json',language:'all',engines:'google'}},
  ]);
  await plainContext.close();
  // A story is marked read only once its end is on screen and the page has
  // been visible for the dwell time; Mark unread undoes it in place and the
  // page never marks it read again on that visit.
  const finishContext=await browser.newContext({storageState:await context.storageState(),viewport:{width:1200,height:320}});
  finishContext.on('request',request => observed.add(request.url()));
  const finish=await finishContext.newPage();finish.on('pageerror',error => errors.push(String(error)));
  await setAutoRead(finish,true);
  await finish.clock.install();
  await finish.clock.pauseAt(Date.now()+60000);
  // Time moves only when the check advances it; a reply to a state change
  // still takes real time, so negative checks let it settle first.
  const settle=()=>finish.waitForTimeout(500);
  const finishStory=origin+'/story/33';
  const readStatus=finish.locator('[data-read-status]');
  const markReadButton=finish.getByRole('button',{name:'Mark read and return',exact:true});
  const markUnreadButton=finish.getByRole('button',{name:'Mark unread',exact:true});
  const savedAsRead=async()=>(await (await finishContext.request.get(finishStory)).text()).includes('You’ve read this story.');
  await finish.goto(finishStory);
  assert.equal(await finish.locator('[data-auto-read]').getAttribute('data-auto-read'),'8');
  await finish.clock.runFor(20000);
  await finish.evaluate(()=>document.dispatchEvent(new Event('visibilitychange')));
  await finish.clock.runFor(1000);
  await settle();
  assert.equal(await readStatus.innerText(),'','marked read without reaching the end');
  assert.equal(await savedAsRead(),false);
  await finish.locator('footer[data-auto-read-end]').scrollIntoViewIfNeeded();
  await readStatus.filter({hasText:'Marked read.'}).waitFor();
  assert.equal(await savedAsRead(),true);
  assert.equal(finish.url(),finishStory);
  assert.equal(await markReadButton.isVisible(),false);
  await act(markUnreadButton,'click');
  await readStatus.filter({hasText:'Marked unread.'}).waitFor();
  assert.equal(finish.url(),finishStory);
  assert.equal(await savedAsRead(),false);
  assert.ok(await markReadButton.isVisible());
  await finish.evaluate(()=>document.dispatchEvent(new Event('visibilitychange')));
  await finish.clock.runFor(30000);
  await settle();
  assert.equal(await readStatus.innerText(),'Marked unread.','marked read again after Mark unread');
  assert.equal(await savedAsRead(),false);
  // A lost connection says so and saves the mark once it is back.
  await finish.goto(finishStory);
  await finishContext.setOffline(true);
  await finish.locator('footer[data-auto-read-end]').scrollIntoViewIfNeeded();
  await finish.waitForTimeout(100);
  await finish.clock.runFor(9000);
  await readStatus.filter({hasText:'No connection.'}).waitFor();
  assert.ok(await markReadButton.isVisible());
  await finishContext.setOffline(false);
  await readStatus.filter({hasText:'Marked read.'}).waitFor();
  assert.equal(await savedAsRead(),true);
  await act(markUnreadButton,'click');
  await readStatus.filter({hasText:'Marked unread.'}).waitFor();
  // With the end in view from the start, the dwell time alone decides.
  await finish.setViewportSize({width:1200,height:2000});
  await finish.goto(finishStory);
  await finish.clock.runFor(5000);
  await settle();
  assert.equal(await readStatus.innerText(),'','marked read before the dwell time');
  // Time in a background tab does not count towards the dwell time.
  const setVisibility=state=>finish.evaluate(value=>{
    Object.defineProperty(document,'visibilityState',{value,configurable:true});
    document.dispatchEvent(new Event('visibilitychange'));
  },state);
  await setVisibility('hidden');
  await finish.clock.runFor(60000);
  await setVisibility('visible');
  await finish.clock.runFor(1000);
  await settle();
  assert.equal(await readStatus.innerText(),'','time in a background tab counted as reading');
  await finish.clock.runFor(2500);
  await readStatus.filter({hasText:'Marked read.'}).waitFor();
  assert.equal(await savedAsRead(),true);
  // A read story shows its state and Mark unread without any script.
  await finish.reload();
  assert.equal(await readStatus.innerText(),'You’ve read this story.');
  assert.ok(await markUnreadButton.isVisible());
  assert.equal(await finish.locator('[data-auto-read]').count(),0);
  await act(markUnreadButton,'click');
  await readStatus.filter({hasText:'Marked unread.'}).waitFor();
  // Readers who turn the preference off keep stories unread until they say.
  await setAutoRead(finish,false);
  await finish.goto(finishStory);
  assert.equal(await finish.locator('[data-auto-read]').count(),0);
  await finish.clock.runFor(30000);
  await settle();
  assert.equal(await readStatus.innerText(),'');
  assert.equal(await savedAsRead(),false);
  await finishContext.close();
  // Opening a story with the setting on brings its full text in place. The
  // publisher is simulated: the copy it would give is stored as the request
  // passes, and the server answers as it does for a fetched story.
  const openContext=await browser.newContext({storageState:await context.storageState(),viewport:{width:390,height:700}});
  const opened=await openContext.newPage();opened.on('pageerror',error => errors.push(String(error)));
  await setAutoRead(opened,true);
  const setAutoFetch=async on => {
    await opened.goto(origin+'/account#reading-preferences');
    await opened.getByRole('checkbox',{name:'Fetch the full story when I open one'}).setChecked(on);
    await act(opened.getByRole('button',{name:'Save full-story preference',exact:true}),'click');
  };
  await setAutoFetch(true);
  const stored=(id,sql) => {
    const done=spawnSync('python3',['-c',`
import sqlite3,sys
db=sqlite3.connect(sys.argv[1],timeout=10)
db.execute("DELETE FROM article_copies WHERE entry_id=?",(sys.argv[2],))
if sys.argv[3]=="copy":
    text="The whole story at last. "*400
    db.execute("INSERT INTO article_copies(user_id,entry_id,body,body_html,fetched) SELECT id,?,?,?,1 FROM users",(sys.argv[2],text,"<h2>Fetched heading</h2><p>"+text+"</p>"))
db.commit()
`,path.join(env.TIDINGS_DATA_DIR,'reader.db'),String(id),sql],{encoding:'utf8'});
    assert.equal(done.status,0,done.stderr);
  };
  let answer=()=>{}, asked=0;
  await openContext.route('**/story/33/read*',async route => { asked++; await answer(route); });
  const openedStory=origin+'/story/33', fetchedHeading=opened.getByRole('heading',{name:'Fetched heading',exact:true});
  const fetchStatus=opened.locator('[data-auto-fetch-status]');
  let release;
  const held=()=>{ const gate=new Promise(resolve=>{release=resolve;}); answer=async route => { await gate; stored(33,'copy'); await route.continue(); }; };
  held();
  await opened.goto(openedStory);
  await fetchStatus.filter({hasText:'Getting the full story'}).waitFor();
  assert.ok((await opened.locator('.reader-body').innerText()).length>0,'the feed copy does not show at once');
  release();
  await fetchedHeading.waitFor();
  assert.equal(await fetchStatus.innerText(),'Full story loaded.');
  assert.equal(await opened.getByRole('button',{name:'Get full story',exact:true}).count(),0);
  assert.equal(await opened.locator('.reader-body').count(),1);
  assert.equal(await opened.evaluate(()=>document.documentElement.scrollWidth>innerWidth),false);
  await opened.goto(openedStory);
  await opened.waitForTimeout(300);
  assert.equal(asked,1,'a stored full story was fetched again');
  // Somebody already reading keeps their place until they ask.
  stored(33,'none');
  held();
  await opened.goto(openedStory);
  await opened.locator('footer[data-auto-read-end]').scrollIntoViewIfNeeded();
  await opened.evaluate(()=>{ const range=document.createRange(); range.selectNodeContents(document.querySelector('.reader-body')); getSelection().addRange(range); });
  release();
  const showFull=opened.getByRole('button',{name:'Show the full story',exact:true});
  await showFull.waitFor();
  assert.equal(await fetchedHeading.count(),0,'the text changed under a reader');
  await opened.waitForTimeout(9000);
  assert.equal(await opened.locator('[data-read-status]').innerText(),'','the end of the summary marked the story read');
  await showFull.click();
  await fetchedHeading.waitFor();
  assert.equal(await showFull.count(),0);
  assert.ok(await opened.evaluate(()=>{ const top=document.querySelector('.reader-body').getBoundingClientRect().top; return top>-5 && top<200; }),'the full story opens away from its start');
  // A failure says so and leaves the feed's copy and the button.
  stored(33,'none');
  answer=route => route.abort();
  await opened.goto(openedStory);
  await fetchStatus.filter({hasText:'The full story could not load.'}).waitFor();
  assert.ok(await opened.getByRole('button',{name:'Get full story',exact:true}).first().isVisible());
  await setAutoFetch(false);
  asked=0;
  await opened.goto(openedStory);
  await opened.waitForTimeout(300);
  assert.equal(asked,0,'fetched with the setting off');
  await openContext.close();
  // Your reading draws its history as charts. Each mark shows its numbers in
  // a tooltip on hover and on keyboard focus, and every chart has a table.
  const chartsContext=await browser.newContext({storageState:await context.storageState(),viewport:{width:1200,height:900}});
  const charts=await chartsContext.newPage();charts.on('pageerror',error => errors.push(String(error)));
  charts.on('console',message => { if(message.type()==='error') errors.push(message.text()); });
  await charts.goto(origin+'/reading?days=7');
  assert.ok(await charts.locator('.reading-mix svg rect').first().isVisible(),'the totals have no split bar');
  assert.equal(await charts.locator('.reading-calendar .heat:not(.heat-blank)').count(),7);
  assert.ok(await charts.locator('.reading-calendar').evaluate(node => node.classList.contains('calendar-large')));
  const tooltip=charts.locator('.chart-tooltip');
  assert.equal(await tooltip.isVisible(),false);
  const firstBar=charts.locator('.reading-bar').first();
  await firstBar.hover();
  await tooltip.waitFor();
  assert.equal(await tooltip.locator('strong').innerText(),await firstBar.getAttribute('data-chart-tip'));
  assert.equal(await tooltip.locator('span').innerText(),await firstBar.getAttribute('data-chart-label'));
  const tipBox=await tooltip.boundingBox(), barBox=await firstBar.boundingBox();
  assert.ok(tipBox.x>=0 && tipBox.x+tipBox.width<=1200,'the tooltip leaves the screen');
  assert.ok(tipBox.y+tipBox.height<=barBox.y || tipBox.y>=barBox.y+barBox.height,'the tooltip covers its bar');
  assert.ok(await firstBar.evaluate(node => node.classList.contains('is-active')));
  await charts.mouse.move(2,2);
  await tooltip.waitFor({state:'hidden'});
  assert.equal(await charts.locator('.is-active').count(),0);
  await firstBar.focus();
  await tooltip.waitFor();
  await charts.keyboard.press('Escape');
  await tooltip.waitFor({state:'hidden'});
  // Tabbing on passes the next row's actions and reaches its bar.
  for(let i=0;i<4;i++) {
    await charts.keyboard.press('Tab');
    const onBar=await charts.evaluate(() => document.activeElement.matches('.reading-bar'));
    assert.equal(await tooltip.isVisible(),onBar);
    if(onBar) break;
  }
  assert.equal(await charts.evaluate(() => document.activeElement.dataset.chartLabel),await charts.locator('.reading-bar').nth(1).getAttribute('data-chart-label'));
  await tooltip.waitFor();
  const today=charts.locator('.reading-calendar .heat:not(.heat-blank)').last();
  await today.hover();
  assert.equal(await tooltip.locator('span').innerText(),await today.getAttribute('data-chart-label'));
  assert.match(await tooltip.locator('strong').innerText(),/^(Nothing read|\d+ read · \d+ saved · \d+ skipped)$/);
  const mixPart=charts.locator('.reading-mix g').first();
  await mixPart.hover();
  assert.equal(await tooltip.locator('span').innerText(),await mixPart.getAttribute('data-chart-label'));
  for(const name of ['Show day by day','Show as a table']) {
    const table=charts.locator('details.reading-table',{has:charts.locator('summary',{hasText:name})}).first();
    assert.equal(await table.locator('table').isVisible(),false);
    await table.locator('summary').click();
    assert.ok(await table.locator('table').isVisible(),`${name} shows no table`);
  }
  // A year on a phone starts at today, with the page itself not overflowing.
  await charts.setViewportSize({width:375,height:800});
  const yearAgo=new Date(Date.now()-364*86400000).toISOString().slice(0,10);
  await charts.goto(origin+'/reading?from='+yearAgo);
  const scroller=charts.locator('[data-calendar-scroll]');
  const scroll=await scroller.evaluate(node => ({left:node.scrollLeft,room:node.scrollWidth-node.clientWidth}));
  assert.ok(scroll.room>0 && scroll.left>=scroll.room-1,'the year does not start at today');
  assert.ok(await charts.evaluate(() => document.documentElement.scrollWidth<=innerWidth+1),'Your reading overflows on a phone');
  assert.ok(await charts.locator('.reading-calendar').evaluate(node => node.classList.contains('calendar-tiny')));
  if(screenshotDir) await charts.screenshot({path:path.join(screenshotDir,'reading-375.png'),fullPage:true});
  await chartsContext.close();
  // Saving a page: a shared address fills the form and nothing else happens
  // until Save. A story already on the shelves opens without a second copy; a
  // page that cannot be read keeps its link. No host has that name.
  const saveContext=await browser.newContext({viewport:{width:390,height:844}});
  saveContext.on('request',request => observed.add(request.url()));
  const saving=await saveContext.newPage();saving.on('pageerror',error => errors.push(String(error)));
  await signIn(saving,origin);
  await saving.goto(origin+'/save?title=Tools&text='+encodeURIComponent('Worth a read: https://example.org/story/3?utm_source=chat'));
  const address=saving.getByLabel('Web address',{exact:true});
  assert.equal(await address.inputValue(),'https://example.org/story/3');
  assert.ok(await saving.evaluate(() => document.documentElement.scrollWidth<=innerWidth),'Save a web page overflows on a phone');
  if(screenshotDir) await saving.screenshot({path:path.join(screenshotDir,'save-page-390.png'),fullPage:true});
  await act(saving.getByRole('button',{name:'Save',exact:true}),'click');
  await saving.getByText('You already had this story').waitFor();
  assert.match(await saving.locator('h1').innerText(),/Test story 03/);
  await saving.goto(origin+'/?view=saved');
  await saving.locator('.saved-search').getByRole('link',{name:'Save a web page'}).click();
  await address.fill('https://nowhere.example.org/story');
  await address.press('Enter');
  await saving.getByRole('heading',{name:'Only the link is saved'}).waitFor();
  assert.equal(await saving.locator('h1').innerText(),'nowhere.example.org/story');
  assert.equal(await saving.getByRole('button',{name:'Get full story'}).count()>0,true);
  assert.ok(await saving.evaluate(() => document.documentElement.scrollWidth<=innerWidth),'a saved link overflows on a phone');
  await saving.getByRole('button',{name:'Remove from saved'}).click();
  await saving.getByText('This page is off your Saved shelf.').waitFor();
  // A page that says when it was published shows that beside when it was
  // saved. Only a restored export can bring one in here.
  const dated={version:1,username:'x',group_optin:false,feeds:[],feed_groups:[],
    story_sources:[{id:9,url:'tidings:saved-pages',title:'Saved pages',category:'',checked:0,group:false,tags:[]}],
    stories:[{id:1,feed_id:9,key:'https://garden.example.org/pruning',title:'How to prune an old pear tree',url:'https://garden.example.org/pruning',
      body:'Work in late winter, while the buds are tight.',body_html:'<p>Work in late winter, while the buds are tight.</p>',published:Math.floor(Date.now()/1000),
      page_date:'2009-03-05',read:false,saved:true,full_story:true,source:'garden.example.org',category:''}]};
  await saving.goto(origin+'/account');
  await saving.locator('input[name="reading_data"]').setInputFiles({name:'reading.json',mimeType:'application/json',buffer:Buffer.from(JSON.stringify(dated))});
  await saving.locator('form:has(input[name="reading_data"]) input[name="confirm"]').check();
  await saving.locator('form:has(input[name="reading_data"]) button').click();
  await saving.waitForLoadState();
  for(const width of [390,1280]){
    await saving.setViewportSize({width,height:844});
    await saving.goto(origin+'/?view=saved');
    const row=saving.locator('article',{hasText:'How to prune an old pear tree'});
    assert.match(await row.innerText(),/Published Mar 5, 2009\s+Saved /);
    assert.ok(await saving.evaluate(() => document.documentElement.scrollWidth<=innerWidth),'a dated row overflows');
    if(screenshotDir) await saving.screenshot({path:path.join(screenshotDir,`dated-shelf-${width}.png`)});
    await row.getByRole('heading').getByRole('link').click();
    await saving.locator('time[datetime="2009-03-05"]').waitFor();
    assert.ok(await saving.evaluate(() => document.documentElement.scrollWidth<=innerWidth),'a dated page overflows');
    if(screenshotDir) await saving.screenshot({path:path.join(screenshotDir,`dated-story-${width}.png`)});
  }
  const devtools=await saveContext.newCDPSession(saving);
  assert.deepEqual((await devtools.send('Page.getAppManifest')).errors,[],'the browser rejects the app manifest');
  await saveContext.close();
  assert.deepEqual(errors,[]);
  assert.ok([...observed].every(address => address.startsWith(origin+'/')),'browser contacted a third party');
  console.log('Browser checks passed: page width, story spacing, stacked story groups, marking a finished story read after the dwell time with Mark unread, source details, reading position after history, back links, and story actions, story versions, optional keyboard shortcuts, rich articles, tracking cleanup, cached inline images, live fetch status, cached feed images, accounts, invitation, isolated state, household opt-in, feed groups, exports, pagination, JavaScript-free forms, owner-only administration, household sharing, share links signed in and out with the owner switch and a confirmed revoke-all, requests to join with the owner switch, limits, approval and decline, highlights by pointer, touch, keyboard and without JavaScript, podcast playback with resume and speed, Your reading charts with tooltips on hover and focus and table views, saving a web page and its app manifest, both themes, and thirteen routes at four widths.');
} finally {
  if(browser) await browser.close();
  await stopProcess(server);
  if(searchServer) await new Promise(resolve=>searchServer.close(resolve));
  await rm(temporary,{recursive:true,force:true});
}
