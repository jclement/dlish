// Selecting and deleting as a person does it, against the mock world.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { request } from "./api/client";
import type { Item } from "./api/gen/api";
import { openApp } from "./test-app";

beforeEach(() => localStorage.clear());

type User = UserEvent;
const button = (name: string | RegExp) => screen.findByRole("button", { name });
const press = async (user: User, name: string | RegExp) => user.click(await button(name));

/** Presses the dangerous button once it has rested. */
async function yes(user: User, name: RegExp) {
  const sheet = await screen.findByRole("dialog");
  const go = await within(sheet).findByRole("button", { name });
  await waitFor(() => expect((go as HTMLButtonElement).disabled).toBe(false), { timeout: 2000 });
  await user.click(go);
}

const titlesIn = (name: string) =>
  within(screen.getByRole("region", { name }))
    .getAllByRole("listitem")
    .map((row) => row.firstChild?.textContent ?? "");

it("deletes a show with its files after naming every video, and says how far it is", async () => {
  const { user, world, router, requests } = openApp("/subscriptions?show=117");
  expect(await button("Unsubscribe, keep the videos")).toBeDefined();
  await press(user, "Delete the show and its files");
  const sheet = await screen.findByRole("dialog", { name: "Delete Otter & Bean?" });
  const safe = await within(sheet).findByRole("button", { name: "Keep everything" });
  expect(document.activeElement).toBe(safe);
  const go = within(sheet).getByRole("button", { name: /^Delete \d+ videos$/ });
  expect((go as HTMLButtonElement).disabled).toBe(true); // for a moment
  expect(within(sheet).getByText(/This cannot be undone/)).toBeDefined();
  expect(within(sheet).getByText(/ends your subscription to Otter & Bean/)).toBeDefined();
  const titles = titlesIn("Videos that go");
  expect(go.textContent).toBe(`Delete ${titles.length} videos`);
  await yes(user, /^Delete \d+ videos$/);
  await waitFor(() => expect(router.state.location.search).toEqual({}));
  expect(requests).toContain("POST /api/v1/deletions");
  expect(await screen.findByText(/^Deleting \d+ videos$/)).toBeDefined();
  for (let i = 0; i < titles.length; i++) act(() => world.tick());
  await waitFor(() => expect(screen.queryByText(/^Deleting \d+ videos$/)).toBeNull());
  await waitFor(() => expect(screen.queryByRole("link", { name: /Otter & Bean/ })).toBeNull());
});

it("deletes nothing when the person thinks again", async () => {
  const { user, requests } = openApp("/subscriptions?show=117");
  await press(user, "Delete the show and its files");
  await press(user, "Keep everything");
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(requests.some((line) => line.includes("/deletions"))).toBe(false);
});

it("lets the person choose what someone else may want, and names what stays", async () => {
  const { user, world } = openApp("/subscriptions?show=117");
  const [first, second] = (await world
    .handle(new Request("http://mock/api/v1/items?state=have&q=otter"))
    .then((answer) => answer.json())
    .then(({ data }) => data)) as { id: number; media: { title: string }; files: { path: string }[] }[];
  if (!first || !second) throw new Error("the mock has too few videos");
  world.pasted.add(first.id);
  world.changed.add(second.files[0]?.path ?? "");
  await press(user, "Delete the show and its files");
  await screen.findByRole("region", { name: "Videos to choose" });
  expect(titlesIn("Videos that stay")).toEqual([second.media.title]);
  const tick = screen.getByRole("checkbox", { name: new RegExp(first.media.title) });
  expect((tick as HTMLInputElement).checked).toBe(false);
  const number = async () => {
    const go = await button(/^(Delete \d+ videos?|Unsubscribe)$/);
    return Number(go.textContent?.match(/\d+/)?.[0] ?? 0);
  };
  const before = await number();
  await user.click(tick);
  expect(await number()).toBe(before + 1);
  await press(user, "Tick none");
  expect(await number()).toBe(before);
});

it("shows the new list when something changed since the question, and asks again", async () => {
  const { user, world } = openApp("/videos?state=have");
  await press(user, "Select");
  const [first] = await screen.findAllByRole("checkbox");
  await user.click(first as HTMLElement);
  await press(user, "Delete");
  await button("Delete 1 video");
  const items = await world.handle(new Request("http://mock/api/v1/items?state=have"));
  const { data } = (await items.json()) as { data: { files: { path: string }[] }[] };
  world.changed.add(data[0]?.files[0]?.path ?? "");
  await yes(user, /^Delete 1 video$/);
  expect(await screen.findByText(/^Something has changed since you were asked/)).toBeDefined();
  expect(titlesIn("Videos that stay")).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Delete 1 video" })).toBeNull();
});

