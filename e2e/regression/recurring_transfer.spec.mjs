// recurring_transfer.spec.mjs — a recurring item can be a transfer between two
// of the household's accounts: the form asks From and To, hides the category,
// the lists show where the money goes, and marking it paid writes a transfer.
import { test, expect, nav, choosePicker, pickerOptions } from "./fixtures.mjs";

async function openNewRecurring(app) {
  await nav(app, "/recurring");
  await app.getByTestId("recurring-add").click();
  await expect(app.getByTestId("recurring-form")).toBeVisible();
}

test.describe("recurring transfers", () => {
  test("a transfer asks From and To, hides the category, and the list shows the destination", async ({ app }) => {
    await openNewRecurring(app);
    await app.getByTestId("rec-label").fill("Pay down the loan");
    await expect(async () => {
      await app.getByTestId("rec-dir-transfer").click();
      await expect(app.getByTestId("rec-category")).toHaveCount(0, { timeout: 2000 });
    }).toPass();
    const from = app.getByTestId("rec-account");
    const to = app.getByTestId("rec-transfer-to");
    await expect(to).toBeVisible();

    // Saving without a destination says what is missing.
    const source = await choosePicker(app, from, { index: 0 });
    await app.getByTestId("rec-amount").fill("450");
    await app.getByTestId("recurring-nextdue").fill("2026-07-10");
    await app.getByTestId("rec-save").click();
    await expect(app.getByTestId("recurring-form").getByRole("alert")).toHaveText("Choose the account the money goes to.");

    // The destination list never offers the source account.
    const destinations = await pickerOptions(app, to);
    expect(destinations.map((o) => o.value)).not.toContain(source.value);
    await app.keyboard.press("Escape");
    const destination = await choosePicker(app, to, { index: 0 });
    await app.getByTestId("rec-save").click();
    await expect(app.getByTestId("recurring-form")).toHaveCount(0);

    const chip = app.locator('[data-testid^="rhy-transfer-to-"]').first();
    await expect(chip).toContainText(destination.name);

    // Editing reopens it as a transfer with both accounts.
    const id = (await chip.getAttribute("data-testid")).replace("rhy-transfer-to-", "");
    await app.getByTestId(`recurring-menu-${id}`).click();
    await app.getByTestId(`recurring-edit-${id}`).click();
    await expect(app.getByTestId("recurring-form")).toBeVisible();
    await expect(app.getByTestId("rec-dir-transfer")).toHaveAttribute("aria-checked", "true");
    await expect(app.getByTestId("rec-account")).toContainText(source.name);
    await expect(app.getByTestId("rec-transfer-to")).toContainText(destination.name);
    await expect(app.getByTestId("rec-category")).toHaveCount(0);
    // The panel can swallow a click while it is still animating open.
    await expect(async () => {
      await app.getByTestId("rec-cancel").click();
      await expect(app.getByTestId("recurring-form")).toHaveCount(0, { timeout: 2000 });
    }).toPass();
    await expect(app.locator(".flip-backdrop.show")).toHaveCount(0);

    // Marking the occurrence paid writes one transfer: out of the source, into
    // the destination.
    await app.getByTestId(`rhy-ag-markpaid-recurring:${id}`).click();
    await nav(app, "/transactions");
    // The ledger shows a transfer pair as one row naming both accounts.
    const rows = app.locator('tr[data-testid^="txn-row-"]', { hasText: "Pay down the loan" });
    await expect(rows).toHaveCount(1);
    await expect(rows).toContainText(`${source.name} → ${destination.name}`);
  });
});
