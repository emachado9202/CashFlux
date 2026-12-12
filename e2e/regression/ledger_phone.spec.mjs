// ledger_phone.spec.mjs — on a phone the Transactions ledger fits its card.
// A 580px table used to run past the card on an iPhone, with the amounts off
// screen. Each row is now a two-line card (description and amount, then date
// and category), and the header is a strip with select-all and sorting.
import { test, expect, nav } from "./fixtures.mjs";

for (const width of [320, 375, 402, 430]) {
  test.describe(`at ${width}px`, () => {
    test.use({ viewport: { width, height: 874 }, isMobile: true, hasTouch: true });

    test("every row, its amount and the sort strip stay inside the ledger card", async ({ app }) => {
      await nav(app, "/transactions");
      const rows = app.locator(".txn-table tbody tr.row");
      await expect(rows.first()).toBeVisible();
      const layout = await app.locator(".txn-table-card").evaluate((card) => {
        const edge = card.getBoundingClientRect().right + 0.5;
        const left = card.getBoundingClientRect().left - 0.5;
        const visible = (el) => el.getClientRects().length > 0;
        const out = [...card.querySelectorAll("thead th, tbody tr.row, tbody tr.row > td")]
          .filter(visible)
          .filter((el) => { const b = el.getBoundingClientRect(); return b.right > edge || b.left < left; })
          .map((el) => el.className);
        const row = card.querySelector("tbody tr.row");
        const r = row.getBoundingClientRect();
        const cell = (sel) => row.querySelector(sel).getBoundingClientRect();
        const desc = cell(".row-desc-cell"), amount = cell(".td-amount"), date = cell(".td-date"), menu = cell(".td-actions");
        return {
          out,
          scrollsSideways: card.scrollWidth > card.clientWidth + 1,
          amountBesideDescription: amount.top < desc.bottom && amount.left >= desc.right - 0.5,
          dateOnLineTwo: date.top >= desc.bottom - 0.5 && date.bottom <= r.bottom + 0.5,
          menuClearOfAmount: menu.left >= amount.right - 0.5,
        };
      });
      expect(layout).toEqual({ out: [], scrollsSideways: false, amountBesideDescription: true, dateOnLineTwo: true, menuClearOfAmount: true });
    });
  });
}

test.describe("phone sort strip", () => {
  test.use({ viewport: { width: 402, height: 874 }, isMobile: true, hasTouch: true });

  test("sorting by amount still works from the strip", async ({ app }) => {
    await nav(app, "/transactions");
    const amountSort = app.locator(".txn-table thead th.td-amount button.th-sort");
    await expect(amountSort).toBeVisible();
    await amountSort.click();
    await expect(app.locator(".txn-table thead th.td-amount")).not.toHaveAttribute("aria-sort", "none");
    await expect(app.locator(".txn-table thead th.td-cat")).toBeHidden();
  });
});
