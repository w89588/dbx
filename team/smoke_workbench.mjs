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
  const page = await (await browser.newContext()).newPage();
  const errors = [], calls = [];
  page.on("pageerror", e => errors.push(e.message));
  page.on("request", r => {
    const path = new URL(r.url()).pathname;
    if (path.startsWith("/api/")) calls.push([r.method(),path,r.headers()]);
  });
  for (let attempt=0; ; attempt++) {
    try { await page.goto(origin); break; }
    catch (err) {
      if (attempt === 5 || !err.message.includes("ERR_CONNECTION_REFUSED")) throw err;
      await setTimeout(600);
    }
  }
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
  const openSavedInQuery = async (user, withSources) => {
    await tab(1);
    await panel.getByRole("button",{name:"fixture",exact:true}).click();
    const detail = panel.locator("pre").filter({hasText:new RegExp(user+" only","i")});
    await detail.waitFor();
    const original = await detail.textContent();
    const requests = calls.filter(([,path])=>path === "/api/team/query/run").length;
    const sources = page.waitForResponse(r=>r.url()===origin+"/api/team/query/sources");
    if (withSources) {
      // Stub only the source list in this worker-only fixture; real grant enforcement
      // and execution are covered by smoke_mysql and smoke_workbench_query.
      await page.route("**/api/team/query/sources",route=>route.fulfill({
        json:[{id:"fixture",name:"MySQL fixture"}]
      }),{times:1});
    }
    await panel.locator('[data-action="open-in-query"]').click();
    assert.equal((await sources).status(),200);
    const query = panel.locator(".team-query");
    if (withSources) {
      await query.locator("textarea").waitFor();
      assert.equal(await query.locator("textarea").inputValue(),original);
      assert.equal(await query.locator("select").inputValue(),"");
      assert.equal(await query.locator('button[type="submit"]').isDisabled(),true);
      await query.locator("select").selectOption("fixture");
      assert.equal(await query.locator('button[type="submit"]').isEnabled(),true);
    } else {
      await query.locator("button").first().waitFor();
      assert.equal(await query.locator("textarea").count(),0);
    }
    assert.equal(calls.filter(([,path])=>path === "/api/team/query/run").length,requests);
  };
  await check("alice","bob");
  await openSavedInQuery("alice",true);
  await tab(1);
  await panel.locator('[data-action="new-file"]').click();
  const save = async (target, name, text, code) => {
    const form=target.locator(".team-file-edit");
    await form.locator("[name=fileName]").fill(name);
    await form.locator("[name=fileSql]").fill(text);
    const response=target.page().waitForResponse(r=>r.url()===origin+"/api/team/native/saved-sql"&&r.request().method()==="POST");
    await form.locator("[type=submit]").click();
    assert.equal((await response).status(),code);
  };
  const edit = async (target,name) => {
    await target.getByRole("button",{name,exact:true}).click();
    await target.locator('[data-action="edit-file"]').click();
  };
  await save(panel,"private scratch","SELECT 17",200);
  const extra=await page.context().newPage();
  await extra.goto(origin);
  const extraPanel=extra.locator(".team-read");
  await extraPanel.locator("nav button").nth(1).click();
  await edit(extraPanel,"private scratch");
  await edit(panel,"private scratch");
  await save(panel,"private renamed","SELECT 18",200);
  await save(extraPanel,"stale name","SELECT 99",412);
  await extraPanel.locator(".team-file-edit [name=fileSql]").waitFor();
  assert.equal(await extraPanel.locator(".team-file-edit [name=fileSql]").inputValue(),"SELECT 99");
  await extra.close();
  await panel.getByRole("button",{name:"private renamed",exact:true}).click();
  await panel.locator("pre").filter({hasText:"SELECT 18"}).waitFor();
  await panel.locator('[data-action="delete-file"]').click();
  const deleted=page.waitForResponse(r=>r.request().method()==="DELETE"&&r.url().includes("/api/team/native/saved-sql/"));
  await panel.locator('[data-action="confirm-delete"]').click();
  assert.equal((await deleted).status(),200);
  await panel.getByRole("button",{name:"private renamed",exact:true}).waitFor({state:"detached"});
  await panel.getByRole("button",{name:"fixture",exact:true}).waitFor();
  await tab(2);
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
  await openSavedInQuery("bob",false);
  await openSavedInQuery("bob",true);
  await tab(1);
  await panel.getByRole("button",{name:"fixture",exact:true}).click();
  await panel.locator("pre").filter({hasText:/bob only/i}).waitFor();
  assert.equal(await panel.locator("[data-action='new-file'],[data-action='edit-file'],[data-action='delete-file']").count(),0);
  await tab(2);
  await tab(1);
  release();
  await page.waitForLoadState("networkidle");
  assert.equal(await panel.locator("pre").count(),0);
  assert.equal(await panel.getByText("Alice only",{exact:false}).count(),0);
  assert.equal(await page.locator("#team-native-legacy").isVisible(),false);
  assert.deepEqual(await page.evaluate(() => [Object.keys(localStorage),Object.keys(sessionStorage)]),[[],[]]);
  const db = calls.filter(([,path])=>path.startsWith("/api/team/native/"));
  assert.ok(db.length >= 8);
  const writes=db.filter(([method])=>method!=="GET");
  assert.deepEqual(writes.map(([method])=>method),["POST","POST","DELETE"]);
  assert.equal(writes[0][2]["if-none-match"],"*");
  assert.match(writes[1][2]["if-match"],/^"[0-9a-f]{64}"$/);
  assert.match(writes[2][2]["if-match"],/^"[0-9a-f]{64}"$/);
  assert.ok(db.every(([,path])=>/^\/api\/team\/native\/(connections|history|saved-sql(?:\/[A-Za-z0-9_-]+)?)$/.test(path)));
  assert.ok(calls.every(([,path])=>path.startsWith("/api/team/")));
  assert.deepEqual(errors,[]);
  console.log("PASS: Chromium workbench, real A/B connection lists, saved SQL/history, tab filtering, conditional private create/edit/delete, viewer read-only and late response isolation");
} finally { release(); await browser.close(); }
