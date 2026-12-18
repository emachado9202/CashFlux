// Two devices left open on one account must go quiet once synced. In
// production an iPhone and a Mac rewrote one record to each other about every
// 1.3 seconds; this guards the plain case, where nothing changes.
import { test, expect, boot, nav } from "./fixtures.mjs";
import { startServer, createPasswordAccount, configureRemote, login, waitForSync, startWithAccount, addUniqueTransaction } from "./sv0_helpers.mjs";

let server;
test.beforeAll(async () => { server = await startServer(); });
test.afterAll(async () => { await server?.stop(); });

function collect(page, label, lines) {
  page.on("console", msg => {
    const text = msg.text();
    if (/ v2 /.test(text)) lines.push(`${label}: ${text}`);
  });
}

test("two idle devices settle", async ({ app, browser, request }) => {
  test.setTimeout(600000);
  const lines = [];
  collect(app, "first", lines);
  const suffix = crypto.randomUUID().slice(0, 8);
  const username = `pp-${suffix}`, password = `CashFlux-${suffix}-Pass!`;
  await createPasswordAccount(request, server.origin, username, password);
  await startWithAccount(app, `Account ${suffix}`);
  await configureRemote(app, server.origin);
  await login(app, username, password);
  await addUniqueTransaction(app, `Original ${suffix}`);
  await waitForSync(app);
  const otherContext = await browser.newContext({ baseURL: new URL(app.url()).origin, viewport: { width: 390, height: 844 } });
  const other = await otherContext.newPage();
  collect(other, "second", lines);
  await boot(other);
  await configureRemote(other, server.origin);
  await login(other, username, password);
  await waitForSync(other);
  for (const route of ["/", "/transactions"]) {
    await nav(app, route);
    await nav(other, route);
    const before = lines.length;
    await other.waitForTimeout(30000);
    const during = lines.slice(before).filter(l => /turned into commits|read before the last pull/.test(l));
    expect(during, `devices kept committing on ${route}`).toEqual([]);
  }
  await otherContext.close();
});