it("selects a range with Shift and everything with one press, and Escape leaves", async () => {
  const { user } = openApp("/videos?state=have");
  await press(user, "Select");
  const boxes = await screen.findAllByRole("checkbox");
  await user.click(boxes[1] as HTMLElement);
  fireEvent.click(boxes[4] as HTMLElement, { shiftKey: true });
  expect(screen.getByText("4 selected")).toBeDefined();
  await press(user, `All ${boxes.length}`);
  expect(screen.getByText(`${boxes.length} selected`)).toBeDefined();
  await press(user, "Delete");
  await button("Keep everything");
  await user.keyboard("{Escape}"); // is for the question alone
  expect(screen.getByText(`${boxes.length} selected`)).toBeDefined();
  await press(user, "Keep everything");
  await press(user, "None");
  expect(((await button("Delete")) as HTMLButtonElement).disabled).toBe(true);
  await user.keyboard("{Escape}");
  expect(screen.queryAllByRole("checkbox")).toEqual([]);
  expect(document.activeElement).toBe(await button("Select"));
});

it("lets go of what a filter takes off the screen", async () => {
  const { user } = openApp("/videos?state=have");
  await press(user, "Select");
  await press(user, /^All \d+$/);
  await user.type(screen.getByRole("searchbox"), "soup");
  expect(await screen.findByText("1 selected")).toBeDefined();
  await user.clear(screen.getByRole("searchbox"));
  await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBeGreaterThan(1));
  expect(screen.getByText("1 selected")).toBeDefined(); // the others do not come back
});

it("deletes shows and single videos together from Watch, and a whole season", async () => {
  const { user, router } = openApp("/watch");
  const everything = await screen.findByRole("region", { name: "Everything" });
  await user.click(await within(everything).findByRole("button", { name: "Select" }));
  await user.click(await screen.findByRole("checkbox", { name: "Otter & Bean" }));
  await user.click(screen.getByRole("checkbox", { name: "Tuning a flea-market plane" }));
  await press(user, "Delete");
  expect(await screen.findByRole("dialog", { name: "Delete 1 show and 1 video?" })).toBeDefined();
  await press(user, "Keep everything");
  await user.keyboard("{Escape}");
  await user.click(await within(everything).findByRole("link", { name: /Otter & Bean/ }));
  await screen.findByRole("heading", { name: "Otter & Bean", level: 1 });
  expect(await button("Unsubscribe, keep the videos")).toBeDefined();
  await press(user, "Select");
  await press(user, "All 2");
  await press(user, "Delete");
  await yes(user, /^Delete 2 videos$/);
  expect(router.state.location.pathname).toBe("/watch/show");
});

it("reports what was kept until someone has read it", async () => {
  const { world, user } = openApp("/settings");
  await screen.findByRole("heading", { name: "Settings" });
  world.reportDeletion({
    total: 6,
    waiting: 0,
    kept: 1,
    unseen: 2,
    listed: 1,
    stopped: 0,
    stuck: 0,
    unsubscribed: [],
  });
  expect(await screen.findByText(/1 video stayed, because someone changed or moved its file/)).toBeDefined();
  expect(screen.getByText(/2 videos stayed, because dlish cannot look at their files/)).toBeDefined();
  expect(screen.getByText(/1 video stayed, because another subscription has come to want it/)).toBeDefined();
  expect(screen.getByText("Deleted 2 videos.")).toBeDefined();
  await press(user, "All right");
  await waitFor(() => expect(screen.queryByText(/1 video stayed/)).toBeNull());
});

it("leaves deleted videos out of a show that is added again, unless ticked", async () => {
  const { user, world } = openApp("/settings");
  await screen.findByRole("heading", { name: "Settings" });
  const post = (path: string, body: unknown, method = "POST") =>
    world.handle(new Request(`http://mock/api/v1${path}`, { method, body: JSON.stringify(body) }));
  const plan = (await (await post("/delete-preview", { subscription_ids: [117] })).json()).data;
  await post("/deletions", {
    scope: { subscription_ids: [117] },
    agreed: { goes: plan.goes, ticked: plan.choose, stays: plan.stays },
  });
  for (let i = 0; i < 10; i++) act(() => world.tick());
  await user.click(screen.getByRole("link", { name: "Home" }));
  await user.type(
    await screen.findByLabelText("Link to a video, playlist or channel"),
    "https://www.youtube.com/@otter{Enter}",
  );
  await user.click(await screen.findByRole("radio", { name: /^Everything there is/ }));
  expect(await screen.findByText(/you deleted or skipped before are left out/)).toBeDefined();
  const count = async () =>
    Number((await button(/^Subscribe and download \d+$/)).textContent?.match(/\d+/)?.[0]);
  const before = await count();
  await user.click(screen.getByRole("checkbox", { name: /^Also download the videos I deleted/ }));
  await waitFor(async () => expect(await count()).toBeGreaterThan(before));
});

