// Selecting and deleting in real browsers: with a thumb, with Shift and with the keyboard alone.
import AxeBuilder from "@axe-core/playwright";
import { expect, type Locator, type Page, test } from "@playwright/test";

const OTTER = "/subscriptions?mock=normal&show=117";

async function problems(page: Page) {
  const { violations } = await new AxeBuilder({ page }).analyze();
  return violations.map(({ id, nodes }) => `${id}: ${nodes.map((node) => node.target.join(" ")).join(", ")}`);
}

async function boxOf(locator: Locator) {
  const box = await locator.boundingBox();
  if (!box) throw new Error("it is not on screen");
  return box;
}

test("the bar is under the thumb, and the next press there deletes nothing", async ({ page }) => {
  await page.goto("/watch?mock=normal");
  const everything = page.getByRole("region", { name: "Everything" });
  await everything.getByRole("button", { name: "Select" }).click();
  const card = page.getByRole("checkbox", { name: "Otter & Bean" });
  await card.click();
  await expect(card).toBeChecked();
  await expect(page).toHaveURL(/\/watch\?/); // the link below rests
  const bar = page.getByRole("region", { name: "Selection" });
  await expect(bar.getByText("1 selected")).toBeVisible();
  for (const width of [320, page.viewportSize()?.width ?? 390]) {
    await page.setViewportSize({ width, height: 844 });
    const edge = await boxOf(bar);
    expect(edge.y + edge.height).toBeGreaterThanOrEqual(843);
    for (const button of await bar.getByRole("button").all()) {
      const box = await boxOf(button);
      expect(Math.min(box.width, box.height)).toBeGreaterThanOrEqual(44);
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(width);
    }
  }
  expect(await problems(page)).toEqual([]);

  const more = bar.getByRole("button", { name: "More", exact: true });
  if (await more.isVisible()) await more.click();
  const remove = await boxOf(bar.getByRole("button", { name: "Delete" }));
  const [x, y] = [remove.x + remove.width / 2, remove.y + remove.height / 2];
  await page.mouse.click(x, y);
  const sheet = page.getByRole("dialog", { name: "Delete Otter & Bean?" });
  const go = sheet.getByRole("button", { name: /^Delete \d+ videos$/ });
  await expect(sheet.getByRole("button", { name: "Keep everything" })).toBeFocused();
  await expect(go).toBeInViewport();
  const danger = await boxOf(go);
  expect(x > danger.x && x < danger.x + danger.width && y > danger.y && y < danger.y + danger.height).toBe(
    false,
  );
  await expect(go).toBeEnabled();
  expect(await problems(page)).toEqual([]);
  await page.emulateMedia({ colorScheme: "dark" });
  expect(await problems(page)).toEqual([]);
  await page.mouse.click(x, y);
  await expect(sheet).toBeHidden();
  await expect(bar.getByText("1 selected")).toBeVisible();
  // Escape closes the question first, and only then ends selecting.
  // A press in the instant between the question vanishing and its close event is dropped.
  await expect(async () => {
    if (!(await sheet.isVisible())) await bar.getByRole("button", { name: "Delete" }).press("Enter");
    await expect(go).toBeVisible({ timeout: 1000 });
  }).toPass({ timeout: 15_000 });
  await page.keyboard.press("Escape");
  await expect(sheet).toBeHidden();
  await expect(bar.getByText("1 selected")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(bar).toBeHidden();
  await expect(everything.getByRole("button", { name: "Select" })).toBeFocused();
});

test("Shift selects a range, with the pointer and with the keyboard", async ({ page }) => {
  await page.goto("/videos?mock=normal&state=have");
  await page.getByRole("button", { name: "Select" }).press("Enter");
  const boxes = page.getByRole("checkbox");
  await boxes.nth(1).click();
  await boxes.nth(3).click({ modifiers: ["Shift"] });
  await expect(page.getByText("3 selected")).toBeVisible();
  await boxes.nth(5).focus();
  await page.keyboard.press("Shift+Space");
  await expect(page.getByText("5 selected")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("a show goes with its files, and every page says how far that is", async ({ page }) => {
  await page.goto(OTTER);
  const keep = page.getByRole("button", { name: "Unsubscribe, keep the videos" });
  const remove = page.getByRole("button", { name: "Delete the show and its files" });
  await expect(keep).toBeVisible();
  await remove.press("Enter");
  const go = page.getByRole("button", { name: /^Delete \d+ videos$/ });
  await expect(page.getByRole("region", { name: "Videos that go" })).toBeVisible();
  await expect(go).toBeEnabled();
  await go.press("Enter");
  await expect(page.getByText(/^Deleting \d+ videos$/)).toBeVisible();
  const stop = await boxOf(page.getByRole("button", { name: "Stop deleting" }));
  expect(Math.min(stop.width, stop.height)).toBeGreaterThanOrEqual(44);
  expect(await problems(page)).toEqual([]);
  await page.getByRole("link", { name: "Watch", exact: true }).click();
  await expect(page.getByText(/^Deleting \d+ videos$/)).toBeHidden({ timeout: 15_000 });
  await expect(page.getByRole("link", { name: /Otter & Bean/ })).toHaveCount(0);
});
