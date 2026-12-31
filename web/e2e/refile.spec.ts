import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

for (const colorScheme of ["dark", "light"] as const) {
  test(`reviewing a move on a phone in ${colorScheme} mode`, async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 640 });
    await page.emulateMedia({ colorScheme });
    await page.goto("/watch?mock=normal");
    await page.getByRole("region", { name: "Everything" }).getByRole("button", { name: "Select" }).click();
    await page.getByRole("checkbox", { name: "Otter & Bean" }).check();
    await page.getByRole("button", { name: "More", exact: true }).click();
    const open = page.getByRole("button", { name: "Move", exact: true });
    await open.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "Move action", exact: true }).selectOption("another");
    await dialog.getByRole("combobox", { name: "Target library", exact: true }).selectOption("2");
    await expect(dialog.getByRole("button", { name: "Move" })).toBeEnabled();
    expect(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(open).toBeFocused();
  });
}
