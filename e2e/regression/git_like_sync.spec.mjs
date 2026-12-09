// Git-like sync (docs/GIT_LIKE_SYNC.md): no device assumes its data is correct.
// A device pulls, rebases its own edits on top, holds a real conflict for the
// person to decide, and pushes only its own changes.
import { test, expect, boot, nav, openVia } from "./fixtures.mjs";
import { startServer, createPasswordAccount, configureRemote, login, waitForSync, startWithAccount, addUniqueTransaction, reloadReady } from "./sv0_helpers.mjs";

let server;
test.beforeAll(async () => { server = await startServer(); });
test.afterAll(async () => { await server?.stop(); });

// Sync engine decisions and storage problems, for diagnosing a failed run.
function logSync(page, label) {
  page.on("console", msg => {
    const text = msg.text();
    if (/ v2 |quarantin|unreadable|ERROR|WARN/i.test(text) && !/ERR_CONNECTION_REFUSED/.test(text)) console.log(`${label}:`, text);
  });
}

const syncState = page => page.evaluate(() => JSON.parse(window.cashfluxStoreGet?.("cashflux:sync-status") || "{}"));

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

// Two browsers signed in to one new account, both holding one transaction.
// dismissRenamePrompt closes the "Always show ... as ...?" payee prompt, which
// can open some seconds after an edit is saved and would cover what a test
// clicks next.
async function dismissRenamePrompt(page) {
  const prompt = page.getByRole("dialog").filter({ hasText: "Always show" });
  await expect.poll(async () => {
    if (await prompt.isVisible().catch(() => false)) await prompt.getByRole("button", { name: "Cancel" }).click({ timeout: 2_000 }).catch(() => {});
    return !(await prompt.isVisible().catch(() => false)) && !(await page.locator(".flip-backdrop.show").isVisible().catch(() => false));
  }, { timeout: 30_000, intervals: [500, 1000] }).toBe(true);
}

