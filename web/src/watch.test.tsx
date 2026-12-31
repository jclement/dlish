// Browsing and playing as a person does it, against the mock world. jsdom has no video, so a pretend
// element stands in; real playing is tested in e2e/ and by the server's own tests.
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { openApp } from "./test-app";

beforeEach(() => {
  localStorage.clear();
  const media = HTMLMediaElement.prototype;
  vi.spyOn(media, "canPlayType").mockReturnValue("probably");
  vi.spyOn(media, "load").mockImplementation(() => {});
  vi.spyOn(media, "pause").mockImplementation(() => {});
  vi.spyOn(media, "play").mockImplementation(function (this: HTMLMediaElement) {
    this.dispatchEvent(new Event("play"));
    return Promise.resolve();
  });
});

const player = () => screen.findByRole("region", { name: "Player" });
const video = async () => (await player()).querySelector("video") as HTMLVideoElement;

/** Moves the pretend element and says so, as a real one would. */
function moveTo(element: HTMLVideoElement, time: number, event: string, duration = 40) {
  Object.defineProperties(element, {
    readyState: { value: 4, configurable: true },
    paused: { value: event === "pause" || event === "ended", configurable: true },
    ended: { value: event === "ended", configurable: true },
    duration: { value: duration, configurable: true },
    currentTime: { value: time, configurable: true, writable: true },
  });
  act(() => void element.dispatchEvent(new Event(event)));
}

it("shows what was begun, what is new, and everything, and filters it", async () => {
  const { user, router } = openApp("/watch");
  expect(await screen.findByRole("heading", { name: "Continue watching" })).toBeDefined();
  expect(screen.getByRole("region", { name: "New" })).toBeDefined();
  const everything = screen.getByRole("region", { name: "Everything" });
  const show = await within(everything).findByRole("link", { name: /Otter & Bean.*2 episodes/ });
  await user.selectOptions(within(everything).getByLabelText("Order"), "Title");
  await waitFor(() => expect(router.state.location.search).toMatchObject({ sort: "title" }));
  await user.click(show);
  expect(await screen.findByRole("heading", { name: "Otter & Bean", level: 1 })).toBeDefined();
});

it("forgets a video that is deleted", async () => {
  const { user, router } = openApp("/watch");
  const title = "Soup from the back of the fridge";
  expect((await screen.findAllByRole("link", { name: new RegExp(title) })).length).toBeGreaterThan(0);
  const find = () => act(() => router.navigate({ to: "/watch", search: { q: "soup from" } }));
  await find();
  expect(await screen.findByText("1 video.")).toBeDefined();
  await act(() => router.navigate({ to: "/" }));
  await user.click((await screen.findAllByRole("link", { name: title }))[0] as HTMLElement);
  const sheet = await screen.findByRole("dialog");
  await user.click(await within(sheet).findByRole("button", { name: "Delete the video" }));
  await user.click(await within(sheet).findByRole("button", { name: "Delete" }));
  await within(sheet).findByText(/^This was deleted\./);
  await act(() => router.navigate({ to: "/watch" }));
  await screen.findByRole("region", { name: "New" });
  await waitFor(() => expect(screen.queryAllByRole("link", { name: new RegExp(title) })).toEqual([]));
  await find();
  expect(await screen.findByText("Nothing on disk has “soup from”.")).toBeDefined();
});

it("finds what is said, and opens the video there", async () => {
  const { user, router } = openApp("/settings");
  await screen.findByRole("heading", { name: "Settings" });
  await user.keyboard("/");
  const box = await screen.findByRole("searchbox");
  await waitFor(() => expect(document.activeElement).toBe(box));
  await user.keyboard("kettle learned/"); // the second one is only a letter
  expect((box as HTMLInputElement).value).toBe("kettle learned/");
  await user.keyboard("{Backspace}");
  const [line] = await screen.findAllByRole("link", {
    name: /^0:21.*kettle learned/,
  });
  expect(line?.querySelector("mark")?.textContent).toBe("kettle learned");
  expect(router.state.location.search).toMatchObject({ q: "kettle learned" });
  await user.click(line as HTMLElement);
  expect(await video()).toBeDefined();
  expect(router.state.location.search).toEqual({ t: 21 });
});

