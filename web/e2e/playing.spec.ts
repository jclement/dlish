// Playing in pieces, in every browser: what a browser needs that does not know the file itself. The server
// decides which ways there are, so each test puts its own list in the answer.
import { expect, type Page, test } from "@playwright/test";

const TYPE = 'video/mp4; codecs="vp09.00.11.08, opus"';
const LEFT_AT = 12; // where the mock says every begun video was left

/** Offers these ways only, in this order. */
async function offer(page: Page, ...kinds: ("remux" | "convert")[]) {
  await page.route("**/api/v1/items/*/playback", async (route) => {
    const response = await route.fetch();
    const answer = await response.json();
    const base = `/api/v1/items/${answer.data.video.item_id}`;
    const url = { remux: `${base}/remux/index.m3u8`, convert: `${base}/convert/{viewer}/index.m3u8?at={at}` };
    answer.data.ways = kinds.map((kind) => ({ kind, type: TYPE, url: url[kind] }));
    await route.fulfill({ response, json: answer });
  });
}

/** Where the video is, or -1 while it is paused. */
const playingAt = (page: Page) =>
  page.evaluate(() => {
    const video = document.querySelector("video");
    return video && !video.paused ? video.currentTime : -1;
  });

async function goOnWatching(page: Page) {
  await page.goto("/watch?mock=normal");
  await page.getByRole("link", { name: /Go on watching/ }).click();
  await expect(page.getByRole("region", { name: "Player" })).toBeVisible();
}

for (const kind of ["remux", "convert"] as const)
  test(`a video starts by itself where it was left: ${kind}`, async ({ page }) => {
    await offer(page, kind);
    await goOnWatching(page);
    await expect.poll(() => playingAt(page)).toBeGreaterThan(LEFT_AT + 0.5);
    expect(await playingAt(page)).toBeLessThan(LEFT_AT + 8);
    // From the second video on, the script that plays pieces is there at once, and the order of things differs.
    await page.goBack();
    await page.getByRole("link", { name: /Go on watching/ }).click();
    await expect.poll(() => playingAt(page)).toBeGreaterThan(LEFT_AT + 0.5);
  });

test("the next episode starts by itself", async ({ page }) => {
  await offer(page, "remux");
  await page.goto("/watch/show?mock=normal&library=1&key=youtube:channel:UC-otterbean");
  await page.getByRole("region", { name: "Episodes" }).getByRole("link").first().click();
  await expect.poll(() => playingAt(page)).toBeGreaterThan(0.3);
  const first = page.url();
  await page.evaluate(() => {
    const video = document.querySelector("video");
    if (video) video.currentTime = 38.5;
  });
  await expect(page.getByText("The next episode starts by itself")).toBeVisible({ timeout: 10_000 });
  await expect(page).not.toHaveURL(first, { timeout: 15_000 });
  await expect.poll(() => playingAt(page)).toBeGreaterThan(0.3);
});

test("a way that does not work gives way to the next, which starts by itself at the same place", async ({
  page,
}) => {
  await offer(page, "remux", "convert");
  await page.route("**/remux/*.m4s", (route) => route.fulfill({ status: 404, body: "" }));
  await goOnWatching(page);
  await expect.poll(() => playingAt(page), { timeout: 15_000 }).toBeGreaterThan(LEFT_AT + 0.5);
});

test("a page whose conversion was still its own a moment ago waits, and one that is refused says why", async ({
  page,
}) => {
  const message = "Another screen is watching.";
  const refusal = { status: 409, json: { error: { code: "CONFLICT", message } } };
  let refusals = 1;
  await offer(page, "convert");
  await page.route(/\/convert\/\w+\/(header\.mp4|\d+\.m4s)/, (route) =>
    refusals-- > 0 ? route.fulfill(refusal) : route.fallback(),
  );
  await goOnWatching(page);
  await expect.poll(() => playingAt(page)).toBeGreaterThan(LEFT_AT + 0.5);
  await expect(page.getByRole("alert")).toHaveCount(0);

  refusals = Number.POSITIVE_INFINITY;
  await page.reload();
  await expect(page.getByRole("alert")).toContainText(message);
});
