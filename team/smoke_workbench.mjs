import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { setTimeout } from "node:timers/promises";

const { origin, password, playwright, chromium: executablePath } = JSON.parse(readFileSync(0,"utf8"));
assert.match(origin, /^http:\/\/127\.0\.0\.1:[1-9][0-9]*$/);
const { chromium } = createRequire(import.meta.url)(playwright);
const browser = await chromium.launch({headless:true, executablePath});
let release;
const held = new Promise(resolve => { release = resolve; });
try {
  const page = await browser.newPage();
  const errors = [], calls = [];
  page.on("pageerror", e => errors.push(e.message));
  page.on("request", r => {
    const path = new URL(r.url()).pathname;
    if (path.startsWith("/api/")) calls.push([r.method(),path]);
  });
  await page.goto(origin);
  const logIn = async user => {
    await page.locator("#login [name=username]").fill(user);
    await page.locator("#login [name=password]").fill(password);
    await page.locator("#login button").click();
    await page.locator("#identity").filter({hasText:user}).waitFor();
  };
  const panel = page.locator(".team-read");
  const tab = i => panel.locator("nav button").nth(i).click();
  const check = async (user, other) => {
    await logIn(user);
    try {
      await panel.getByText(user+" connection",{exact:true}).waitFor({timeout:8000});
    } catch (e) {
      console.error("workbench fixture diagnosis", {
        pane: await panel.count() ? await panel.innerText() : undefined,
        exported: await page.evaluate(() => typeof window.DBXTeamWorkbench?.mount),
        errors, calls
      });
      throw e;
    }
    assert.equal(await panel.getByText(other+" connection").count(),0);
    assert.ok(await panel.locator("li img").first().evaluate(img => img.complete && img.naturalWidth > 0));
    await tab(1);
    await panel.locator("input[type=search]").fill("fixt");
    assert.equal(await panel.locator("mark").textContent(),"fixt");
    await panel.locator("li button").first().click();
    await panel.locator("pre").filter({hasText:user+" only"}).waitFor();
    assert.equal(await panel.getByText(other+" only",{exact:false}).count(),0);
    await tab(2);
    await panel.getByText(user+" history",{exact:false}).waitFor();
    assert.equal(await panel.getByText(other+" history",{exact:false}).count(),0);
  };
  await check("alice","bob");
  let capture;
  const captured = new Promise(resolve => { capture = resolve; });
  await page.route("**/api/team/native/saved-sql/same-file", async route => {
    const reply = await route.fetch();
    capture(reply.status() === 200 && (await reply.text()).includes("Alice only"));
    await held;
    await route.fulfill({response:reply}).catch(() => {});
  }, {times:1});
  await tab(1);
  await panel.locator("li button").first().click();
  assert.equal(await Promise.race([captured,setTimeout(8000,false,{ref:false})]),true);
  await page.locator("#logout").click();
  await page.locator("#login").waitFor();
  assert.equal(await panel.count(),0);
  assert.equal(await page.getByText("alice history",{exact:false}).count(),0);
  await check("bob","alice");
  await tab(1);
  release();
  await page.waitForLoadState("networkidle");
  assert.equal(await panel.locator("pre").count(),0);
  assert.equal(await panel.getByText("Alice only",{exact:false}).count(),0);
  assert.equal(await page.locator("#team-native-legacy").isVisible(),false);
  assert.deepEqual(await page.evaluate(() => [Object.keys(localStorage),Object.keys(sessionStorage)]),[[],[]]);
  const db = calls.filter(([,path])=>path.startsWith("/api/team/native/"));
  assert.ok(db.length >= 8);
  assert.ok(db.every(([method,path])=>method==="GET" && /^\/api\/team\/native\/(connections|history|saved-sql(?:\/same-file)?)$/.test(path)));
  assert.ok(calls.every(([,path])=>path.startsWith("/api/team/")));
  assert.deepEqual(errors,[]);
  console.log("PASS: Chromium workbench, real A/B connection lists, saved SQL/history, tab filtering, logout and delayed response isolation, only allowlisted reads");
} finally { release(); await browser.close(); }
