// The main path in a real browser, and an accessibility check of every screen in light and dark.
import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

const DEPOT = "https://www.youtube.com/watch?v=MOCK-new";
const add = (url: string) => `/add?mock=normal&url=${encodeURIComponent(url)}`;

test.beforeEach(({ page }) => {
  // A script error or a blocked request fails the test, whatever the screen looks like.
  page.on("pageerror", (error) => {
    throw error;
  });
  page.on("console", (message) => {
    if (/Content Security Policy/i.test(message.text())) throw new Error(message.text());
  });
});

test("from first run to a video in its library", async ({ page }) => {
  await page.goto("/?mock=first-run");
  await page.getByLabel("Name").fill("sam");
  await page.getByLabel("Password", { exact: true }).fill("a long one");
  await page.getByRole("button", { name: "Create the account" }).click();
  await expect(page.getByText("Nothing here yet")).toBeVisible();

  await page.getByLabel("Link to a video, playlist or channel").fill(DEPOT);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Full set at the Eastgate depot" })).toBeVisible();
  const download = page.getByRole("button", { name: "Download", exact: true });
  await expect(download).toBeInViewport();
  await download.click();
  await expect(page.getByRole("heading", { name: "Downloading now" })).toBeVisible();
  // Progress comes over the real event stream.
  await expect(page.getByText(/^[1-9]\d?%$/).first()).toBeVisible({ timeout: 15_000 });
});

test("a rule moves, and the tester answers at once", async ({ page }) => {
  await page.goto("/libraries?mock=normal");
  const rules = page.getByRole("region", { name: "Rules" }).getByRole("listitem");
  await expect(rules.nth(1)).toContainText("Fits: the channel is Night Bus Sessions");
  await page.getByRole("button", { name: "Move rule 2 up" }).click();
  await expect(rules.nth(0)).toContainText("Fits: the channel is Night Bus Sessions");
});

test("the sheet closes with Escape and gives the focus back", async ({ page }) => {
  await page.goto("/?mock=normal");
  const link = page.getByRole("link", { name: "Soup from the back of the fridge" }).first();
  await link.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(link).toBeFocused();
});

test("a phone shows one subscription at a time", async ({ page, isMobile }) => {
  await page.goto("/subscriptions?mock=normal");
  await page.getByRole("link", { name: /Kettle Physics/ }).click();
  await expect(page).toHaveURL(/show=118/); // SCREENS opens it by this number
  await expect(page.getByText("The last check failed.")).toBeVisible();
  const back = page.getByRole("link", { name: "Back to all subscriptions" });
  if (!isMobile) return expect(back).toBeHidden();
  await back.click();
  await expect(page.getByRole("link", { name: /Gravel Almanac/ })).toBeVisible();
});

test("a channel is subscribed to with the keyboard alone", async ({ page }) => {
  await page.goto(add("https://www.youtube.com/playlist?list=PLMOCK"));
  // The button has the focus as soon as the preview is there.
  const subscribe = page.getByRole("button", { name: /^Subscribe and download \d+$/ });
  await expect(subscribe).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "River stories" })).toBeVisible();
  await page.getByRole("button", { name: "Pause" }).press("Enter");
  await expect(page.getByRole("button", { name: "Resume" })).toBeVisible();
});

test("a limit says what it deletes, and a video goes only after a yes, by keyboard", async ({ page }) => {
  await page.goto("/subscriptions?mock=normal&show=117");
  await page.getByRole("button", { name: "Change what it keeps" }).press("Enter");
  await expect(page.getByRole("checkbox", { name: "Shorts" })).toBeFocused();
  expect(await problems(page)).toEqual([]);
  await page.getByLabel("Only the newest").fill("1");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("button", { name: "Go back" })).toBeFocused();
  expect(await problems(page)).toEqual([]);
  await page.getByRole("button", { name: /^Delete \d+ videos? and save$/ }).press("Enter");
  await expect(page.getByText(/^Keep only the newest video/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Change what it keeps" })).toBeFocused();

  await page.goto("/?mock=normal&item=102");
  const sheet = page.getByRole("dialog");
  await sheet.getByRole("button", { name: "Delete the video" }).press("Enter");
  await expect(sheet.getByRole("button", { name: "Keep it" })).toBeFocused();
  expect(await problems(page)).toEqual([]);
  await sheet.getByRole("button", { name: "Delete", exact: true }).press("Enter");
  await expect(sheet.getByText("This was deleted.")).toBeVisible();
});

const SCREENS: Record<string, string> = {
  home: "/?mock=normal",
  failures: "/?mock=failures",
  "out of date": "/?mock=stale",
  "disk full": "/?mock=full",
  "wants a sign-in": "/?mock=sign-in",
  "library away": "/?mock=unmounted",
  "held subscription": "/subscriptions?mock=sign-in",
  "empty playlist": add("https://www.youtube.com/playlist?list=EMPTY"),
  empty: "/?mock=empty",
  add: add(DEPOT),
  playlist: add("https://www.youtube.com/playlist?list=PLMOCK"),
  channel: add("https://www.youtube.com/@MOCK"),
  subscriptions: "/subscriptions?mock=normal",
  "one subscription": "/subscriptions?mock=normal&show=118",
  "no subscriptions": "/subscriptions?mock=empty",
  "not a video": add("https://intranet.example/q3?fail=unsupported"),
  cookies: "/cookies?mock=normal&site=youtube.com",
  videos: "/videos?mock=normal",
  libraries: "/libraries?mock=normal",
  settings: "/settings?mock=normal",
  sheet: "/?mock=normal&item=102",
  "sign in": "/?mock=signed-out",
  "first run": "/?mock=first-run",
};

async function problems(page: Page) {
  const { violations } = await new AxeBuilder({ page }).analyze();
  return violations.map(({ id, nodes }) => `${id}: ${nodes.map((node) => node.target.join(" ")).join(", ")}`);
}

for (const [name, path] of Object.entries(SCREENS)) {
  test(`${name} is accessible in light and dark, and fits its width`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" });
    await page.goto(path);
    await expect(page.getByRole("heading").first()).toBeVisible();
    await page.waitForLoadState("load");
    await expect(page.getByText("Loading", { exact: true })).toHaveCount(0);
    expect(await problems(page)).toEqual([]);
    await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
    expect(await problems(page)).toEqual([]);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
    ).toBeLessThanOrEqual(0);
  });
}
