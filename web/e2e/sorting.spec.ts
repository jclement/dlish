import { expect, test } from "@playwright/test";

for (const keys of [false, true]) {
  test(`sort three videos by ${keys ? "keyboard" : "touch"} at 360 pixels`, async ({ browser }) => {
    const context = await browser.newContext({
      viewport: { width: 360, height: 760 },
      hasTouch: true,
      baseURL: test.info().project.use.baseURL,
    });
    try {
      const page = await context.newPage();
      await page.goto("/watch?mock=one-group");
      await page.getByRole("link", { name: /Sort \d+ videos/ }).tap();
      const left = page.getByText(/^\d+ of \d+ left$/);
      const n = Number((await left.innerText()).split(" ")[0]);
      expect(n).toBeGreaterThanOrEqual(3);
      for (let i = 0; i < 3; i++) {
        if (keys) await page.keyboard.press("1");
        else await page.getByRole("button", { name: /Weekend/ }).tap();
        await expect(left).toHaveText(`${n - i - 1} of ${n} left`);
        await expect(page.getByRole("button", { name: "Undo" })).toBeVisible();
      }
      await page.getByRole("link", { name: "Back to Watch" }).first().tap();
      await page.getByRole("button", { name: /^Weekend/ }).tap();
      await page.getByRole("button", { name: "Unwatched" }).tap();
      await expect(page).toHaveURL(/watched=no/);
      const cards = page.getByRole("region", { name: "Everything" });
      await cards
        .getByRole("button", { name: /More actions/ })
        .first()
        .tap();
      await page.getByRole("dialog").getByRole("button", { name: "Archive", exact: true }).tap();
      await page.getByRole("button", { name: /^Archive 1/ }).tap();
      await cards
        .getByRole("button", { name: /More actions/ })
        .first()
        .tap();
      await page.getByRole("dialog").getByRole("button", { name: "Bring back" }).tap();
      await expect(page.getByRole("button", { name: /^Archive 0/ })).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
    } finally {
      await context.close();
    }
  });
}
