// Bank notifications are turned on per device in Settings → Alerts. The app
// asks the browser for a push subscription and registers it with the server;
// whether it is on is read back from both, never from a synced setting.
//
// Chromium under test cannot reach a real push service, so the page's helper
// (web/push.js) is replaced by one that keeps a made-up subscription with real
// keys. The app, the bridge and the server are the real ones.
import { test, expect, nav } from "./fixtures.mjs";
import { startServer, createPasswordAccount, configureRemote, login, waitForSync, startWithAccount, reloadReady } from "./sv0_helpers.mjs";

let server;
test.beforeAll(async () => {
  process.env.CASHFLUX_SERVER_PUSH_CONTACT = "mailto:ops@example.com";
  server = await startServer();
});
test.afterAll(async () => {
  delete process.env.CASHFLUX_SERVER_PUSH_CONTACT;
  await server?.stop();
});

// fakeBrowserPush stands in for web/push.js. Its subscription lives in
// localStorage so it survives a reload, as a real one does.
function fakeBrowserPush() {
  const KEY = "__e2e_push_subscription";
  const b64url = (buffer) => btoa(String.fromCharCode(...new Uint8Array(buffer))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  const read = () => { try { return JSON.parse(localStorage.getItem(KEY) || "null"); } catch { return null; } };
  const describe = (sub) => ({
    supported: true, needsInstall: false, permission: sub ? "granted" : (localStorage.getItem(KEY + ":asked") ? "granted" : "default"),
    endpoint: sub?.endpoint || "", p256dh: sub?.p256dh || "", auth: sub?.auth || "", key: sub?.key || "", error: "",
  });
  const helper = {
    calls: [],
    state: async () => describe(read()),
    enable: async (publicKey) => {
      helper.calls.push("enable");
      localStorage.setItem(KEY + ":asked", "1");
      const pair = await crypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
      const sub = {
        endpoint: "https://fcm.googleapis.com/fcm/send/e2e-" + crypto.randomUUID(),
        p256dh: b64url(await crypto.subtle.exportKey("raw", pair.publicKey)),
        auth: b64url(crypto.getRandomValues(new Uint8Array(16))),
        key: publicKey,
      };
      localStorage.setItem(KEY, JSON.stringify(sub));
      return describe(sub);
    },
    disable: async () => {
      helper.calls.push("disable");
      const sub = read();
      localStorage.removeItem(KEY);
      return { ...describe(null), endpoint: sub?.endpoint || "" };
    },
  };
  Object.defineProperty(window, "cashfluxPush", { get: () => helper, set: () => {}, configurable: true });
}

// openAlerts opens Settings → Alerts. A click while the page is still
// rendering can be lost, so it clicks until the tab is the selected one.
async function openAlerts(page) {
  await nav(page, "/settings");
  const tab = page.locator(".settings-page .set-tab-strip button", { hasText: "Alerts" }).first();
  await expect.poll(async () => {
    if ((await tab.getAttribute("aria-selected").catch(() => null)) === "true") return true;
    await tab.click({ timeout: 5_000 }).catch(() => {});
    return (await tab.getAttribute("aria-selected").catch(() => null)) === "true";
  }, { timeout: 30_000, intervals: [500, 1000] }).toBe(true);
}

// openAlertsSettled opens Alerts and waits until it stays open. After a
// reload the app remounts Settings once its data has loaded, which returns to
// the first tab; a click made before that would be lost.
async function openAlertsSettled(page) {
  const tab = page.locator(".settings-page .set-tab-strip button", { hasText: "Alerts" }).first();
  await expect.poll(async () => {
    await openAlerts(page);
    await page.waitForTimeout(4000);
    return (await tab.getAttribute("aria-selected").catch(() => null)) === "true";
  }, { timeout: 60_000, intervals: [250] }).toBe(true);
}

// flip presses the switch until the row reports want. A click made while the
// page is still rendering can be lost (see openCloudSettings), so it is
// repeated, but only while the row still shows what it showed before: a
// second click on a switch that already moved would move it back.
async function flip(page, want) {
  const status = page.getByTestId("settings-push-status");
  const toggle = page.getByTestId("settings-push").getByRole("switch");
  const before = await status.textContent();
  await expect.poll(async () => {
    const now = (await status.textContent().catch(() => "")) || "";
    if (want.test(now)) return true;
    if (now === before) await toggle.click({ timeout: 5_000 }).catch(() => {});
    await expect(status).toHaveText(want, { timeout: 6_000 }).catch(() => {});
    return want.test((await status.textContent().catch(() => "")) || "");
  }, { timeout: 45_000, intervals: [250] }).toBe(true);
}

// signOutSettled is signOut, repeated while its confirmation is still up.
async function signOutSettled(page) {
  const button = page.getByRole("button", { name: "Sign out", exact: true });
  const confirm = page.locator("#cf-dialog-confirm");
  await expect.poll(async () => {
    if ((await button.count()) === 0) return true;
    if (await confirm.isVisible().catch(() => false)) await confirm.click({ timeout: 5_000 }).catch(() => {});
    else await button.first().click({ timeout: 5_000 }).catch(() => {});
    await expect(button).toHaveCount(0, { timeout: 8_000 }).catch(() => {});
    return (await button.count()) === 0;
  }, { timeout: 60_000, intervals: [250] }).toBe(true);
}

test("bank notifications turn on and off for this device", async ({ app: page, request }) => {
  test.setTimeout(240000);
  // Takes effect at the next load, which starting an empty workspace does.
  await page.addInitScript(fakeBrowserPush);
  const suffix = crypto.randomUUID().slice(0, 8);
  const username = `push-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  await startWithAccount(page, `Account ${suffix}`);

  const status = page.getByTestId("settings-push-status");
  const toggle = page.getByTestId("settings-push").getByRole("switch");
  const testButton = page.getByTestId("settings-push-test");

  // With no server there is nothing to turn on, and the row says why.
  await openAlerts(page);
  await expect(status).toHaveText(/Sign in and sync this household/);
  await expect(toggle).toHaveCount(0);

  await configureRemote(page, server.origin);
  await login(page, username, password);
  await waitForSync(page);
  await openAlerts(page);
  await expect(status).toHaveText("Off on this device.");
  await expect(toggle).toHaveAttribute("aria-checked", "false");
  await expect(testButton).toHaveCount(0);

  await flip(page, /^On for this device/);
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  await expect(testButton).toBeVisible();
  const endpoint = await page.evaluate(() => JSON.parse(localStorage.getItem("__e2e_push_subscription")).endpoint);

  // After a reload the row reads "on" from the browser and the server.
  await reloadReady(page);
  await waitForSync(page);
  await openAlertsSettled(page);
  await expect(status).toHaveText(/^On for this device/);
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem("__e2e_push_subscription")).endpoint)).toBe(endpoint);

  await flip(page, /^Off on this device\.$/);
  expect(await page.evaluate(() => localStorage.getItem("__e2e_push_subscription"))).toBeNull();
  await reloadReady(page);
  await waitForSync(page);
  await openAlertsSettled(page);
  await expect(status).toHaveText("Off on this device.");

  // Signing out takes this device's notifications with it.
  await flip(page, /^On for this device/);
  await page.locator(".settings-page .set-tab-strip button", { hasText: "Cloud" }).first().click();
  await signOutSettled(page);
  await expect.poll(() => page.evaluate(() => localStorage.getItem("__e2e_push_subscription")), { timeout: 30_000 }).toBeNull();
});

// The page's real helper (web/push.js), which the test above replaces.
test("the page's push helper answers for this browser and never rejects", async ({ app: page, context }) => {
  const state = await page.evaluate(() => window.cashfluxPush.state());
  expect(state).toMatchObject({ supported: true, needsInstall: false, endpoint: "", p256dh: "", auth: "", key: "", error: "" });
  expect(["default", "denied", "granted"]).toContain(state.permission);

  // Refused permission: no subscription, and no error to explain away.
  const refused = await page.evaluate(() => window.cashfluxPush.enable("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"));
  expect(refused.endpoint).toBe("");
  expect(typeof refused.error).toBe("string");

  // Allowed, where the browser honours it (headless Chromium keeps
  // notifications denied): it has no push service, so subscribing either
  // works or fails, and a failure comes back as a result, not a rejection.
  await context.grantPermissions(["notifications"]);
  const allowed = await page.evaluate(() => window.cashfluxPush.enable("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"));
  if (allowed.permission !== "granted") {
    expect(allowed.endpoint).toBe("");
  } else if (allowed.endpoint) {
    expect(allowed.key).toBe("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4");
    expect(allowed.p256dh).not.toBe("");
    expect(allowed.auth).not.toBe("");
  } else {
    expect(allowed.error).not.toBe("");
  }
  const off = await page.evaluate(() => window.cashfluxPush.disable());
  expect(off.error).toBe("");
  expect((await page.evaluate(() => window.cashfluxPush.state())).endpoint).toBe("");
});
