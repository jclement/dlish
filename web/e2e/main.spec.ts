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

test("a video plays, seeks by keyboard, shows captions and goes on where it was", async ({ page }) => {
  const at = () => page.evaluate(() => document.querySelector("video")?.currentTime ?? -1);
  await page.goto("/watch?mock=normal");
  await page.getByRole("link", { name: /Go on watching/ }).click();
  await expect(page.getByRole("region", { name: "Player" })).toBeVisible();
  await expect.poll(at).toBeGreaterThan(12); // where the mock says it was left
  await page.keyboard.press("l");
  await expect.poll(at).toBeGreaterThan(22);
  await page.keyboard.press("c");
  await expect
    .poll(() => page.evaluate(() => document.querySelector("video")?.textTracks[0]?.activeCues?.length))
    .toBe(1);
  await page.keyboard.press("k");
  expect(await page.evaluate(() => document.querySelector("video")?.paused)).toBe(true);
  const left = await at();
  await page.reload();
  await expect(page.getByRole("region", { name: "Player" })).toBeVisible();
  await expect.poll(at).toBeGreaterThan(Math.min(left, 12) - 1);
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

test("a subscription opens the page of its show", async ({ page }) => {
  await page.goto("/subscriptions?mock=normal");
  await page.getByRole("link", { name: /Otter & Bean/ }).click();
  await page.getByRole("link", { name: "Watch the show" }).click();
  await expect(page.getByRole("heading", { name: "Otter & Bean", level: 1 })).toBeVisible();
  await expect(page.getByRole("link", { name: /^(Play|Go on with)/ })).toBeVisible();
});

test("every name in the navigation fits, also on a small phone", async ({ page, isMobile }) => {
  for (const width of isMobile ? [320, 360, 390] : [768, 1280]) {
    await page.setViewportSize({ width, height: 700 });
    await page.goto("/subscriptions?mock=normal");
    const links = page.getByRole("navigation", { name: "Main" }).getByRole("link");
    await expect(links).toHaveText(["Home", "Watch", "Subscriptions", "Libraries", "Settings"]);
    // The room between the words, and beside the first and the last.
    const gaps = await links.evaluateAll((all) => {
      const words = all.map((link) => {
        const range = document.createRange();
        range.selectNodeContents(link.lastChild as Node);
        return range.getBoundingClientRect();
      });
      return [
        ...words.map((word, i) => word.left - (words[i - 1]?.right ?? 0)),
        window.innerWidth - (words.at(-1)?.right ?? 0),
      ];
    });
    expect(Math.min(...gaps), `at ${width}: ${gaps.map(Math.round)}`).toBeGreaterThanOrEqual(4);
  }
});

test("a channel is subscribed to with the keyboard alone", async ({ page }) => {
  await page.goto(add("https://www.youtube.com/playlist?list=PLMOCK"));
  await page.getByRole("button", { name: "Look it up" }).click();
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
  await page.getByRole("checkbox", { name: "Also delete videos that nobody has watched" }).press("Space");
  await page.getByLabel("Only the newest").press("Enter");
  await expect(page.getByRole("button", { name: "Go back" })).toBeFocused();
  await expect(
    page.getByRole("region", { name: "Videos that go" }).getByRole("listitem").first(),
  ).toBeVisible();
  expect(await problems(page)).toEqual([]);
  await page.getByRole("button", { name: /^Delete \d+ videos? and save$/ }).press("Enter");
  await expect(page.getByText(/^Keep only the newest video/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Change what it keeps" })).toBeFocused();

  await page.goto("/?mock=normal&item=102");
  const sheet = page.getByRole("dialog");
  await sheet.getByRole("button", { name: "Delete the video" }).press("Enter");
  await expect(sheet.getByRole("button", { name: "Keep it" })).toBeFocused();
  await expect(sheet.getByText("These go:")).toBeVisible();
  expect(await problems(page)).toEqual([]);
  await sheet.getByRole("button", { name: "Delete", exact: true }).press("Enter");
  await expect(sheet.getByText("This was deleted.")).toBeVisible();
  const title = (await sheet.getByRole("heading").first().textContent()) ?? "";
  await page.goto("/watch");
  await expect(page.getByRole("region", { name: "New" })).toBeVisible();
  await expect(page.getByRole("link", { name: title })).toHaveCount(0);
});

test("asks which subtitles to get, by keyboard", async ({ page }) => {
  await page.goto("/?mock=normal&item=102");
  const sheet = page.getByRole("dialog");
  await sheet.getByRole("button", { name: "Get subtitles" }).press("Enter");
  await expect(sheet.getByLabel("Languages")).toBeFocused();
  expect(await problems(page)).toEqual([]);
  await sheet.getByLabel("Languages").press("Enter");
  // It waits behind the mock's downloads. That the file then comes is in app.test.tsx.
  await expect(sheet.getByText("In the queue for subtitles")).toBeVisible();
  expect(await problems(page)).toEqual([]);
  await expect(sheet.getByRole("link", { name: "Watch", exact: true })).toBeVisible();

  await page.goto("/subscriptions?mock=normal&show=117");
  await page.getByRole("button", { name: "Get missing subtitles" }).press("Enter");
  await expect(page.getByLabel("Languages")).toBeFocused();
  expect(await problems(page)).toEqual([]);
  await page.getByRole("button", { name: "Cancel" }).press("Enter");
  await expect(page.getByRole("button", { name: "Get missing subtitles" })).toBeFocused();
});

test("sharing fills Add only once, including on a phone", async ({ page }) => {
  const lookups: string[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/lookup")) lookups.push(request.url());
  });
  await page.goto("/settings?mock=normal");
  const bookmark = page.getByRole("link", { name: "Send to dlish" });
  await expect(bookmark).toHaveAttribute("href", /^javascript:void\(window.open/);
  await bookmark.click();
  await expect(page).toHaveURL(/\/settings\?/);
  const address = `/add?text=${encodeURIComponent(`On stage ${DEPOT} another https://example.com`)}`;
  await page.goto(address);
  const field = page.getByLabel("Link to a video, playlist or channel");
  await expect(field).toHaveValue(DEPOT);
  await expect(page).toHaveURL(/\/add$/);
  expect(await problems(page)).toEqual([]);
  await page.reload();
  await expect(field).toHaveValue("");
  expect(lookups).toEqual([]);
  await page.goto("/settings");
  await page.goto(address);
  await expect(field).toHaveValue(DEPOT);
  await page.getByRole("button", { name: "Look it up" }).click();
  await expect(page.getByRole("heading", { name: "Full set at the Eastgate depot" })).toBeVisible();
  expect(lookups).toHaveLength(1);
  await page.goBack();
  await expect(page).toHaveURL(/\/settings$/);
  await page.goForward();
  await expect(page).toHaveURL(/\/add$/);
});

test("the installed app accepts shared links and text", async ({ page }) => {
  await page.goto("/?mock=normal");
  const src = await page.locator('link[rel="manifest"]').getAttribute("href");
  const manifest = await (await page.request.get(src ?? "")).json();
  expect(manifest.share_target).toEqual({
    action: "/add",
    method: "GET",
    params: { url: "url", text: "text" },
  });
  for (const size of [192, 512]) {
    const icon = manifest.icons.find((entry: { sizes: string }) => entry.sizes === `${size}x${size}`);
    const png = await page.request.get(icon.src);
    expect(png.headers()["content-type"]).toContain("image/png");
    const data = await png.body();
    expect([data.readUInt32BE(16), data.readUInt32BE(20)]).toEqual([size, size]);
  }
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
  watch: "/watch?mock=normal",
  search: "/watch?mock=normal&q=kettle",
  "nothing to watch": "/watch?mock=empty",
  show: "/watch/show?mock=normal&library=1&key=youtube:channel:UC-otterbean",
  playing: "/watch/101?mock=normal",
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
    if (path.startsWith("/add?")) await page.getByRole("button", { name: "Look it up" }).click();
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

test("a live link offers recording, and a running recording can be kept", async ({ page }) => {
  await page.goto(add("https://video.example/watch?v=MOCK-scheduled"));
  await page.getByRole("button", { name: "Look it up" }).click();
  await expect(page.getByText(/^Starts /)).toBeVisible();
  await expect(page.getByRole("button", { name: "Schedule recording" })).toBeVisible();
  await page.goto(add("https://video.example/watch?v=MOCK-broadcast"));
  await page.getByRole("button", { name: "Look it up" }).click();
  await expect(page.getByText("Live now")).toBeVisible();
  await expect(page.getByRole("button", { name: "Record it" })).toBeVisible();
  await expect(page.getByText(/Another recording is in progress/)).toBeVisible();
  await page.goto("/?mock=normal");
  await page.getByRole("link", { name: "Harbour, east wall, all day" }).first().click();
  const sheet = page.getByRole("dialog");
  await expect(sheet.getByText("Recording", { exact: true })).toBeVisible();
  await expect(sheet.getByText(/0:05:\d\d of 0:15:00, catching up/)).toBeVisible();
  await sheet.getByRole("button", { name: "Stop and keep" }).click();
  await expect(sheet.getByRole("button", { name: "Stop and keep" })).toHaveCount(0);
});

test("a waiting recording can be kept instead of discarded", async ({ page }) => {
  await page.goto("/?mock=paused");
  await page.getByRole("button", { name: "Discard…" }).first().click();
  await expect(page.getByText(/Discard .* of recorded picture and sound/).first()).toBeVisible();
  await page.getByRole("button", { name: "Go back", exact: true }).first().click();
  await page.getByRole("button", { name: "Keep what is recorded" }).first().click();
  await expect(page.getByRole("button", { name: "Keep what is recorded" })).toHaveCount(0);
});