it("finds shows by name, and says when nothing is found", async () => {
  const { user } = openApp("/watch?q=otter");
  expect(await within(await screen.findByRole("list", { name: "Shows" })).findByRole("link")).toBeDefined();
  await user.clear(screen.getByRole("searchbox"));
  expect(await screen.findByRole("heading", { name: "Continue watching" })).toBeDefined();
  await user.type(screen.getByRole("searchbox"), "zebra");
  expect(await screen.findByText("Nothing on disk has “zebra”.")).toBeDefined();
});

/** Holds back the answers to searches. Each call of the result lets the oldest go. */
function holdSearches() {
  const answer = globalThis.fetch;
  const held: { words: string; signal?: AbortSignal | null; release: () => void }[] = [];
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const words = new URL(input, "http://mock").searchParams.get("q");
    if (words && input.includes("/watch/search"))
      await new Promise<void>((release) => held.push({ words, signal: init?.signal, release }));
    return answer(input, init);
  });
  return held;
}

it("says that it searches, and does not show old results as an answer", async () => {
  const { user } = openApp("/watch?q=kettle");
  const status = await screen.findByText(/^The best 8 videos\.|^\d+ videos?\./);
  const held = holdSearches();
  await user.type(screen.getByRole("searchbox"), "x");
  expect(await screen.findByText("Searching for “kettlex”.")).toBe(status);
  expect(screen.queryByText(/Nothing on disk/)).toBeNull();
  await waitFor(() => expect(held).toHaveLength(1));
  await user.type(screen.getByRole("searchbox"), "y");
  await waitFor(() => expect(held).toHaveLength(2));
  expect(held.map(({ signal }) => signal?.aborted)).toEqual([true, false]); // the first is given up
  await act(async () => held[1]?.release());
  expect(await screen.findByText("Nothing on disk has “kettlexy”.")).toBeDefined();
  // Nothing was found, and that is not yet true of other words.
  await user.type(screen.getByRole("searchbox"), "z");
  await waitFor(() => expect(held).toHaveLength(3));
  expect(screen.queryByText(/Nothing on disk/)).toBeNull();
});

it("shows lines in two languages at one time", async () => {
  const complain = vi.spyOn(console, "error");
  const { world } = openApp("/watch");
  const answer = world.handle.bind(world);
  world.handle = async (request) => {
    const response = await answer(request);
    if (!request.url.includes("/watch/search")) return response;
    const body = await response.json();
    const line = (text: string) => ({ kind: "subtitle", start_seconds: 5, text: [{ text }] });
    for (const video of body.data.videos) video.moments = [line("a kettle"), line("ein Kessel")];
    return Response.json({ ...body, data: { ...body.data, unread: 2, unreadable: 1 } });
  };
  await userEvent.setup().type(await screen.findByRole("searchbox"), "kettle");
  expect((await screen.findAllByRole("link", { name: /ein Kessel/ })).length).toBeGreaterThan(0);
  expect(
    screen.getByText(
      /subtitles of 2 videos are still to be read\. Chapters or subtitles of 1 video could not be read/,
    ),
  ).toBeDefined();
  expect(complain.mock.calls.filter(([text]) => String(text).includes("same key"))).toEqual([]);
});

it("says what to do while there is nothing to watch", async () => {
  openApp("/watch", "empty");
  expect(await screen.findByText(/Nothing has arrived yet/)).toBeDefined();
});

