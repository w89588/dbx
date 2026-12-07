import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { setTimeout } from "node:timers/promises";

const {origin,password,playwright,chromium:executablePath} = JSON.parse(readFileSync(0,"utf8"));
assert.match(origin, /^http:\/\/127\.0\.0\.1:[1-9][0-9]*$/);
const {chromium}=createRequire(import.meta.url)(playwright);
const browser=await chromium.launch({headless:true,executablePath});
let release;
const held=new Promise(resolve=>{release=resolve;});
try {
  const member=await browser.newPage();
  // Separate browser session; revocation changes server authorization, not the member cookie.
  const admin=await browser.newPage();
  const errors=[];
  member.on("pageerror", e=>errors.push(e.message));
  const login=async(page,name)=>{
    await page.locator("#login [name=username]").fill(name);
    await page.locator("#login [name=password]").fill(password);
    await page.locator("#login button").click();
    await page.locator("#account").waitFor();
  };
  const query=member.locator(".team-query");
  const goQuery=()=>member.locator(".team-read nav").getByRole("button",{name:/MySQL/}).click();
  const allowed=()=>query.locator("select").selectOption({label:"MySQL fixture"});
  const execute=async(sql,expected)=>{
    await query.locator("textarea").fill(sql);
    const response=member.waitForResponse(r=>r.url()===origin+"/api/team/query/run");
    await query.locator("button[type=submit]").click();
    assert.equal((await response).status(),expected);
  };
  const logout=async()=>{
    await member.locator("#logout").click();
    await member.locator("#login").waitFor();
    assert.equal(await query.count(),0);
  };
  const select="SELECT id,name,NULL AS missing,'' AS empty_value FROM items";
  await admin.goto(origin);
  await login(admin,"admin");
  const grant=admin.locator("#query-grant");
  await grant.waitFor();
  const allow=async(enabled)=>{
    await grant.locator("[name=user_id]").selectOption({label:"alice"});
    await grant.locator("[name=connection_id]").selectOption({label:"MySQL fixture"});
    await grant.locator("[name=enabled]").selectOption(enabled?"yes":"no");
    const response=admin.waitForResponse(r=>r.url()===origin+"/api/team/query/grants"&&r.request().method()==="PATCH");
    await grant.locator("button").click();
    assert.equal((await response).status(),200);
    await grant.waitFor();
  };
  await allow(true);
  await member.goto(origin);
  await login(member,"alice");
  await goQuery();
  await allowed();
  await execute(select,200);
  const row=query.locator("tbody tr");
  await row.waitFor();
  assert.deepEqual(await row.locator("td").allTextContents(),["1","fixture-original","NULL",""]);
  await execute("UPDATE items SET name='unexpected'",422);
  assert.equal(await query.locator("table").count(),0);
  await allow(false);
  await execute(select,403);
  await query.locator("select option").filter({hasText:"MySQL fixture"}).waitFor({state:"detached"});
  assert.equal(await query.locator("table").count(),0);
  await allow(true);
  await query.locator("button").first().click();
  await allowed();

  let settle;
  const captured=new Promise(resolve=>{settle=resolve;});
  await member.route("**/api/team/query/run",async route=>{
    const response=await route.fetch();
    settle(response.status()===200&&(await response.text()).includes("fixture-original"));
    await held;
    await route.fulfill({response}).catch(()=>{});
  },{times:1});
  await query.locator("textarea").fill(select);
  await query.locator("button[type=submit]").click();
  assert.equal(await Promise.race([captured,setTimeout(8000,false,{ref:false})]),true);
  await logout();
  await login(member,"bob");
  await goQuery();
  release();
  await member.waitForLoadState("networkidle");
  assert.equal(await query.locator("select,table,textarea").count(),0);
  assert.equal(await query.getByText("fixture-original",{exact:false}).count(),0);
  assert.deepEqual(await member.evaluate(()=>[Object.keys(localStorage),Object.keys(sessionStorage)]),[[],[]]);
  assert.deepEqual(errors,[]);
  console.log("PASS: real Chromium/MySQL workbench, structured results, NULL/empty distinction, grants/revocation, write refusal, no cross-login late response");
} finally {release();await browser.close();}
