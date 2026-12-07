import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { setTimeout } from "node:timers/promises";

// Run against a disposable loopback Team container only. Never point this at
// an existing installation: it creates test accounts and writes sample SQL.
const origin = process.env.DBX_BROWSER_TEST_ORIGIN;
const password = process.env.DBX_BROWSER_TEST_PASSWORD;
if (!/^http:\/\/127\.0\.0\.1:[1-9][0-9]*$/.test(origin ?? "") || !password || !process.env.PLAYWRIGHT_CORE) {
  throw new Error("Provide a disposable loopback origin, its test password, and a Playwright Core path");
}
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_CORE);
const browser = await chromium.launch({headless: true, executablePath: process.env.CHROMIUM_PATH});
const context = await browser.newContext();
const primary = await context.newPage();
const secondary = await context.newPage();
const stale = await context.newPage();
const history = await context.newPage();
const tempPassword = "disposable-member-test-password";
let release;
const oldResponse = new Promise(resolve => { release = resolve; });
try {
  // This tab intentionally misses session-change messages, e.g. while suspended.
  await stale.addInitScript(() => {
    window.BroadcastChannel = class { postMessage() {} };
  });
  const shown = page => page.locator('#account').waitFor({state:'visible'});
  const login = async (page, name, pass) => {
    await page.locator('#login input[name=username]').fill(name);
    await page.locator('#login input[name=password]').fill(pass);
    await page.locator('#login button').click();
    await shown(page);
    assert.match(await page.locator('#identity').innerText(), new RegExp('^'+name+' '));
  };
  const save = async (page, text) => {
    await page.locator('#workspace textarea').fill(text);
    const response = page.waitForResponse(r => r.url() === origin+'/api/team/workspace' && r.request().method() === 'PUT');
    await page.locator('#workspace button').click();
    assert.equal((await response).status(), 200);
  };
  await primary.goto(origin);
  await login(primary, 'admin', password);
  for (const user of ['alice','bob']) {
    await primary.locator('#create [name=username]').fill(user);
    await primary.locator('#create [name=password]').fill(tempPassword);
    await primary.locator('#create [name=role]').selectOption('editor');
    await primary.locator('#create button').click();
    await primary.locator('#users li').filter({hasText:user}).waitFor();
  }
  await primary.locator('#logout').click();
  await login(primary,'alice',tempPassword);
  await save(primary,'select 991 /* alice only */');
  for (const page of [secondary,stale,history]) {
    await page.goto(origin);
    await shown(page);
    assert.match(await page.locator('#workspace textarea').inputValue(), /alice only/);
  }
  await history.goto(origin+'/healthz');
  // Freeze one real Alice response after the backend computed it.
  let grabbed;
  const captured = new Promise(resolve => { grabbed = resolve; });
  await secondary.route('**/api/team/workspace', async route => {
    const response = await route.fetch();
    assert.match(await response.text(), /alice only/);
    grabbed();
    await oldResponse;
    await route.fulfill({response}).catch(() => {});
  }, {times:1});
  await secondary.reload({waitUntil:'domcontentloaded'});
  await Promise.race([captured, setTimeout(15000, null, {ref:false}).then(() => {
    throw new Error("Did not capture the old Alice response");
  })]);
  await primary.locator('#logout').click();
  await secondary.locator('#login').waitFor();
  await login(primary,'bob',tempPassword);
  await shown(secondary);
  assert.match(await secondary.locator('#identity').innerText(), /^bob /);
  assert.equal(await secondary.locator('#workspace textarea').inputValue(), '');
  release();
  await secondary.waitForLoadState('networkidle');
  assert.equal(await secondary.locator('#workspace textarea').inputValue(), '');
  assert.equal(await secondary.getByText(/alice only/).count(), 0);
  await history.goBack();
  await shown(history);
  assert.match(await history.locator('#identity').innerText(), /^bob /);
  assert.equal(await history.locator('#workspace textarea').inputValue(), '');

  assert.match(await stale.locator('#identity').innerText(), /^alice /);
  const blocked = stale.waitForResponse(r => r.url() === origin+'/api/team/workspace' && r.request().method() === 'PUT');
  await stale.locator('#workspace').evaluate(form => {
    form.elements.draft_sql.value = 'stale write must never land in Bob';
    form.requestSubmit();
  });
  assert.equal((await blocked).status(), 409);
  await stale.waitForFunction(() => document.querySelector('#identity').textContent.startsWith('bob '));
  await shown(stale);
  assert.equal(await stale.locator('#workspace textarea').inputValue(), '');
  await save(primary, 'select 992 /* bob only */');
  await secondary.reload();
  await shown(secondary);
  assert.match(await secondary.locator('#workspace textarea').inputValue(), /bob only/);
  await primary.locator('#logout').click();
  await login(primary,'alice',tempPassword);
  await secondary.waitForFunction(() => document.querySelector('#identity').textContent.startsWith('alice '));
  await shown(secondary);
  assert.match(await secondary.locator('#workspace textarea').inputValue(), /alice only/);
  assert.deepEqual(await secondary.evaluate(() => Object.keys(localStorage)), []);
  console.log('PASS: browser account switch, delayed response, back/refresh, stale write rejection, isolated persisted drafts');
} finally {
  release();
  await browser.close();
}