it("marks an episode as watched, and offers the next one", async () => {
  const { user } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  const [first] = within(await screen.findByRole("region", { name: "Episodes" })).getAllByRole("button", {
    name: /^Mark as/,
  });
  const label = first?.getAttribute("aria-label") ?? "";
  await user.click(first as HTMLElement);
  await waitFor(() => expect(first?.getAttribute("aria-label")).not.toBe(label));
  expect(screen.getByRole("link", { name: /^(Play|Go on with) “/ })).toBeDefined();
});

it("plays, notes how far one is, and lets the next episode be stopped", async () => {
  const { user, requests } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  const episodes = within(await screen.findByRole("region", { name: "Episodes" })).getAllByRole("link");
  await user.click(episodes[0] as HTMLElement);
  const element = await video();
  await waitFor(() => expect(element.src).toMatch(/\/items\/\d+\/file$/));
  moveTo(element, 20, "timeupdate");
  expect(screen.getByRole("slider", { name: "Place in the video" }).getAttribute("aria-valuetext")).toBe(
    "0:20 of 0:40, The first song",
  );
  moveTo(element, 20, "pause");
  expect(requests.filter((line) => /PUT .*\/progress$/.test(line))).toHaveLength(1);

  moveTo(element, 40, "ended");
  await user.click(await screen.findByRole("button", { name: "Stop here" }));
  expect(screen.queryByText(/starts by itself/)).toBeNull();
  await user.click(screen.getByRole("button", { name: "Play now" }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Play now" })).toBeNull());
});

it("goes on to the next episode by itself when nobody stops it", async () => {
  const { user, router } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  const episodes = within(await screen.findByRole("region", { name: "Episodes" })).getAllByRole("link");
  await user.click(episodes[0] as HTMLElement);
  const element = await video();
  const first = router.state.location.pathname;
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    moveTo(element, 40, "ended");
    for (let second = 0; second < 8; second++) await act(() => vi.advanceTimersByTimeAsync(1000));
  } finally {
    vi.useRealTimers();
  }
  await waitFor(() => expect(router.state.location.pathname).not.toBe(first));
  // The same element, or full screen would end between episodes.
  expect(await video()).toBe(element);
});

it("answers the keyboard, but not while a button or a field has the focus", async () => {
  const { user } = openApp("/watch/101");
  const element = await video();
  moveTo(element, 20, "timeupdate");
  await user.keyboard("l");
  expect(element.currentTime).toBe(30);
  await user.keyboard("{ArrowLeft}");
  expect(element.currentTime).toBe(25);
  await user.keyboard("m");
  expect(element.muted).toBe(true);
  await user.keyboard(">");
  expect(element.playbackRate).toBe(1.25);
  const pauses = vi.mocked(element.pause).mock.calls.length;
  act(() => screen.getByRole("button", { name: "Back 10 seconds" }).focus());
  await user.keyboard(" ");
  expect(element.currentTime).toBe(15);
  expect(vi.mocked(element.pause).mock.calls.length).toBe(pauses);
});

it("explains a video that no way can play, and tries again when asked", async () => {
  const { user } = openApp("/watch/101");
  const element = await video();
  moveTo(element, 5, "timeupdate");
  act(() => void element.dispatchEvent(new Event("error")));
  expect((await screen.findByRole("alert")).textContent).toContain("does not play in this browser");
  await user.click(screen.getByRole("button", { name: "Try again" }));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
});

it("says so when a video is not on disk", async () => {
  openApp("/watch/99999");
  expect(await screen.findByText(/not on disk/)).toBeDefined();
});

it("keeps an earlier copy out of Watch and the show's episodes", async () => {
  const { user } = openApp("/watch", "earlier-copy");
  const everything = within(await screen.findByRole("region", { name: "Everything" }));
  const show = await everything.findByRole("link", { name: /Otter & Bean.*2 episodes/ });
  expect(screen.queryByText(/The boat that would not float/)).toBeNull();
  await user.click(show);
  await screen.findByRole("heading", { name: "Otter & Bean", level: 1 });
  expect(screen.queryByText(/The boat that would not float/)).toBeNull();
});
