import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

test("review a library import on a phone", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await page.goto("/videos?mock=normal");
  await page.getByRole("button", { name: "Import from disk" }).click();
  const sheet = page.getByRole("dialog");
  await sheet.getByLabel("Folder inside the library").fill("Trips");
  await sheet.getByRole("button", { name: "Scan folder" }).click();
  await expect(sheet.getByText("Already known.")).toBeVisible();
  await sheet.getByRole("checkbox", { name: "Harbour" }).check();
  await expect(sheet.getByRole("checkbox", { name: /Allow dlish/ })).not.toBeChecked();
  expect(await sheet.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await sheet.getByRole("button", { name: "Import selected (1)" }).click();
  await expect(sheet.getByText("Recorded 1 of 1 selected.")).toBeVisible();
  await sheet.getByRole("button", { name: "Done" }).click();
  await expect(sheet).toHaveCount(0);
});
