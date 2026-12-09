import { readFile } from "node:fs/promises";
import { createDecipheriv, pbkdf2Sync } from "node:crypto";
import { test, expect, boot, nav, openVia } from "./fixtures.mjs";
import { startServer, createPasswordAccount, configureRemote, login, waitForSync, startWithAccount, addUniqueTransaction, accountSnapshots, accessToken, E2E_PASSCODE } from "./sv0_helpers.mjs";

let server;
test.beforeAll(async () => { server = await startServer(); });
test.afterAll(async () => { await server?.stop(); });

function openSnapshot(snapshot) {
  const raw = snapshot.envelope;
  if (!raw.startsWith("\0cf1\0")) throw new Error("test server snapshot is not protected");
  const envelope = JSON.parse(raw.slice(5));
  const encrypted = Buffer.from(envelope.cipher, "base64");
  const key = pbkdf2Sync(E2E_PASSCODE, Buffer.from(envelope.salt, "base64"), 600000, 32, "sha256");
  const cipher = createDecipheriv("aes-256-gcm", key, Buffer.from(envelope.iv, "base64"));
  cipher.setAuthTag(encrypted.subarray(-16));
  return Buffer.concat([cipher.update(encrypted.subarray(0, -16)), cipher.final()]).toString("utf8");
}

async function editPayee(page, id, value) {
  await nav(page, "/transactions");
  const row = page.getByTestId(`txn-row-${id}`);
  await expect(row).toBeVisible({ timeout: 30000 });
  const field = page.getByTestId("txn-edit-payee");
  await openVia(page, row.getByRole("button", { name: /^Edit / }), field);
  await expect(field).toBeVisible();
  await field.fill(value);
	const more = page.locator('[data-testid="txn-edit-form"] details.txn-form-details');
	if (!(await more.evaluate(el => el.open))) await more.locator("summary").first().click();
	await page.getByTestId("txn-edit-description").fill(value);
  await page.getByTestId("txn-edit-save").click();
  await expect(page.getByTestId("txn-edit-form")).toBeHidden({ timeout: 30000 });
  const renamePrompt = page.getByRole("dialog").filter({ hasText: "Always show" });
  await expect(renamePrompt).toBeVisible({ timeout: 30000 });
  await renamePrompt.getByRole("button", { name: "Cancel" }).click();
  await expect(row).toContainText(value, { timeout: 30000 });
}