/** Lets every live update in before the answers of requests that change something, and notes all errors shown. */
function slowAnswers() {
  const answer = fetch;
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const response = await answer(input, init);
    if (init?.method !== "GET") await new Promise((done) => setTimeout(done, 100));
    return response;
  });
  const errors: string[] = [];
  const watcher = new MutationObserver(() => {
    const again = screen.queryByRole("button", { name: "Try again" });
    if (again) errors.push(again.parentElement?.parentElement?.textContent ?? "");
  });
  watcher.observe(document.body, { childList: true, subtree: true });
  return errors;
}

it.each(["Unsubscribe, keep the videos", "Delete the show and its files"])(
  "never says 'not found' on the way out of: %s",
  async (way) => {
    const { user, router, requests } = openApp("/subscriptions?show=117");
    await button(way);
    const errors = slowAnswers();
    const isAsked = () => requests.filter((line) => line === "GET /api/v1/subscriptions/117").length;
    const before = isAsked();
    await press(user, way);
    if (way.startsWith("Delete")) await yes(user, /^Delete \d+ videos$/);
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(await screen.findByText(/^(Unsubscribed from Otter & Bean|Deleting \d+ videos\.)/)).toBeDefined();
    expect(isAsked()).toBeGreaterThan(before); // or this would test nothing
    expect(errors).toEqual([]);
  },
);

it("leaves a show's page once its last video is gone", async () => {
  const { user, router, world } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  await press(user, "Delete the show and its files");
  await button(/^Delete \d+ videos$/);
  const errors = slowAnswers();
  await yes(user, /^Delete \d+ videos$/);
  for (let i = 0; i < 10; i++) act(() => world.tick());
  await waitFor(() => expect(router.state.location.pathname).toBe("/watch"));
  expect(await screen.findByRole("region", { name: "Everything" })).toBeDefined();
  expect(errors).toEqual([]);
});

it("still says so when a link leads to a subscription that is not there", async () => {
  openApp("/subscriptions?show=999");
  expect(await screen.findByRole("button", { name: "Try again" })).toBeDefined();
});

it("stops half way, and says how many went, how many stayed and what ended", async () => {
  const { user, world } = openApp("/subscriptions?show=117");
  await press(user, "Delete the show and its files");
  await yes(user, /^Delete \d+ videos$/);
  const total = Number((await screen.findByText(/^Deleting \d+ videos$/)).textContent?.match(/\d+/)?.[0]);
  // What was only in the queue is done with at once.
  const queued = Number((await screen.findByText(/^\d+ of \d+ done$/)).textContent?.match(/\d+/)?.[0]);
  expect(queued).toBeGreaterThan(0);
  act(() => world.tick());
  await screen.findByText(`${queued + 1} of ${total} done`);
  await press(user, "Stop deleting");
  const went = `Deleted ${queued + 1} videos.`;
  expect(await screen.findByText(went)).toBeDefined();
  expect(
    screen.getByText(new RegExp(`${total - queued - 1} videos? stayed, because the deleting was stopped`)),
  ).toBeDefined();
  expect(screen.getByText(/The subscription to Otter & Bean has ended all the same/)).toBeDefined();
  for (let i = 0; i < total; i++) act(() => world.tick());
  expect(screen.getByText(went)).toBeDefined();
  await press(user, "All right");
  await waitFor(() => expect(screen.queryByText(went)).toBeNull());
});

it("names the video in its answer, and says when old files go with one that waits", async () => {
  const { user, world } = openApp("/videos?state=have");
  await press(user, "Select");
  await user.click((await screen.findAllByRole("checkbox"))[0] as HTMLElement);
  const sent: string[] = [];
  const handle = world.handle.bind(world);
  world.handle = async (request) => {
    if (request.method === "POST") sent.push(await request.clone().text());
    const answer = await handle(request);
    if (!request.url.endsWith("/delete-preview")) return answer;
    const { data } = await answer.json();
    data.goes[0].is_waiting = true;
    return Response.json({ data });
  };
  await press(user, "Delete");
  expect(await screen.findByText(/Waits to be downloaded again. Its old files go, /)).toBeDefined();
  expect(screen.queryByText(/only leaves the queue/)).toBeNull();
  await yes(user, /^Delete 1 video$/);
  await screen.findByText("Deleting 1 video");
  const { agreed } = JSON.parse(sent.at(-1) ?? "{}");
  expect(agreed.goes[0]).toMatchObject({ has_files: true, key: expect.stringMatching(/^\S+ \S+$/) });
});

