import { describe, expect, it } from "vitest";
import { describeKeeping, draftOf, SKIP_NOTHING, skipOf } from "./keeping";

const nothing = skipOf(SKIP_NOTHING);

describe("what a subscription keeps", () => {
  it.each([
    [0, 0, false, {}, "Keep everything."],
    [0, 0, true, {}, "Keep everything."],
    [1, 0, false, {}, "Keep only the newest video, and any not watched yet."],
    [1200, 30, true, {}, "Keep only the newest 1,200 videos, each for 30 days, watched or not."],
    [0, 1, false, { shorts: true }, "Keep each video for 1 day, and any not watched yet, but skip Shorts."],
    [0, 0, false, { shorter_than_seconds: 60 }, "Keep everything, but skip videos shorter than 1 minute."],
    [
      0,
      0,
      false,
      { replays: true, words: ["ad"], shorter_than_seconds: 90, longer_than_seconds: 3600 },
      "Keep everything, but skip replays of live streams, titles with “ad” and videos shorter than 1.5 minutes or longer than 60 minutes.",
    ],
  ])("%i videos, %i days, unwatched too: %s, %o", (keep_last, keep_days, delete_unwatched, skip, text) => {
    expect(describeKeeping({ keep_last, keep_days, delete_unwatched, skip: { ...nothing, ...skip } })).toBe(
      text,
    );
  });

  it("survives the form", () => {
    const skip = { ...nothing, members_only: true, words: ["a b", "c"], longer_than_seconds: 90 };
    expect(skipOf(draftOf(skip))).toEqual(skip);
    expect(skipOf({ ...SKIP_NOTHING, words: " , x ,", shorter: "-3" })).toEqual({ ...nothing, words: ["x"] });
  });
});
