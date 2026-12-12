// card_charge_sign.spec.mjs — a credit card added with the amount owed typed as
// a positive number (as the form asks) books a purchase as more debt: $6,000
// owed plus $50 of gas is $6,050 owed. It used to show $5,950, because a card
// entered that way stored its debt as positive and a Money out paid it down.
import { test, expect, nav, openAddAccount, openAddTransaction, choosePicker, pickerOptions } from "./fixtures.mjs";

async function addCard(app, name, opening) {
  await nav(app, "/accounts");
  await openAddAccount(app);
  await app.getByTestId("account-add-name").fill(name);
  await app.getByTestId("account-type-select").selectOption("credit_card");
  await app.getByTestId("account-add-form").locator('input[type="number"]').first().fill(opening);
  await app.locator('button[form="account-add-form"]').click();
  await expect(app.getByTestId("account-add-form")).toHaveCount(0, { timeout: 15000 });
  await expect(app.locator(".bento-accounts .row", { hasText: name }).first()).toBeVisible({ timeout: 15000 });
}

async function spend(app, accountName, amount) {
  await openAddTransaction(app, app.getByTestId("txn-add-amount"));
  await app.getByTestId("txn-add-amount").fill(amount);
  await app.getByTestId("txn-add-direction-expense").click();
  await app.getByTestId("txn-add-payee").fill("Shell");
  const account = (await pickerOptions(app, app.getByTestId("txn-add-account"))).find((o) => o.name.includes(accountName));
  await app.keyboard.press("Escape");
  await choosePicker(app, app.getByTestId("txn-add-account"), { value: account.value });
  await app.locator("#txn-add-save").click();
  await expect(app.getByTestId("txn-add-dialog")).toHaveCount(0);
}

for (const typed of ["6000", "-6000"]) {
  test(`a card opened at ${typed} owes $6,050 after $50 of gas`, async ({ app }) => {
    const name = `Gas card ${typed}`;
    await addCard(app, name, typed);
    await spend(app, name, "50");
    await nav(app, "/accounts");
    const row = app.locator(".bento-accounts .row", { hasText: name }).first();
    await expect(row).toContainText("($6,050.00)");
    await expect(row).not.toContainText("5,950");
  });
}
