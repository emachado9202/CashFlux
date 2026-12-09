// Shared workspaces end to end: two different accounts on one real server.
// The owner shares their household and creates an invite link; the invitee
// opens it in a separate browser, creates an account (sign-ups are closed on
// this server, so only the invite admits them), sets a passcode and waits;
// the owner's open device approves them; both then see each other's edits.
// Removing the member stops their access.
import { test, expect, nav } from "./fixtures.mjs";
import { startServer, createPasswordAccount, configureRemote, login, waitForSync, startWithAccount, addUniqueTransaction, ledgerEntry, openCloudSettings, E2E_PASSCODE } from "./sv0_helpers.mjs";

let server;
test.beforeAll(async () => { server = await startServer(); });
test.afterAll(async () => { await server?.stop(); });

function logErrors(page, label) {
  page.on("console", msg => {
    const text = msg.text();
    if (/ERR_CONNECTION_REFUSED/.test(text)) return;
    if (process.env.SHARED_E2E_VERBOSE) { console.log(`${label}:`, text); return; }
    if (msg.type() === "error" || msg.type() === "warning" || /area=| WARN | ERROR |quarantin|unreadable|identity/i.test(text)) console.log(`${label}:`, text);
  });
}

async function unlockGuest(page) {
  if (await page.locator("#cf-applock-gate").isVisible().catch(() => false)) {
    console.log("shared: unlocking the guest");
    // Short timeouts: the gate can disappear mid-action, and the caller polls.
    await page.locator("#cf-applock-input").fill(E2E_PASSCODE, { timeout: 5_000 }).catch(() => {});
    await page.locator("#cf-applock-gate").getByRole("button", { name: "Unlock" }).click({ timeout: 5_000 }).catch(() => {});
  }
}

// confirmDialog presses a confirm dialog's button once it is ready, and
// retries until the dialog has closed (a press during its opening animation
// can be lost).
async function confirmDialog(page, label) {
  const button = page.locator("#cf-dialog-confirm");
  await expect(button).toHaveText(label, { timeout: 20_000 });
  await expect.poll(async () => {
    if (await button.isVisible().catch(() => false)) await button.click({ timeout: 5_000 }).catch(() => {});
    return button.isVisible().catch(() => false);
  }, { timeout: 30_000, intervals: [500, 1000] }).toBe(false);
}

// setPasscode fills the App Lock setup dialog and presses Enable until the
// dialog closes (a press during its opening animation can be lost).
async function setPasscode(page) {
  const pass = page.locator("#cf-al-pass");
  await expect(pass).toBeVisible({ timeout: 20_000 });
  await pass.fill(E2E_PASSCODE);
  await page.locator("#cf-al-confirm").fill(E2E_PASSCODE);
  await expect.poll(async () => {
    if (await pass.isVisible().catch(() => false)) await page.locator("#cf-al-ok").click({ timeout: 5_000 }).catch(() => {});
    return pass.isVisible().catch(() => false);
  }, { timeout: 60_000, intervals: [1000, 2000] }).toBe(false);
}

