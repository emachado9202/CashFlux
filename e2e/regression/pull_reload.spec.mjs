// pull_reload.spec.mjs — a long pull down from the top of the page reloads the
// app; a short pull, a pull from a scrolled page and a pull over an open dialog
// do not. Touches are dispatched as TouchEvents on #main, the app's scroller.
import { test, expect, openAddTransaction } from "./fixtures.mjs";

test.use({ hasTouch: true });

// pull drags one finger from y=100 down to toY (in steps) and releases it, and
// returns what the indicator said at the bottom of the pull.
async function pull(app, toY) {
  return app.evaluate(async (toY) => {
    const target = document.getElementById("main");
    const fire = (type, y) => {
      const touch = new Touch({ identifier: 1, target, clientX: 200, clientY: y });
      const live = type === "touchend" ? [] : [touch];
      target.dispatchEvent(new TouchEvent(type, {
        bubbles: true, cancelable: true, touches: live, targetTouches: live, changedTouches: [touch],
      }));
    };
    fire("touchstart", 100);
    for (let y = 115; y <= toY; y += 15) {
      fire("touchmove", y);
      await new Promise((r) => setTimeout(r, 16));
    }
    const label = document.querySelector("#cf-pull-reload .cf-pull-label")?.textContent ?? "";
    fire("touchend", toY);
    return label;
  }, toY);
}

async function navigationCount(app) {
  return app.evaluate(() => Number(sessionStorage.getItem("e2e-loads") || 0));
}

test.describe("pull to reload", () => {
  test.beforeEach(async ({ app }) => {
    // Count page loads, so a reload is observed rather than inferred.
    await app.addInitScript(() => {
      sessionStorage.setItem("e2e-loads", String(Number(sessionStorage.getItem("e2e-loads") || 0) + 1));
    });
    await app.reload();
    await expect(app.locator("#main")).toBeVisible();
  });

  test("a short pull springs back without reloading", async ({ app }) => {
    const before = await navigationCount(app);
    expect(await pull(app, 160)).toBe("Pull down to reload");
    await app.waitForTimeout(800);
    expect(await navigationCount(app)).toBe(before);
  });

  test("a long pull past the threshold reloads", async ({ app }) => {
    const before = await navigationCount(app);
    expect(await pull(app, 320)).toBe("Release to reload");
    await expect.poll(() => navigationCount(app).catch(() => before), { timeout: 15_000 }).toBe(before + 1);
  });

  test("a pull from a scrolled page does nothing", async ({ app }) => {
    const before = await navigationCount(app);
    const scrolled = await app.evaluate(() => {
      const main = document.getElementById("main");
      // The hermetic seed may not fill the screen; a spacer guarantees a scroll.
      const spacer = document.createElement("div");
      spacer.style.height = "3000px";
      main.appendChild(spacer);
      // The app scrolls smoothly; an instant jump lands before the pull.
      main.scrollTo({ top: 200, behavior: "instant" });
      return main.scrollTop > 0;
    });
    expect(scrolled, "#main should scroll").toBe(true);
    expect(await pull(app, 320)).toBe("");
    await app.waitForTimeout(800);
    expect(await navigationCount(app)).toBe(before);
  });

  test("a pull over an open dialog does nothing", async ({ app }) => {
    await openAddTransaction(app, app.getByTestId("txn-add-category"));
    const before = await navigationCount(app);
    expect(await pull(app, 320)).toBe("");
    await app.waitForTimeout(800);
    expect(await navigationCount(app)).toBe(before);
    await expect(app.getByTestId("txn-add-category")).toBeVisible();
  });
});
