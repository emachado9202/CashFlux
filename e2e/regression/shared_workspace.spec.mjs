// Shared workspaces end to end: two different accounts on one real server.
// The owner shares their household and creates an invite link; the invitee
// opens it in a separate browser, creates an account (sign-ups are closed on
// this server, so only the invite admits them), sets a passcode and waits;
// the owner's open device approves them; both then see each other's edits.
// Removing the member stops their access.
import { test, expect, nav, openVia } from "./fixtures.mjs";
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

const syncState = page => page.evaluate(() => JSON.parse(window.cashfluxStoreGet?.("cashflux:sync-status") || "{}")).catch(() => ({}));

async function editPayee(page, id, value) {
  await nav(page, "/transactions");
  const row = page.getByTestId(`txn-row-${id}`);
  await expect(row).toBeVisible({ timeout: 30_000 });
  const field = page.getByTestId("txn-edit-payee");
  await openVia(page, row.getByRole("button", { name: /^Edit / }), field);
  const more = page.locator('[data-testid="txn-edit-form"] details.txn-form-details');
  const description = page.getByTestId("txn-edit-description");
  // The form can re-render while it opens and drop a value filled too early
  // (seen once on the payee box), so fill until both hold the value and save
  // again while the form is still open.
  await expect.poll(async () => {
    if (!(await page.getByTestId("txn-edit-form").isVisible().catch(() => false))) return true;
    if ((await field.inputValue().catch(() => "")) !== value) await field.fill(value).catch(() => {});
    if (!(await more.evaluate(el => el.open).catch(() => true))) await more.locator("summary").first().click().catch(() => {});
    if ((await description.inputValue().catch(() => "")) !== value) await description.fill(value).catch(() => {});
    if ((await field.inputValue().catch(() => "")) === value && (await description.inputValue().catch(() => "")) === value) {
      await page.getByTestId("txn-edit-save").click({ timeout: 5_000 }).catch(() => {});
    }
    return !(await page.getByTestId("txn-edit-form").isVisible().catch(() => false));
  }, { timeout: 60_000, intervals: [500, 1000, 2000] }).toBe(true);
  const renamePrompt = page.getByRole("dialog").filter({ hasText: "Always show" });
  if (await renamePrompt.isVisible({ timeout: 5_000 }).catch(() => false)) await renamePrompt.getByRole("button", { name: "Cancel" }).click();
  await expect(row).toContainText(value, { timeout: 30_000 });
}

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
      // While the page is still starting there is neither a gate nor an app, so
      // a missing gate alone does not mean that the guest is in.
      if (await guestPage.locator("#cf-applock-gate").isVisible().catch(() => true)) return false;
      return guestPage.locator("#main[data-route]").first().isVisible().catch(() => false);
    }, { timeout: 60_000, intervals: [1000, 2000] }).toBe(true);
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

    // A member's offline edit that meets the owner's edit of the same
    // transaction waits for the member's decision (git-like sync): neither
    // edit is pushed over the other, and the one not chosen goes away only
    // by that decision.
    await nav(guestPage, "/transactions");
    const sharedRow = guestPage.locator('tr[data-testid^="txn-row-"]').filter({ hasText: `Owner bagel ${suffix}` }).first();
    const sharedID = (await sharedRow.getAttribute("data-testid")).slice("txn-row-".length);
    await guestContext.setOffline(true);
    await editPayee(guestPage, sharedID, `Guest edit ${suffix}`);
    await editPayee(app, sharedID, `Owner edit ${suffix}`);
    await waitForSync(app);
    await guestContext.setOffline(false);
    console.log("shared: member reconnected after a competing edit");
    const payeeOn = async page => {
      const text = await page.getByTestId(`txn-row-${sharedID}`).innerText().catch(() => "");
      return text.includes(`Guest edit ${suffix}`) ? "guest" : text.includes(`Owner edit ${suffix}`) ? "owner" : "";
    };
    const badge = guestPage.getByTestId("sync-conflicts-badge");
    let lastConflict = "";
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      const state = await syncState(guestPage);
      const count = await badge.getAttribute("data-count", { timeout: 2_000 }).catch(() => "");
      const seen = `${state.state}:${state.message || ""} badge=${count}`;
      if (seen !== lastConflict) { console.log("shared: after the competing edit", seen); lastConflict = seen; }
      return count;
    }, { timeout: 180_000, intervals: [1000, 2000] }).toBe("1");
    // Until the member decides, each device still shows its own edit.
    await nav(app, "/transactions");
    await nav(guestPage, "/transactions");
    expect(await payeeOn(app)).toBe("owner");
    expect(await payeeOn(guestPage)).toBe("guest");
    // The member opens the decision, sees both payees, and keeps the owner's.
    await dismissRenamePrompt(guestPage);
    await badge.click();
    await expect(guestPage.getByTestId("sync-conflicts-screen")).toBeVisible({ timeout: 30_000 });
    const conflictRow = guestPage.getByTestId(`sync-conflict-row-transactions-${sharedID}`);
    await expect(conflictRow).toBeVisible({ timeout: 30_000 });
    await conflictRow.click();
    // The row names the record; its two payees show in the decision beside it.
    const detail = guestPage.getByTestId("sync-conflict-detail");
    await expect(detail).toContainText(`Guest edit ${suffix}`, { timeout: 30_000 });
    await expect(detail).toContainText(`Owner edit ${suffix}`);
    await detail.getByTestId("sync-conflict-keep-theirs").click();
    await expect(badge).toBeHidden({ timeout: 60_000 });
    // Back to the ledger the way a person goes, by the sidebar link.
    await guestPage.getByRole("link", { name: /^Transactions/ }).first().click();
    await expect(guestPage.locator('#main[data-route="/transactions"]').first()).toBeVisible({ timeout: 30_000 });
    let lastSettled = "";
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      const states = await Promise.all([syncState(app), syncState(guestPage)]);
      const seen = `${states.map(s => `${s.state}:${s.message || ""}`).join(" | ")} ${await payeeOn(app)}/${await payeeOn(guestPage)}`;
      if (seen !== lastSettled) { console.log("shared: after the member's decision", seen); lastSettled = seen; }
      return states.every(s => s.state === "synced") && (await payeeOn(app)) === "owner" && (await payeeOn(guestPage)) === "owner";
    }, { timeout: 180_000, intervals: [1000, 2000] }).toBe(true);
    console.log("shared: member and owner settled on the owner's edit by the member's decision");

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
    }, { timeout: 120_000, intervals: [1000, 2000] }).toBe("access-ended");
    // The removed member is told calmly, in plain English, what happened and
    // what to do, and never sees the server's raw error.
    const pulse = guestPage.getByTestId("sync-pulse");
    await expect(pulse).toHaveAttribute("aria-label", new RegExp(`You no longer have access to ${owner.username}'s household\\. Ask ${owner.username} to invite you again\\.`));
    await expect(pulse).not.toHaveAttribute("aria-label", /workspace not found|key wraps/);
    await guestPage.reload();
    await expect.poll(async () => {
      await unlockGuest(guestPage);
      return guestPage.getByTestId("sync-pulse").getAttribute("data-sync-state", { timeout: 2_000 }).catch(() => "");
    }, { timeout: 60_000, intervals: [1000, 2000] }).toBe("access-ended");
    console.log("shared: removed guest is told plainly that access ended");
    await nav(guestPage, "/transactions");
    await expect(guestPage.getByText(`After removal ${suffix}`, { exact: true })).toHaveCount(0);
    console.log("shared: removed guest can no longer sync");
  } finally {
    await guestPage.screenshot({ path: test.info().outputPath("guest.png") }).catch(() => {});
    await guestContext.close();
  }
});