it("keeps a video that is about to be deleted if someone adds it again", async () => {
  const { user, world, router } = openApp("/videos?state=have");
  await press(user, "Select");
  await press(user, /^All \d+$/);
  await press(user, "Delete");
  await yes(user, /^Delete \d+ videos$/);
  const items = await world.handle(new Request("http://mock/api/v1/items?state=have"));
  const { data } = (await items.json()) as {
    data: { id: number; is_doomed?: boolean; media: { url: string } }[];
  };
  const last = data.filter((item) => item.is_doomed).at(-1);
  await router.navigate({ to: "/add", state: { lookup: last?.media.url ?? "" } });
  expect(await screen.findByText("You have this, but it is about to be deleted")).toBeDefined();
  await press(user, "Keep it");
  expect(await screen.findByText("It stays.")).toBeDefined();
  for (let i = 0; i < data.length; i++) act(() => world.tick());
  const left = await world.handle(new Request("http://mock/api/v1/items?state=have"));
  expect(((await left.json()) as typeof items & { data: { id: number }[] }).data.map(({ id }) => id)).toEqual(
    [last?.id],
  );
});

const earlierTitle = "The boat that would not float";
const earlierNote = "The download was cancelled. An earlier copy may still be on disk.";

it("names the earlier copy in Everything and deletes its files from the sheet", async () => {
  const { user, requests } = openApp("/videos", "earlier-copy");
  expect(await screen.findByText(earlierNote)).toBeDefined();
  expect(screen.getByRole("link", { name: "Download again" })).toBeDefined();
  await user.click(screen.getByRole("link", { name: earlierTitle }));
  const sheet = within(await screen.findByRole("dialog"));
  expect(await sheet.findByText(earlierNote)).toBeDefined();
  expect(sheet.queryByRole("link", { name: "Watch" })).toBeNull();
  expect(sheet.queryByRole("button", { name: "Get subtitles" })).toBeNull();
  await user.click(sheet.getByRole("button", { name: "Delete the video" }));
  expect(await sheet.findByText(/^Delete this video and 4 files, 300 MB/)).toBeDefined();
  await user.click(sheet.getByRole("button", { name: "Delete" }));
  expect(await sheet.findByText(/^This was deleted/)).toBeDefined();
  expect(requests).toContain("DELETE /api/v1/items/110");
});

it("includes an earlier copy in the selection and the deletion question", async () => {
  const { user, requests } = openApp("/videos?state=wanted", "earlier-copy");
  await press(user, "Select");
  await user.click(await screen.findByRole("checkbox", { name: earlierTitle }));
  await press(user, "Delete");
  await button("Delete 1 video");
  expect(titlesIn("Videos that go")).toEqual([earlierTitle]);
  await yes(user, /^Delete 1 video$/);
  expect(requests).toContain("POST /api/v1/deletions");
});

it("explains the earlier copy on the subscription and lets the person ask again", async () => {
  const { user, requests } = openApp("/subscriptions?show=111", "earlier-copy");
  expect(await screen.findByText(earlierNote)).toBeDefined();
  await user.click(screen.getByRole("link", { name: earlierTitle }));
  const sheet = within(await screen.findByRole("dialog"));
  await user.click(await sheet.findByRole("link", { name: "Download again" }));
  expect(await screen.findByRole("heading", { name: earlierTitle })).toBeDefined();
  await press(user, "Download again");
  await waitFor(() => expect(requests).toContain("POST /api/v1/items"));
  expect(await screen.findByText("Added. It starts as soon as there is room.")).toBeDefined();
});

it("does not offer to take an earlier copy off Watch if its files have disappeared", async () => {
  const { user, world } = openApp("/videos?item=110", "earlier-copy");
  const sheet = within(await screen.findByRole("dialog"));
  await sheet.findByText(earlierNote);
  for (const file of (await request<Item>("GET", "/items/110")).files) world.moved.add(file.path);
  await user.click(sheet.getByRole("button", { name: "Delete the video" }));
  expect(await sheet.findByText(/None of this video’s files are where/)).toBeDefined();
  expect(sheet.queryByRole("button", { name: "Take it off the list" })).toBeNull();
  expect(sheet.queryByRole("button", { name: "Delete" })).toBeNull();
});

it("counts only the sidecars when the earlier copy has lost its video", async () => {
  const { user, world } = openApp("/videos?item=110", "earlier-copy");
  const sheet = within(await screen.findByRole("dialog"));
  await sheet.findByText(earlierNote);
  const { files } = await request<Item>("GET", "/items/110");
  const video = files.find((file) => file.kind === "video");
  if (!video) throw new Error("the mock has no video file");
  world.moved.add(video.path);
  await user.click(sheet.getByRole("button", { name: "Delete the video" }));
  expect(await sheet.findByText(/^Delete this video and 3 files, 130 KB/)).toBeDefined();
  expect(sheet.getByText("These are not where dlish put them:")).toBeDefined();
  await user.click(sheet.getByRole("button", { name: "Delete" }));
  expect(await sheet.findByText(/^This was deleted/)).toBeDefined();
});
