// What a subscription leaves out and what it keeps: in words, and as a form holds them.
import type { Skip, Subscription } from "../api/gen/api";
import { count } from "./format";

/** A Skip while someone edits it. Lengths are minutes, and words are separated by commas. */
export interface SkipDraft {
  shorts: boolean;
  replays: boolean;
  members: boolean;
  words: string;
  shorter: string;
  longer: string;
}

export const SKIP_NOTHING: SkipDraft = {
  shorts: false,
  replays: false,
  members: false,
  words: "",
  shorter: "",
  longer: "",
};

const minutes = (seconds: number) => (seconds ? String(Number((seconds / 60).toFixed(2))) : "");
const seconds = (text: string) => Math.round(Math.max(0, Number(text) || 0) * 60);

export const draftOf = (skip: Skip): SkipDraft => ({
  shorts: skip.shorts,
  replays: skip.replays,
  members: skip.members_only,
  words: skip.words.join(", "),
  shorter: minutes(skip.shorter_than_seconds),
  longer: minutes(skip.longer_than_seconds),
});

export const skipOf = (draft: SkipDraft): Skip => ({
  shorts: draft.shorts,
  replays: draft.replays,
  members_only: draft.members,
  words: draft.words
    .split(",")
    .map((word) => word.trim())
    .filter(Boolean),
  shorter_than_seconds: seconds(draft.shorter),
  longer_than_seconds: seconds(draft.longer),
});

/** "a", "a and b", "a, b and c". */
function listed(parts: string[], word = "and"): string {
  const last = parts.at(-1) ?? "";
  return parts.length < 2 ? last : `${parts.slice(0, -1).join(", ")} ${word} ${last}`;
}

/** "Shorts and videos longer than 90 minutes", or nothing. */
export function describeSkip(skip: Skip): string {
  const lengths = [
    skip.shorter_than_seconds &&
      `shorter than ${count(Number(minutes(skip.shorter_than_seconds)), "minute")}`,
    skip.longer_than_seconds && `longer than ${count(Number(minutes(skip.longer_than_seconds)), "minute")}`,
  ].filter(Boolean) as string[];
  return listed(
    [
      skip.shorts && "Shorts",
      skip.replays && "replays of live streams",
      skip.members_only && "members-only videos",
      skip.words.length > 0 &&
        `titles with ${listed(
          skip.words.map((word) => `“${word}”`),
          "or",
        )}`,
      lengths.length > 0 && `videos ${listed(lengths, "or")}`,
    ].filter(Boolean) as string[],
  );
}

/** "Keep everything, but skip Shorts.": the second half of what a subscription does. */
export function describeKeeping({
  keep_last: last,
  keep_days: days,
  delete_unwatched: takesUnwatched,
  skip,
}: Pick<Subscription, "keep_last" | "keep_days" | "delete_unwatched" | "skip">): string {
  const newest = last === 1 ? "only the newest video" : `only the newest ${last.toLocaleString("en")} videos`;
  const kept = last
    ? `${newest}${days ? `, each for ${count(days, "day")}` : ""}`
    : days
      ? `each video for ${count(days, "day")}`
      : "everything";
  const skipped = describeSkip(skip);
  const unwatched = !(last || days) ? "" : takesUnwatched ? ", watched or not" : ", and any not watched yet";
  return `Keep ${kept}${unwatched}${skipped ? `, but skip ${skipped}` : ""}.`;
}