async function twoBrowsers(app, browser, request, label) {
  logSync(app, "first");
  await app.clock.setFixedTime(new Date());
  const suffix = crypto.randomUUID().slice(0, 8);
  const username = `${label}-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  await startWithAccount(app, `Account ${suffix}`);
  await configureRemote(app, server.origin);
  await login(app, username, password);
  await addUniqueTransaction(app, `Original ${suffix}`);
  await waitForSync(app);
  const row = app.locator('tr[data-testid^="txn-row-"]').filter({ hasText: `Original ${suffix}` }).first();
  const transactionID = (await row.getAttribute("data-testid")).slice("txn-row-".length);
  const otherContext = await browser.newContext({ baseURL: new URL(app.url()).origin, reducedMotion: "reduce" });
  const other = await otherContext.newPage();
  logSync(other, "second");
  await boot(other);
  await other.clock.setFixedTime(new Date());
  await configureRemote(other, server.origin);
  await login(other, username, password);
  await nav(other, "/transactions");
  await expect(other.getByTestId(`txn-row-${transactionID}`)).toBeVisible({ timeout: 60000 });
  await waitForSync(other);
  // A new browser clones the household: its own starting data is neither
  // uploaded nor held against the first browser's.
  for (const page of [other, app]) {
    await nav(page, "/accounts");
    await nav(page, "/transactions");
    expect((await syncState(page)).conflicts || 0).toBe(0);
  }
  return { suffix, transactionID, other, otherContext };
}

// Reloads (unlocking App Lock when it asks) and opens the ledger.
async function reloadOnTransactions(page) {
  await reloadReady(page);
  await nav(page, "/transactions");
}

test("devices editing different records offline both end with every edit", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  const { suffix, other, otherContext } = await twoBrowsers(app, browser, request, "git-merge");
  try {
    await app.context().setOffline(true);
    await addUniqueTransaction(app, `Offline A ${suffix}`);
    await addUniqueTransaction(other, `Online B ${suffix}`);
    await waitForSync(other);
    await app.context().setOffline(false);
    await nav(app, "/transactions");
    await expect(app.getByText(`Online B ${suffix}`, { exact: true })).toBeVisible({ timeout: 90000 });
    await expect(app.getByText(`Offline A ${suffix}`, { exact: true })).toBeVisible();
    await waitForSync(app);
    await reloadOnTransactions(other);
    await expect(other.getByText(`Offline A ${suffix}`, { exact: true })).toBeVisible({ timeout: 90000 });
    await expect(other.getByText(`Online B ${suffix}`, { exact: true })).toBeVisible();
    expect((await syncState(app)).conflicts || 0).toBe(0);
  } finally { await otherContext.close(); }
});

// The 2026-12-09 incident, scaled down: a device that was offline while the
// other one added records comes back, takes them, and removes nothing.
test("a device back from offline takes new records and never removes them", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  const { suffix, other, otherContext } = await twoBrowsers(app, browser, request, "git-stale");
  const added = [1, 2, 3].map(n => `Added ${n} ${suffix}`);
  try {
    await app.context().setOffline(true);
    for (const name of added) await addUniqueTransaction(other, name);
    await waitForSync(other);
    await app.context().setOffline(false);
    await nav(app, "/transactions");
    for (const name of added) await expect(app.getByText(name, { exact: true })).toBeVisible({ timeout: 90000 });
    await waitForSync(app);
    // The returning device must not put its older copy back, now or later.
    await new Promise(resolve => setTimeout(resolve, 5000));
    await reloadOnTransactions(other);
    for (const name of added) await expect(other.getByText(name, { exact: true })).toBeVisible({ timeout: 30000 });
  } finally { await otherContext.close(); }
});

test("the same field changed on two devices waits for a decision and is never pushed", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  const { suffix, transactionID, other, otherContext } = await twoBrowsers(app, browser, request, "git-conflict");
  try {
    await app.context().setOffline(true);
    await editPayee(app, transactionID, `Local ${suffix}`);
    await editPayee(other, transactionID, `Remote ${suffix}`);
    await waitForSync(other);
    await app.context().setOffline(false);
    await expect.poll(async () => (await syncState(app)).conflicts || 0, { timeout: 90000 }).toBe(1);
    expect((await syncState(app)).message).toBe("1 item needs your decision");
    // This device keeps showing its own version until the person decides.
    await nav(app, "/transactions");
    await expect(app.getByTestId(`txn-row-${transactionID}`)).toContainText(`Local ${suffix}`);
    // The other device keeps its version: the undecided one was not pushed.
    await new Promise(resolve => setTimeout(resolve, 5000));
    await reloadOnTransactions(other);
    await expect(other.getByTestId(`txn-row-${transactionID}`)).toContainText(`Remote ${suffix}`, { timeout: 30000 });
  } finally { await otherContext.close(); }
});

test("keeping this device's version on the conflicts screen reaches the other device", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  const { suffix, transactionID, other, otherContext } = await twoBrowsers(app, browser, request, "git-resolve");
  try {
    await app.context().setOffline(true);
    await editPayee(app, transactionID, `Local ${suffix}`);
    await editPayee(other, transactionID, `Remote ${suffix}`);
    await waitForSync(other);
    await app.context().setOffline(false);
    await expect(app.getByTestId("sync-conflicts-badge")).toBeVisible({ timeout: 90000 });
    await dismissRenamePrompt(app);
    await app.getByTestId("sync-conflicts-badge").click();
    const row = app.getByTestId(`sync-conflict-row-transactions-${transactionID}`);
    await expect(row).toBeVisible({ timeout: 30000 });
    await row.click();
    const detail = app.getByTestId("sync-conflict-detail");
    await expect(detail).toBeVisible({ timeout: 30000 });
    await detail.getByTestId("sync-conflict-keep-ours").click();
    await expect(app.getByTestId("sync-conflicts-badge")).toBeHidden({ timeout: 60000 });
    await waitForSync(app);
    await reloadOnTransactions(other);
    await expect(other.getByTestId(`txn-row-${transactionID}`)).toContainText(`Local ${suffix}`, { timeout: 90000 });
  } finally { await otherContext.close(); }
});
