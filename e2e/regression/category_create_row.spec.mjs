// category_create_row.spec.mjs — the shared category picker's "Create …" row opens the
// new-category panel with the typed name, on every surface that offers it.
//
// It guards a real-browser-only failure: GoWebComponents v8 drops a parent's state update
// made right after a child's in the same tick, so a create handler that set its own name
// first left the panel shut, and the fake wasm renderer cannot see that.
import { test, expect, nav, openAddTransaction } from "./fixtures.mjs";

// createFromPicker opens the picker behind trigger, types name and chooses its create row,
// then expects the create panel to open holding that name.
async function createFromPicker(app, trigger, name) {
  const id = await trigger.getAttribute("id");
  await trigger.click();
  await app.locator(`#${id}-search`).fill(name);
  await app.locator(`#${id}-create`).click();
  await expect(app.locator(`#${id}-listbox`)).toHaveCount(0);
  await expect(app.getByTestId("catpick")).toBeVisible();
  await expect(app.getByTestId("catpick-search")).toHaveValue(name);
}

async function closeCreatePanel(app) {
  await app.getByTestId("catpick-close").click();
  await expect(app.getByTestId("catpick")).toHaveCount(0);
}

test.describe("category picker: the create row", () => {
  test("Quick add opens the panel pre-filled, and + still opens it empty afterwards", async ({ app }) => {
    await openAddTransaction(app, app.getByTestId("txn-add-category"));
    await createFromPicker(app, app.getByTestId("txn-add-category"), "Garden tools");
    await closeCreatePanel(app);
    await app.getByTestId("txn-add-newcat-toggle").click();
    await expect(app.getByTestId("catpick")).toBeVisible();
    await expect(app.getByTestId("catpick-search")).toHaveValue("");
  });

  test("a split line opens the panel pre-filled", async ({ app }) => {
    await nav(app, "/transactions");
    let row;
    for (let i = 6; i < 12; i++) {
      row = app.locator('tr[data-testid^="txn-row-"]').nth(i);
      await row.scrollIntoViewIfNeeded();
      await row.locator('[data-testid^="txn-kebab-"]').click();
      if (await row.locator('[data-testid="txn-split-open"]').isVisible()) break;
      await app.keyboard.press("Escape");
    }
    await row.locator('[data-testid="txn-split-open"]').click();
    await expect(app.getByTestId("split-editor")).toBeVisible();
    await app.waitForTimeout(600); // past the FlipPanel flip
    await createFromPicker(app, app.getByTestId("split-cat-1"), "Split extras");
  });

  test("the bulk bar opens the panel pre-filled", async ({ app }) => {
    await nav(app, "/transactions");
    const box = app.locator('tr[data-testid^="txn-row-"]').nth(2).locator("input[type=checkbox]");
    await expect
      .poll(async () => {
        if (!(await box.isChecked())) await box.click().catch(() => {});
        return box.isChecked();
      }, { timeout: 20_000 })
      .toBe(true);
    await createFromPicker(app, app.getByTestId("bulk-category-picker"), "Bulk extras");
  });

  test("the add-rule form opens the panel pre-filled", async ({ app }) => {
    await nav(app, "/rules");
    const form = app.getByTestId("rule-add-form").last();
    await form.scrollIntoViewIfNeeded();
    await createFromPicker(app, form.getByTestId("rule-add-category-select"), "Rule extras");
  });
});
