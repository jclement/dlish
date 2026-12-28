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
  await expect(sheet.getByText(/Old Harbour.mkv, Old Harbour.nfo/)).toBeVisible();
  expect(await sheet.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await sheet.getByRole("button", { name: "Import selected (1)" }).click();
  await expect(sheet.getByText("Recorded 1 of 1 selected.")).toBeVisible();
  await sheet.getByRole("button", { name: "Done" }).click();
  await expect(sheet).toHaveCount(0);
});

test("page through 150 videos and their report on a phone", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 });
  await page.route("**/api/v1/imports/*", async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch();
    const { data } = await response.json();
    data.entries = Array.from({ length: 150 }, (_, i) => ({
      ...data.entries[0],
      title: `Trip ${i}`,
      path: `Trip ${i}.mp4`,
      saved: data.phase === "done" && (i === 0 || i === 149),
    }));
    await route.fulfill({ response, json: { data } });
  });
  await page.goto("/videos?mock=normal");
  await page.getByRole("button", { name: "Import from disk" }).click();
  const sheet = page.getByRole("dialog");
  await sheet.getByRole("button", { name: "Scan folder" }).click();
  await sheet.getByLabel("Trip 0", { exact: true }).check();
  const next = sheet.getByRole("button", { name: "Next" });
  await next.click();
  await expect(sheet.getByText("Page 2 of 3")).toBeInViewport();
  await next.click();
  await sheet.getByLabel("Trip 149", { exact: true }).check();
  await sheet.getByRole("searchbox").fill("Trip 0");
  await sheet.getByRole("button", { name: "Import selected (2)" }).click();
  await expect(sheet.getByText("Recorded 2 of 2 selected.")).toBeInViewport();
  await next.click();
  await next.click();
  await expect(sheet.getByText("Page 3 of 3")).toBeInViewport();
  await expect(sheet.getByRole("listitem").filter({ hasText: "Trip 149" })).toContainText("Recorded");
});