test("client-first conflict keeps the current local edit and saves both copies", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  app.on("console", msg => { if (msg.type() === "error" && /quarantin|sync|conflict|checkpoint/i.test(msg.text())) console.error("client test browser:", msg.text()); });
  await app.clock.setFixedTime(new Date());
  const suffix = crypto.randomUUID().slice(0, 8);
  const username = `local-first-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  await startWithAccount(app, `Account ${suffix}`);
  console.log("client-first: local account created");
  await configureRemote(app, server.origin);
  console.log("client-first: server configured");
  await login(app, username, password);
  console.log("client-first: first browser connected");
  await addUniqueTransaction(app, `Original ${suffix}`);
  await waitForSync(app);
  const row = app.locator('tr[data-testid^="txn-row-"]').filter({ hasText: `Original ${suffix}` }).first();
  const transactionID = (await row.getAttribute("data-testid")).slice("txn-row-".length);
  const token = await accessToken(app);
  let remoteSnapshots;

  const otherContext = await browser.newContext({ baseURL: new URL(app.url()).origin, reducedMotion: "reduce" });
  const other = await otherContext.newPage();
  other.on("console", msg => { if (msg.type() === "error" && /complete password sign-in failed/i.test(msg.text())) console.error("test browser:", msg.text()); });
  try {
    await boot(other);
    await other.clock.setFixedTime(new Date());
    await configureRemote(other, server.origin);
    await login(other, username, password);
    console.log("client-first: second browser connected");
    await nav(other, "/transactions");
    await expect(other.getByTestId(`txn-row-${transactionID}`)).toBeVisible({ timeout: 60000 });
    const before = await accountSnapshots(request, server.origin, await accessToken(other));

    await app.context().setOffline(true);
    await editPayee(app, transactionID, `Local ${suffix}`);
    console.log("client-first: offline edit saved");
    await editPayee(other, transactionID, `Remote ${suffix}`);
    await expect.poll(async () => {
      const after = await accountSnapshots(request, server.origin, await accessToken(other));
      return after.some(snapshot => !before.some(old => old.workspaceID === snapshot.workspaceID && old.envelope === snapshot.envelope));
    }, { timeout: 90000 }).toBe(true);
    remoteSnapshots = await accountSnapshots(request, server.origin, await accessToken(other));
    console.log("client-first: competing server edit saved");
  } finally {
    await otherContext.close();
  }
  await app.context().setOffline(false);
  console.log("client-first: browser reconnected");
  await expect.poll(async () => {
    const after = await accountSnapshots(request, server.origin, token);
    return after.some(snapshot => !remoteSnapshots.some(old => old.workspaceID === snapshot.workspaceID && old.envelope === snapshot.envelope));
  }, { timeout: 90000 }).toBe(true);
  console.log("client-first: client copy reached server");
  await new Promise(resolve => setTimeout(resolve, 5000));
  await expect(app.getByTestId(`txn-row-${transactionID}`)).toContainText(`Local ${suffix}`, { timeout: 30000 });
  console.log("client-first: local transaction remains visible");
  await nav(app, "/settings");
  console.log("client-first: settings navigation complete");
  const dataTab = app.locator(".settings-page .set-tab-strip button", { hasText: "Data" }).first();
  console.log("client-first: data tab count", await dataTab.count());
  try {
    await dataTab.click({ timeout: 15000 });
  } catch (error) {
    console.error("client-first: data tab click failed", String(error));
    throw error;
  }
  console.log("client-first: data settings opened");
  const archives = app.getByTestId("sync-conflict-archives");
  try {
    await expect(archives).toBeVisible({ timeout: 60000 });
  } catch (error) {
    console.error("client-first status:", await app.evaluate(() => window.cashfluxStoreGet?.("cashflux:sync-status") || "unavailable"));
    throw error;
  }
  console.log("client-first: recovery archive visible");
  await waitForSync(app);
  const latest = await accountSnapshots(request, server.origin, token);
  const serverCopies = latest.map(openSnapshot);
  expect(serverCopies.some(copy => copy.includes(`Local ${suffix}`))).toBe(true);
  expect(serverCopies.some(copy => copy.includes(`Remote ${suffix}`))).toBe(false);
  const [download] = await Promise.all([
    app.waitForEvent("download"),
    archives.getByRole("button", { name: "Download server preview" }).first().click(),
  ]);
  expect((await readFile(await download.path())).toString("utf8")).toContain(`Remote ${suffix}`);
  await nav(app, "/transactions");
  await expect(app.getByTestId(`txn-row-${transactionID}`)).toContainText(`Local ${suffix}`, { timeout: 60000 });
});

const syncState = page => page.evaluate(() => JSON.parse(window.cashfluxStoreGet?.("cashflux:sync-status") || "{}"));

// The payee each server copy holds for one transaction, read from the decrypted
// snapshots rather than by searching text: the activity log also records old
// payees, so a plain text match cannot tell which edit the copy kept.
async function serverPayees(request, token, transactionID) {
  const copies = (await accountSnapshots(request, server.origin, token)).map(openSnapshot);
  return copies.flatMap(copy => (JSON.parse(copy).transactions || []).filter(t => t.id === transactionID).map(t => t.payee));
}

// Every copy this device saved before settling a sync conflict, parsed.
async function savedConflictCopies(page) {
  await nav(page, "/settings");
  await page.locator(".settings-page .set-tab-strip button", { hasText: "Data" }).first().click();
  const archives = page.getByTestId("sync-conflict-archives");
  if (!(await archives.isVisible({ timeout: 5000 }).catch(() => false))) return [];
  const copies = [];
  for (const name of ["Download local copy", "Download server preview"]) {
    const buttons = archives.getByRole("button", { name });
    for (let i = 0; i < await buttons.count(); i++) {
      const [download] = await Promise.all([page.waitForEvent("download"), buttons.nth(i).click()]);
      copies.push(JSON.parse((await readFile(await download.path())).toString("utf8")));
    }
  }
  return copies;
}

const holdsPayee = (copy, transactionID, payee) => (copy.transactions || []).some(t => t.id === transactionID && t.payee === payee);

// Owner decision 2026-12-08: devices signed in to the same account take each
// other's edits. A client that holds exactly what it last synced adopts a
// server-only edit instead of republishing its older copy over it.
test("established client takes an edit made on another device", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  await app.clock.setFixedTime(new Date());
  const suffix = crypto.randomUUID().slice(0, 8);
  const username = `client-adopt-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  await startWithAccount(app, `Account ${suffix}`);
  await configureRemote(app, server.origin);
  await login(app, username, password);
  await addUniqueTransaction(app, `Original ${suffix}`);
  await waitForSync(app);
  const row = app.locator('tr[data-testid^="txn-row-"]').filter({ hasText: `Original ${suffix}` }).first();
  const transactionID = (await row.getAttribute("data-testid")).slice("txn-row-".length);
  const token = await accessToken(app);
  const otherContext = await browser.newContext({ baseURL: new URL(app.url()).origin, reducedMotion: "reduce" });
  const other = await otherContext.newPage();
  try {
    await boot(other);
    await other.clock.setFixedTime(new Date());
    await configureRemote(other, server.origin);
    await login(other, username, password);
    console.log("client-adopt: second client connected");
    await nav(other, "/transactions");
    await expect(other.getByTestId(`txn-row-${transactionID}`)).toBeVisible({ timeout: 60000 });
    await app.context().setOffline(true);
    await editPayee(other, transactionID, `Server ${suffix}`);
    await expect.poll(() => serverPayees(request, token, transactionID), { timeout: 90000 }).toEqual([`Server ${suffix}`]);
    console.log("client-adopt: server-only edit saved");
  } finally { await otherContext.close(); }
  await app.context().setOffline(false);
  console.log("client-adopt: first client reconnected");
  await expect(app.getByTestId(`txn-row-${transactionID}`)).toContainText(`Server ${suffix}`, { timeout: 90000 });
  await waitForSync(app);
  // The first client must not put its older copy back on the server, now or
  // on a later cycle.
  for (let i = 0; i < 3; i++) {
    await new Promise(resolve => setTimeout(resolve, 2000));
    expect(await serverPayees(request, token, transactionID)).toEqual([`Server ${suffix}`]);
  }
  const state = await syncState(app);
  expect(state.state, state.message).toBe("synced");
  // Taking the edit is not a conflict: no copy of this transaction was saved
  // aside. (A first sign-in can save an unrelated copy of the empty household.)
  const saved = await savedConflictCopies(app);
  expect(saved.filter(copy => (copy.transactions || []).some(t => t.id === transactionID))).toEqual([]);
});

