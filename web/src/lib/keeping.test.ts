import { describe, expect, it } from "vitest";
import { describeKeeping, draftOf, SKIP_NOTHING, skipOf } from "./keeping";

const nothing = skipOf(SKIP_NOTHING);

describe("what a subscription keeps", () => {
  it.each([
    [0, 0, {}, "Keep everything."],
    [1, 0, {}, "Keep only the newest video."],
    [1200, 30, {}, "Keep only the newest 1,200 videos, each for 30 days."],
    [0, 1, { shorts: true }, "Keep each video for 1 day, but skip Shorts."],
    [0, 0, { shorter_than_seconds: 60 }, "Keep everything, but skip videos shorter than 1 minute."],
    [
      0,
      0,
      { replays: true, words: ["ad"], shorter_than_seconds: 90, longer_than_seconds: 3600 },
      "Keep everything, but skip replays of live streams, titles with “ad” and videos shorter than 1.5 minutes or longer than 60 minutes.",
    ],
  ])("%i videos, %i days, %o", (keep_last, keep_days, skip, text) => {
    expect(describeKeeping({ keep_last, keep_days, skip: { ...nothing, ...skip } })).toBe(text);
  });

  it("survives the form", () => {
    const skip = { ...nothing, members_only: true, words: ["a b", "c"], longer_than_seconds: 90 };
    expect(skipOf(draftOf(skip))).toEqual(skip);
    expect(skipOf({ ...SKIP_NOTHING, words: " , x ,", shorter: "-3" })).toEqual({ ...nothing, words: ["x"] });
  });
});
