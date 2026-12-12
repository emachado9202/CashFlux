// recurring_form_fits.spec.mjs — the direction toggle of the Bills & recurring
// form (Money out / Money in / Transfer) gets a row of its own, so its three
// options sit on one line inside the form at any width. In one narrow grid
// column, iPhone Safari pushed Transfer past the form's right edge (Chromium
// wrapped the options onto a second line instead).
import { test, expect, nav } from "./fixtures.mjs";

for (const width of [375, 390, 430, 480, 540, 1440]) {
  test(`the direction toggle fits on one line at ${width}px`, async ({ app }) => {
    await app.setViewportSize({ width, height: 900 });
    await nav(app, "/recurring");
    await app.getByTestId("recurring-add").click();
    const form = app.locator("#recurring-form");
    await expect(app.getByTestId("rec-dir-transfer")).toBeVisible();
    const layout = await form.evaluate((f) => {
      const box = (el) => el.getBoundingClientRect();
      const options = ["rec-dir-out", "rec-dir-in", "rec-dir-transfer"].map((id) => box(f.querySelector(`[data-testid="${id}"]`)));
      const edge = Math.min(box(f).right, document.documentElement.clientWidth) + 0.5;
      return {
        oneLine: options.every((o) => o.top < options[0].bottom && o.bottom > options[0].top),
        inside: options.every((o) => o.left >= box(f).left - 0.5 && o.right <= edge),
      };
    });
    expect(layout).toEqual({ oneLine: true, inside: true });
  });
}
