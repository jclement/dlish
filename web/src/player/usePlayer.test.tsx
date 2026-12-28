// What the player does when a way of playing fails: which one it takes next, and from where. The element is
// a pretend one whose events the tests send; real playing is tested in e2e/.
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Playback } from "../api/gen/api";
import { createQueryClient } from "../api/queries";
import { usePlayer } from "./usePlayer";

const NETWORK = 2;
const DECODE = 3;

const playbackOf = (id: number) =>
  ({
    video: { item_id: id, duration_seconds: 7200 },
    ways: [0, 1].map((n) => ({ kind: "file", type: "video/webm", url: `/v${id}/way${n}` })),
  }) as unknown as Playback;

let answer: (path: string) => Promise<Response> | Response;
const sent: { path: string; body: string }[] = [];

beforeEach(() => {
  vi.useFakeTimers();
  sent.length = 0;
  answer = () => Response.json({ data: {} });
  vi.stubGlobal("fetch", async (path: string, init?: RequestInit) => {
    sent.push({ path: `${init?.method} ${path}`, body: String(init?.body ?? "") });
    return answer(path);
  });
});
afterEach(() => vi.useRealTimers());

function play(start: number, id = 1) {
  const video = document.createElement("video");
  let isPaused = true;
  Object.defineProperties(video, {
    paused: { get: () => isPaused },
    readyState: { value: 0, writable: true },
    currentTime: { value: 0, writable: true },
    error: { value: null, writable: true },
    duration: { value: Number.NaN, writable: true },
  });
  video.canPlayType = () => "probably";
  // As a real one does: a new or removed source stops it and forgets the place.
  video.load = () => {
    isPaused = true;
    Object.assign(video, { readyState: 0, currentTime: 0, error: null });
  };
  video.pause = () => {
    isPaused = true;
  };
  const plays = vi.fn(async () => {
    isPaused = false;
  });
  video.play = plays;
  const client = createQueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const ref = { current: video };
  const hook = renderHook(({ id, start }) => usePlayer(ref, playbacks(id), start), {
    initialProps: { id, start },
    wrapper,
  });
  return {
    ...hook,
    video,
    plays,
    source: () => new URL(video.src).pathname,
    say: (event: string, now: Record<string, unknown> = {}) =>
      act(async () => {
        Object.assign(video, now);
        video.dispatchEvent(new Event(event));
      }),
    fail: (code: number) =>
      act(async () => {
        Object.assign(video, { error: { code } });
        video.dispatchEvent(new Event("error"));
      }),
  };
}

const known = new Map<number, Playback>();
function playbacks(id: number): Playback {
  const playback = known.get(id) ?? playbackOf(id);
  known.set(id, playback);
  return playback;
}

const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

test("a way that fails before it has gone to its place does not lose the place", async () => {
  const { say, fail, source, video, result } = play(3600);
  await say("durationchange", { readyState: 1, currentTime: 0 });
  expect(result.current.state.time).toBe(3600);
  await fail(DECODE);
  await pass(0);
  expect(source()).toBe("/v1/way1");
  await say("loadedmetadata", { readyState: 1 });
  expect(video.currentTime).toBe(3600);
  await pass(20_000);
  expect(sent.filter(({ path }) => path.startsWith("PUT"))).toEqual([]);
});

test("a late answer about one video does not touch the next", async () => {
  let release = (_: Response) => {};
  const { fail, rerender, source } = play(0);
  answer = () => new Promise((done) => (release = done));
  await fail(DECODE);
  rerender({ id: 2, start: 0 });
  expect(source()).toBe("/v2/way0");
  await act(async () => release(Response.json({ data: {} })));
  await pass(1000);
  expect(source()).toBe("/v2/way0");
});

