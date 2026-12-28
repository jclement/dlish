import { afterEach, expect, test, vi } from "vitest";
import type { Way } from "../api/gen/api";
import { languageName, likelyLanguage, raisedLine, trackFor } from "./captions";
import { actionFor, type Controls } from "./keys";
import { chapterAt } from "./SeekBar";
import { addressOf, attach, canPlay, VIEWER } from "./ways";

afterEach(() => vi.unstubAllGlobals());

const way = (kind: string, type: string): Way => ({ kind, type, url: `/x/${kind}` });
const video = (...known: string[]) =>
  ({ canPlayType: (type: string) => (known.includes(type) ? "probably" : "") }) as HTMLVideoElement;
const source = (...known: string[]) => ({ isTypeSupported: (type: string) => known.includes(type) });

const FILE = 'video/x-matroska; codecs="vp09.00.40.08, opus"';
const REMUX = 'video/mp4; codecs="vp09.00.40.08, opus"';
const CONVERT = 'video/mp4; codecs="avc1.64002A, mp4a.40.2"';

test("the browser's own answer decides about the file itself", () => {
  expect(canPlay(way("file", FILE), video(FILE))).toBe(true);
  expect(canPlay(way("file", FILE), video())).toBe(false);
});

test("Safari knows Opus in MP4 by another spelling", () => {
  vi.stubGlobal("ManagedMediaSource", source(REMUX.replace("opus", "Opus")));
  expect(canPlay(way("remux", REMUX), video())).toBe(true);
  expect(canPlay(way("convert", CONVERT), video())).toBe(false);
});

test("a phone without media sources still plays a converted playlist", () => {
  vi.stubGlobal("ManagedMediaSource", undefined);
  vi.stubGlobal("MediaSource", undefined);
  const phone = video("application/vnd.apple.mpegurl");
  expect(canPlay(way("convert", CONVERT), phone)).toBe(true);
  expect(canPlay(way("remux", REMUX), phone)).toBe(false);
});

test("an address names this page and the second to start at", () => {
  const convert = { ...way("convert", CONVERT), url: "/c/{viewer}/index.m3u8?at={at}" };
  expect(addressOf(convert, 61.7)).toBe(`/c/${VIEWER}/index.m3u8?at=61`);
  expect(VIEWER).toMatch(/^[0-9a-f]{24}$/);
});

test("sound without a picture is a failure, but only once it plays", () => {
  const element = Object.assign(new EventTarget(), {
    videoWidth: 0,
    currentTime: 0,
    src: "",
    load: () => {},
    removeAttribute: () => {},
  });
  const [onConnected, onFail] = [vi.fn(), vi.fn()];
  const detach = attach(element as unknown as HTMLVideoElement, way("file", FILE), 30, {
    onConnected,
    onFail,
  });
  element.dispatchEvent(new Event("loadedmetadata"));
  expect(onConnected).toHaveBeenCalledTimes(1);
  expect(element.currentTime).toBe(30);
  expect(onFail).not.toHaveBeenCalled();
  element.dispatchEvent(new Event("playing"));
  element.dispatchEvent(new Event("playing"));
  expect(onFail).toHaveBeenCalledTimes(1);
  detach();
});

test("a phone without media sources begins where the video was left", async () => {
  vi.stubGlobal("ManagedMediaSource", undefined);
  vi.stubGlobal("MediaSource", undefined);
  const element = Object.assign(new EventTarget(), {
    currentTime: 0,
    src: "",
    load: () => {},
    removeAttribute: () => {},
  });
  const onConnected = vi.fn();
  const detach = attach(element as unknown as HTMLVideoElement, way("convert", CONVERT), 60, {
    onConnected,
    onFail: vi.fn(),
  });
  await vi.waitFor(() => expect(onConnected).toHaveBeenCalled());
  element.dispatchEvent(new Event("loadedmetadata"));
  expect(element.currentTime).toBe(60);
  detach();
});

test("keys do what they do in every player", () => {
  const done: string[] = [];
  const note = (name: string) => (amount?: number) =>
    void done.push(amount === undefined ? name : `${name} ${amount}`);
  const controls: Controls = {
    toggle: note("toggle"),
    skip: note("skip"),
    louder: note("louder"),
    mute: note("mute"),
    fullScreen: note("full"),
    captions: note("captions"),
    faster: note("faster"),
  };
  for (const key of [" ", "k", "J", "l", "ArrowLeft", "ArrowRight", "ArrowUp", "m", "F", "c", "<", ">"])
    actionFor(key, controls)?.();
  expect(done).toEqual([
    "toggle",
    "toggle",
    "skip -10",
    "skip 10",
    "skip -5",
    "skip 5",
    "louder 0.1",
    "mute",
    "full",
    "captions",
    "faster -1",
    "faster 1",
  ]);
  expect(actionFor("q", controls)).toBeUndefined();
  expect(actionFor("constructor", controls)).toBeUndefined();
});

test("chapters and languages have names", () => {
  const chapters = [
    { start_seconds: 0, title: "One" },
    { start_seconds: 10, title: "Two" },
  ];
  expect(chapterAt(chapters, 9)?.title).toBe("One");
  expect(chapterAt(chapters, 10)?.title).toBe("Two");
  expect(languageName("de")).toBe("German");
  expect(languageName("en-orig-x-very-odd-")).toBe("en-orig-x-very-odd-");
  expect(languageName("und")).toBe("Unknown language");
});

test("captions follow the reader's language, and stay above the controls", () => {
  const tracks = ["de", "en-GB"].map((language) => ({ language, url: `/${language}` }));
  vi.stubGlobal("navigator", { languages: ["fr", "en-US"] });
  expect(likelyLanguage(tracks)).toBe("en-GB");
  expect(likelyLanguage(tracks.slice(0, 1))).toBe("de");
  expect(trackFor(tracks, "en")?.url).toBe("/en-GB");
  expect(trackFor(tracks, "")).toBeUndefined();
  // A phone: 90 pixels of controls are five lines, and the caption has two of its own.
  expect(raisedLine("one\ntwo", 219, 90)).toBe(-7);
  expect(raisedLine("one", 700, 80)).toBe(-3);
});