// Both devices edit the same transaction offline. Owner decision 2026-12-08:
// the devices must stop republishing over each other without asking anyone to
// review, settle on one edit, and keep the other in a saved conflict copy.
test("competing clients settle on one edit and keep the other in a saved copy", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  await app.clock.setFixedTime(new Date());
  const suffix = crypto.randomUUID().slice(0, 8), username = `compete-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  await startWithAccount(app, `Account ${suffix}`);
  await configureRemote(app, server.origin);
  await login(app, username, password);
  await addUniqueTransaction(app, `Original ${suffix}`);
  await waitForSync(app);
  const row = app.locator('tr[data-testid^="txn-row-"]').filter({ hasText: `Original ${suffix}` }).first();
  const transactionID = (await row.getAttribute("data-testid")).slice("txn-row-".length);
  const token = await accessToken(app);
  const otherContext = await browser.newContext({ baseURL: new URL(app.url()).origin, reducedMotion: "reduce" });
  const other = await otherContext.newPage();
  try {
    await boot(other);
    await other.clock.setFixedTime(new Date());
    await configureRemote(other, server.origin);
    await login(other, username, password);
    // A device joining an account that already holds data takes it as it is:
    // it has nothing to settle and does not publish its own copy over it.
    const joined = await syncState(other);
    expect(joined.state, joined.message).toBe("synced");
    expect(await savedConflictCopies(other)).toEqual([]);
    await nav(app, "/transactions");
    await nav(other, "/transactions");
    await expect(other.getByTestId(`txn-row-${transactionID}`)).toBeVisible({ timeout: 60000 });
    await app.context().setOffline(true);
    await otherContext.setOffline(true);
    await editPayee(app, transactionID, `First ${suffix}`);
    await editPayee(other, transactionID, `Second ${suffix}`);
    await app.context().setOffline(false);
    await otherContext.setOffline(false);
    console.log("compete: competing clients reconnected");
    const payeeOn = async page => (await page.getByTestId(`txn-row-${transactionID}`).innerText()).includes(`First ${suffix}`) ? `First ${suffix}` : `Second ${suffix}`;
    await expect.poll(async () => {
      const states = await Promise.all([syncState(app), syncState(other)]);
      return states.every(state => state.state === "synced") && (await payeeOn(app)) === (await payeeOn(other));
    }, { timeout: 120000, intervals: [500, 1000, 2000] }).toBe(true);
    let previous = "", stable = 0;
    await expect.poll(async () => {
      const current = JSON.stringify(await accountSnapshots(request, server.origin, token));
      stable = current === previous ? stable + 1 : 0;
      previous = current;
      return stable >= 5;
    }, { timeout: 45000, intervals: [2000] }).toBe(true);
    const kept = await payeeOn(app), lost = kept === `First ${suffix}` ? `Second ${suffix}` : `First ${suffix}`;
    console.log("compete: devices settled on", kept);
    expect(await serverPayees(request, token, transactionID)).toEqual([kept]);
    for (const page of [app, other]) {
      const state = await syncState(page);
      expect(state.state, state.message).toBe("synced");
    }
    const saved = [...await savedConflictCopies(app), ...await savedConflictCopies(other)];
    expect(saved.some(copy => holdsPayee(copy, transactionID, lost)), `the edit "${lost}" is kept in a saved conflict copy`).toBe(true);
  } finally { await otherContext.close(); }
});
