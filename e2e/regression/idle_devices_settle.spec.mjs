// Two devices left open on one account must go quiet once synced. In
// production an iPhone and a Mac rewrote cashflux:smart-settings to each other
// about every 1.3 seconds: the live digest stamped its run, the stamp synced,
// and the other device re-ran the digest and stamped again. The suite's pinned
// clock hides that (both devices stamp the same instant), so these devices run
// on the real clock.
import { test, expect, nav } from "./fixtures.mjs";
import { startServer, createPasswordAccount, configureRemote, login, waitForSync, startWithAccount, addUniqueTransaction } from "./sv0_helpers.mjs";

let server;
test.beforeAll(async () => { server = await startServer(); });
test.afterAll(async () => { await server?.stop(); });

// openDevice opens a fresh browser profile on the real clock and waits for the
// app to report ready.
async function openDevice(browser, baseURL, label, lines, viewport) {
  const context = await browser.newContext({ baseURL, viewport });
  const page = await context.newPage();
  page.on("console", msg => {
    const text = msg.text();
    if (/ v2 /.test(text)) lines.push(`${label}: ${text}`);
  });
  await page.goto("/");
  await page.waitForFunction(() => document.documentElement.getAttribute("data-app-ready") === "true", null, { timeout: 45_000 });
  return { context, page };
}

test("two idle devices settle", async ({ browser, baseURL, request }) => {
  test.setTimeout(600000);
  const lines = [];
  const suffix = crypto.randomUUID().slice(0, 8);
  const username = `idle-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  const first = await openDevice(browser, baseURL, "first", lines, { width: 1280, height: 900 });
  await startWithAccount(first.page, `Account ${suffix}`);
  await configureRemote(first.page, server.origin);
  await login(first.page, username, password);
  await addUniqueTransaction(first.page, `Original ${suffix}`);
  await waitForSync(first.page);
  const second = await openDevice(browser, baseURL, "second", lines, { width: 390, height: 844 });
  await configureRemote(second.page, server.origin);
  await login(second.page, username, password);
  await waitForSync(second.page);
  try {
    for (const route of ["/", "/transactions"]) {
      await nav(first.page, route);
      await nav(second.page, route);
      await second.page.waitForTimeout(5000); // let navigation's own writes sync
      const before = lines.length;
      await second.page.waitForTimeout(30000);
      const during = lines.slice(before).filter(l => /turned into commits|read before the last pull/.test(l));
      expect(during, `devices kept committing on ${route}`).toEqual([]);
    }
    // Locally a sync round takes well under a second, so two devices answering
    // each other's stamps usually land on the same second and stop. Over the
    // internet they do not. Any rewrite of the SMART settings made from a value
    // read before a pull is that answer, however soon it stops here.
    const answered = lines.filter(l => /(turned into commits|read before the last pull).*smart-settings/.test(l));
    expect(answered, "a device rewrote the SMART settings after another device's run").toEqual([]);
  } finally {
    await first.context.close();
    await second.context.close();
  }
});