test("owner invites a second account, both edit, removal ends access", async ({ app, browser, request }) => {
  test.setTimeout(900_000);
  const suffix = crypto.randomUUID().slice(0, 8);
  const owner = { username: `owner-${suffix}`, password: `CashFlux-${suffix}-Owner!` };
  const guest = { username: `guest-${suffix}`, password: `CashFlux-${suffix}-Guest!` };
  logErrors(app, "owner");

  // Owner: an encrypted, synced household with one transaction.
  await createPasswordAccount(request, server.origin, owner.username, owner.password);
  await startWithAccount(app, `Owner account ${suffix}`);
  await configureRemote(app, server.origin);
  await expect(app.getByTestId("sync-discovery-ok")).toBeVisible({ timeout: 20_000 });
  await login(app, owner.username, owner.password);
  console.log("shared: owner signed in with encrypted sync");
  await addUniqueTransaction(app, `Owner coffee ${suffix}`);
  await waitForSync(app);

  // Owner: share the household and create an invite link.
  await openCloudSettings(app);
  const card = app.getByTestId("sharing-card");
  await expect(card.getByTestId("share-start")).toBeVisible({ timeout: 60_000 });
  await card.getByTestId("share-start").click();
  await confirmDialog(app, "Share it");
  const linkField = card.getByTestId("share-link");
  await expect(linkField).toBeVisible({ timeout: 120_000 });
  await expect.poll(() => linkField.inputValue(), { timeout: 10_000 }).not.toBe("");
  const link = await linkField.inputValue();
  expect(link).toMatch(/\/join\?server=.*#[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/);
  console.log("shared: owner created an invite");

  // Invitee: a separate browser opens the link.
  const guestContext = await browser.newContext({ baseURL: new URL(app.url()).origin, reducedMotion: "reduce" });
  const guestPage = await guestContext.newPage();
  logErrors(guestPage, "guest");
  try {
    // Both browsers share the owner's (fixed) clock, so "this month" in the
    // ledger covers the same transactions on both.
    await guestPage.clock.setFixedTime(await app.evaluate(() => Date.now()));
    await guestPage.goto(link);
    await expect(guestPage.getByTestId("join-headline")).toContainText(owner.username, { timeout: 60_000 });
    // The secret never stays in the address bar.
    await expect.poll(() => guestPage.url(), { timeout: 10_000 }).not.toContain("#");
    await guestPage.getByTestId("join-username").fill(guest.username);
    await guestPage.getByTestId("join-password").fill(guest.password);
    await guestPage.getByTestId("join-submit").click();
    await expect(guestPage.getByTestId("join-recovery-code")).toBeVisible({ timeout: 60_000 });
    await guestPage.getByTestId("join-recovery-continue").click();
    // Signing in reloads the page; the invitation resumes on /join.
    await expect(guestPage.getByTestId("join-set-passcode")).toBeVisible({ timeout: 90_000 });
    await guestPage.getByTestId("join-set-passcode").click();
    await setPasscode(guestPage);
    console.log("shared: guest signed up and set a passcode");

    // The owner's open device approves the guest; the guest's page opens the
    // shared household by itself.
    let lastPhase = "";
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      const phase = await guestPage.evaluate(() => {
        const page = document.querySelector('[data-testid="join-page"]');
        return page ? `${page.dataset.joinPhase}: ${page.innerText.replace(/\s+/g, " ").slice(0, 300)}` : `no join page at ${location.pathname}`;
      }).catch(err => `evaluate failed: ${err.message}`);
      if (phase !== lastPhase) { console.log("shared: guest join state", phase); lastPhase = phase; }
      return /^(waiting|done)/.test(phase) || (phase.startsWith("no join page") && !phase.endsWith("/join"));
    }, { timeout: 120_000, intervals: [1000, 2000] }).toBe(true);
    // The settings page can come back on its first tab while the owner's
    // device re-renders after approving, so return to Cloud while waiting.
    await expect.poll(async () => {
      const members = app.getByTestId("share-members");
      if (!(await members.isVisible().catch(() => false))) await openCloudSettings(app).catch(() => {});
      return (await members.innerText({ timeout: 2_000 }).catch(() => "")).includes(guest.username);
    }, { timeout: 120_000, intervals: [1000, 2000] }).toBe(true);
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      return guestPage.evaluate(() => location.pathname);
    }, { timeout: 120_000, intervals: [1000, 2000] }).not.toBe("/join");
    console.log("shared: guest opened the shared household");

    await guestPage.waitForLoadState("load");
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      return guestPage.locator("#cf-applock-gate").isVisible().catch(() => true);
    }, { timeout: 60_000, intervals: [1000, 2000] }).toBe(false);
    await expect(await ledgerEntry(guestPage, `Owner coffee ${suffix}`)).toBeVisible({ timeout: 120_000 });
    console.log("shared: guest sees the owner's data");

    // Both directions of editing.
    await addUniqueTransaction(guestPage, `Guest tea ${suffix}`);
    await waitForSync(guestPage);
    await expect(await ledgerEntry(app, `Guest tea ${suffix}`)).toBeVisible({ timeout: 120_000 });
    await addUniqueTransaction(app, `Owner bagel ${suffix}`);
    await waitForSync(app);
    await expect(await ledgerEntry(guestPage, `Owner bagel ${suffix}`)).toBeVisible({ timeout: 120_000 });
    console.log("shared: both accounts see each other's edits");

    // The owner removes the guest: the key rotates and the guest loses access.
    await openCloudSettings(app);
    await app.getByTestId(`share-remove-${guest.username}`).click();
    await confirmDialog(app, "Remove");
    await expect(app.getByTestId("share-members")).not.toContainText(guest.username, { timeout: 120_000 });
    await expect(app.getByTestId("share-busy")).toHaveCount(0, { timeout: 120_000 });
    await addUniqueTransaction(app, `After removal ${suffix}`);
    await waitForSync(app);
    console.log("shared: owner removed the guest");

    await guestPage.reload();
    let lastState = "";
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      const state = await guestPage.getByTestId("sync-pulse").getAttribute("data-sync-state", { timeout: 2_000 }).catch(() => "");
      if (state !== lastState) {
        // Without the indicator, say what the stored status is instead.
        const stored = state ? "" : await guestPage.evaluate(() => {
          const prefs = JSON.parse(window.cashfluxStoreGet?.("cashflux:prefs") || "{}");
          const connection = { serverUrl: prefs.serverUrl, backendDisabled: prefs.backendDisabled, token: Boolean(prefs.serverToken) };
          return `${window.cashfluxStoreGet?.("cashflux:sync-status") || ""} ${JSON.stringify(connection)} at ${location.pathname}`;
        }).catch(err => `unreadable: ${err.message}`);
        console.log("shared: removed guest sync state", state, stored);
        lastState = state;
      }
      return state;
    }, { timeout: 120_000, intervals: [1000, 2000] }).toBe("error");
    await nav(guestPage, "/transactions");
    await expect(guestPage.getByText(`After removal ${suffix}`, { exact: true })).toHaveCount(0);
    console.log("shared: removed guest can no longer sync");
  } finally {
    await guestPage.screenshot({ path: test.info().outputPath("guest.png") }).catch(() => {});
    await guestContext.close();
  }
});