test("a network break tries the same way again where it was, and waits longer each time", async () => {
  const { say, fail, source, plays, video } = play(0);
  await say("timeupdate", { readyState: 4, currentTime: 500 });
  for (const wait of [500, 1000, 2000]) {
    const before = plays.mock.calls.length;
    await fail(NETWORK);
    await pass(wait - 1);
    expect(plays.mock.calls.length).toBe(before);
    await pass(1);
    expect(plays.mock.calls.length).toBe(before + 1);
    expect(source()).toBe("/v1/way0");
    await say("loadedmetadata", { readyState: 1 });
    expect(video.currentTime).toBe(500);
  }
  await fail(NETWORK); // the server answers all the time, so it is something else
  await pass(0);
  expect(source()).toBe("/v1/way1");
});

test("a way that only stands still is given up, however long it stood", async () => {
  const { say, fail, source } = play(0);
  await pass(1000);
  let tries = 0;
  for (; source() === "/v1/way0" && tries < 9; tries++) {
    await say("playing", { readyState: 4, currentTime: 20 });
    await say("timeupdate", { currentTime: 20.2 });
    await pass(8000);
    await fail(DECODE);
    await pass(10_000);
  }
  expect(source()).toBe("/v1/way1");
  expect(tries).toBe(1);
});

test("a way that played on is tried again when it fails", async () => {
  const { say, fail, source } = play(0);
  for (let time = 0.25; time < 7; time += 0.25) await say("timeupdate", { readyState: 4, currentTime: time });
  await fail(DECODE);
  await pass(1000);
  expect(source()).toBe("/v1/way0");
});

test("a restart of dlish that takes a minute costs neither the place nor the way", async () => {
  const { say, fail, source, video, result } = play(0);
  await say("timeupdate", { readyState: 4, currentTime: 500 });
  answer = () => {
    throw new TypeError("no connection");
  };
  await fail(NETWORK);
  await pass(60_000);
  expect(result.current.state.isWaiting).toBe(true);
  expect(result.current.failure).toBeUndefined();
  answer = () => Response.json({ data: {} });
  await pass(6000);
  expect(source()).toBe("/v1/way0");
  await say("loadedmetadata", { readyState: 1 });
  expect(video.currentTime).toBe(500);
});

test("a browser that takes a lost connection for the end is not believed", async () => {
  const { say, fail, source, plays, video, result } = play(0);
  await say("timeupdate", { readyState: 4, currentTime: 500, duration: 7200 });
  await say("seeking", { readyState: 1, currentTime: 900 });
  // What Firefox does, in this order.
  video.pause();
  const before = plays.mock.calls.length;
  Object.assign(video, { readyState: 2, currentTime: 7200 });
  Object.defineProperty(video, "ended", { value: true, configurable: true });
  await fail(NETWORK);
  for (const event of ["seeked", "pause", "ended"]) await say(event);
  expect(result.current.state.hasEnded).toBe(false);
  const reports = sent.filter(({ path }) => path.startsWith("PUT"));
  expect(reports.map(({ body }) => JSON.parse(body).position_seconds)).not.toContain(7200);
  await pass(500);
  expect(source()).toBe("/v1/way0");
  expect(plays.mock.calls.length).toBe(before + 1);
  await say("loadedmetadata", { readyState: 1 });
  expect(video.currentTime).toBe(900);
});

test("what was paused stays paused after a network break", async () => {
  const { say, fail, plays, video } = play(0);
  await say("timeupdate", { readyState: 4, currentTime: 500 });
  video.pause();
  await say("pause");
  const before = plays.mock.calls.length;
  await fail(NETWORK);
  await pass(500);
  await say("loadedmetadata", { readyState: 1 });
  expect(video.currentTime).toBe(500);
  expect(plays.mock.calls.length).toBe(before);
});

test("a refusal is told at once", async () => {
  const { fail, result } = play(0);
  answer = () =>
    Response.json({ error: { code: "CONFLICT", message: "The disk is gone." } }, { status: 409 });
  await fail(NETWORK);
  await pass(0);
  expect(result.current.failure).toBe("The disk is gone.");
});
