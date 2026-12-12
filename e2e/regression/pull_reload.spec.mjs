// pull_reload.spec.mjs — a long pull down from the top of the page reloads the
// app; a short pull, a pull from a scrolled page and a pull over an open dialog
// do not. Touches are dispatched as TouchEvents on #main, the app's scroller.
import { test, expect, openAddTransaction } from "./fixtures.mjs";

test.use({ hasTouch: true });

// pull drags one finger from y=100 down to toY (in steps) and releases it, and
// returns what the indicator said at the bottom of the pull.
async function pull(app, toY) {
  const path = [];
  for (let y = 115; y <= toY; y += 15) path.push(y);
  return pullPath(app, path);
}

// pullPath drags one finger from y=100 through each y in path and releases it,
// and returns what the indicator said just before release.
async function pullPath(app, path) {
  return app.evaluate(async (path) => {
    const target = document.getElementById("main");
    const fire = (type, y) => {
      const touch = new Touch({ identifier: 1, target, clientX: 200, clientY: y });
      const live = type === "touchend" ? [] : [touch];
      target.dispatchEvent(new TouchEvent(type, {
        bubbles: true, cancelable: true, touches: live, targetTouches: live, changedTouches: [touch],
      }));
    };
    fire("touchstart", 100);
    for (const y of path) {
      fire("touchmove", y);
      await new Promise((r) => setTimeout(r, 16));
    }
    const label = document.querySelector("#cf-pull-reload .cf-pull-label")?.textContent ?? "";
    fire("touchend", path[path.length - 1] ?? 100);
    return label;
  }, path);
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

  test("crossing the threshold taps once, and again after backing off", async ({ app }) => {
    await app.evaluate(() => {
      window.__taps = [];
      navigator.vibrate = (ms) => { window.__taps.push(ms); return true; };
    });
    const down = [], up = [];
    for (let y = 115; y <= 320; y += 15) down.push(y);
    for (let y = 305; y >= 130; y -= 15) up.push(y);
    // Down past the threshold, back up, down again, then back up and let go:
    // two crossings, two taps, and no reload.
    const before = await navigationCount(app);
    expect(await pullPath(app, [...down, ...up, ...down, ...up])).toBe("Pull down to reload");
    expect(await app.evaluate(() => window.__taps)).toEqual([10, 10]);
    await app.waitForTimeout(800);
    expect(await navigationCount(app)).toBe(before);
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

test.describe("no zoom on touch screens", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 844 } });

  // iOS zooms into any focused field whose text is under 16px.
  test("form fields use at least 16px text", async ({ app }) => {
    await openAddTransaction(app, app.getByTestId("txn-add-category"));
    const sizes = await app.evaluate(() =>
      [...document.querySelectorAll("input:not([type=checkbox]):not([type=radio]):not([type=range]):not([type=file]):not([type=color]), select, textarea")]
        .filter((el) => el.offsetParent !== null)
        .map((el) => ({ name: el.getAttribute("aria-label") || el.name || el.id || el.type, size: parseFloat(getComputedStyle(el).fontSize) })));
    expect(sizes.length).toBeGreaterThan(0);
    expect(sizes.filter((f) => f.size < 16)).toEqual([]);
  });

  test("double-tap zoom is off", async ({ app }) => {
    expect(await app.evaluate(() => getComputedStyle(document.getElementById("main")).touchAction)).toBe("manipulation");
  });
});
