import { describe, expect, it } from "vitest";
import * as model from "../api/gen/model";
import { explain, explainLookup } from "./failures";
import { bytes, clock, count, dayName, recordingProgress, timeLeft, timeOfDay, versionAge } from "./format";
import { readLink, siteOf } from "./link";
import { conditionsOf, matchOf, moved, phrases, placedBefore, problemWith, settle } from "./rules";

const NOW = new Date(2026, 11, 27, 14, 0);
const at = (day: number, hour: number) => new Date(2026, 11, day, hour, 40).toISOString();

describe("format", () => {
  it("writes sizes, lengths and amounts", () => {
    expect([0, 950, 88_000, 6.2e9, 812e9].map(bytes)).toEqual([
      "0 bytes",
      "950 bytes",
      "88 KB",
      "6.2 GB",
      "812 GB",
    ]);
    expect([422, 4328].map(clock)).toEqual(["7:02", "1:12:08"]);
    expect([45, 100, 250, 8040].map(timeLeft)).toEqual(["45 s", "1 min 40 s", "4 min", "2 h 14 min"]);
    expect([count(1, "video"), count(1284, "video")]).toEqual(["1 video", "1,284 videos"]);
  });

  it("shows how much has both picture and sound while catching up", () => {
    expect(recordingProgress(950, 890, 26940)).toBe("0:14:50 of 7:29:00, catching up · 950 bytes");
    expect(recordingProgress(950, 890, 1010)).toBe("0:14:50 · 950 bytes");
    expect(recordingProgress(950, undefined, 26940)).toBe("950 bytes");
  });

  it("names days and times as seen from now", () => {
    expect([at(27, 1), at(26, 23), at(19, 9)].map((iso) => dayName(iso, NOW))).toEqual([
      "Today",
      "Yesterday",
      "19 December",
    ]);
    expect([at(27, 15), at(28, 9)].map((iso) => timeOfDay(iso, NOW))).toEqual(["15:40", "09:40 tomorrow"]);
  });

  it("reads a yt-dlp version as a date, with or without a time", () => {
    expect(["2026.12.17", "2026.12.17.233012", "nightly"].map((version) => versionAge(version, NOW))).toEqual(
      [10, 10, undefined],
    );
  });
});

describe("readLink", () => {
  it.each([
    ["https://youtube.com/watch?v=1", "https://youtube.com/watch?v=1"],
    ["  youtube.com/watch?v=1 ", "https://youtube.com/watch?v=1"],
    ["http://nas:8080/clip.mp4", "http://nas:8080/clip.mp4"],
    ["mailto:sam@example.com", undefined],
    ["file:///etc/passwd", undefined],
    ["some words", undefined],
    ["", undefined],
  ])("reads %s", (pasted, link) => expect(readLink(pasted)).toBe(link));

  it("names the site as the server does", () =>
    expect(siteOf("https://www.youtube.com/x")).toBe("youtube.com"));
});

describe("failures", () => {
  const classes = Object.entries(model).flatMap(([name, value]) =>
    name.startsWith("Err") ? [value as string] : [],
  );

  it("knows about every class in the contract", () => expect(classes).toHaveLength(12));

  it.each(classes)("explains %s in a sentence with at most two actions", (errorClass) => {
    const unknown = explain({ errorClass: "a class from the future", site: "a.com" });
    for (const runAfter of [undefined, at(27, 15)]) {
      const { label, text, actions } = explain(
        { errorClass, site: "youtube.com", runAfter, attempt: 2 },
        NOW,
      );
      expect(label).toMatch(/\.$/);
      expect(text).toMatch(/\.$/);
      expect(actions.length).toBeLessThanOrEqual(2);
      // Someone must always be able to act, unless dlish is about to.
      if (!runAfter) expect(actions.length).toBeGreaterThan(0);
      if (errorClass !== "unknown") expect(label).not.toBe(unknown.label);
    }
    expect(explainLookup(errorClass, { site: "youtube.com" }).actions.length).toBeLessThanOrEqual(2);
  });

  it("says when it tries again and how many tries are left", () => {
    const { text } = explain({ errorClass: "network", site: "a.com", runAfter: at(27, 15), attempt: 2 }, NOW);
    expect(text).toContain("Trying again at 15:40, with 4 tries left.");
  });

  it("offers nothing while a site's limit is being waited out", () => {
    const { text, actions } = explain(
      { errorClass: "rate_limited", site: "youtube.com", runAfter: at(27, 15) },
      NOW,
    );
    expect(text).toBe("YouTube asked dlish to slow down. Trying again at 15:40.");
    expect(actions).toEqual([]);
  });
});

describe("rules", () => {
  const match = {
    kinds: ["live" as const],
    channels: [{ id: "UC1", name: "Night Bus Sessions" }, { name: "Otter & Bean" }],
    longer_than_seconds: 2400,
  };

  it("survives being taken apart and put together, channel IDs included", () => {
    expect(matchOf(conditionsOf(match))).toEqual(match);
  });

  it("reads as a sentence", () => {
    expect(phrases(match)).toEqual([
      { words: "it is", values: ["a live stream"] },
      { words: "the channel is", values: ["Night Bus Sessions", "Otter & Bean"] },
      { words: "it is longer than", values: ["40 min"] },
    ]);
  });

  it("takes what was typed but not entered, once", () => {
    const condition = { field: "site" as const, values: [{ name: "a.com" }] };
    expect(settle({ ...condition, typed: " b.com " }).values).toEqual([{ name: "a.com" }, { name: "b.com" }]);
    expect(settle({ ...condition, typed: "A.com" }).values).toEqual([{ name: "a.com" }]);
  });

  it("says what is missing", () => {
    expect(problemWith([])).toBe("Add at least one condition.");
    expect(problemWith([{ field: "channel", values: [] }])).toContain("the channel is");
    expect(problemWith([{ field: "longer", values: [{ name: "-3" }] }])).toContain("minutes");
    expect(problemWith(conditionsOf(match))).toBeUndefined();
  });

  it("orders", () => {
    const rules = [1, 2, 3].map((id) => ({ id, library_id: 1, match: {} }));
    expect(moved(rules, 2, -1)).toEqual([2, 1, 3]);
    expect(moved(rules, 3, 1)).toEqual([1, 2, 3]);
    expect(placedBefore(rules, 3, 1)).toEqual([3, 1, 2]);
    expect(placedBefore(rules, 1, undefined)).toEqual([2, 3, 1]);
  });
});
