// Where an item belongs on Home, and how a live update changes that. Pure apart from the short
// journal at the end.
import type { Home, Item } from "./gen/api";

type List = "needs_you" | "downloading" | "waiting" | "arrived";

/** The list on Home an item belongs to, or undefined when Home does not show it. */
export function placeOf(item: Item): List | undefined {
  if (item.job?.noted) return undefined; // its subscription mentions it
  switch (item.job?.state) {
    case "needs_user":
      return "needs_you";
    case "running":
      return "downloading";
    case "queued":
    case "waiting":
      return "waiting";
  }
  return item.state === "have" ? "arrived" : undefined;
}

/** Returns Home with the item's new state in the right list. It keeps its place unless it moved. */
export function placeItem(home: Home, item: Item): Home {
  const target = placeOf(item);
  // A video whose subtitles were fetched arrived long ago.
  const isOld = [home.needs_you, home.downloading, home.waiting].flat().some(isFiledAlready(item));
  const next = { ...home, queued_count: countQueued(home, item) };
  for (const list of ["needs_you", "downloading", "waiting", "arrived"] as const) {
    const at = home[list].findIndex((known) => known.id === item.id);
    if (list === "arrived" && at >= 0 && item.state === "have") {
      next[list] = home[list].with(at, item); // it stays there while its subtitles are fetched
    } else if (list !== target) {
      if (at >= 0) next[list] = home[list].filter((known) => known.id !== item.id);
    } else if (at >= 0) {
      next[list] = home[list].with(at, item);
    } else if (list !== "arrived" || !isOld) {
      // Arrived is newest first; the others are in the order they will run.
      next[list] = list === "arrived" ? [item, ...home[list]] : [...home[list], item];
    }
  }
  return next;
}

const isFiledAlready = (item: Item) => (known: Item) => known.id === item.id && known.state === "have";

const isQueued = (item: Item) => item.job?.state === "queued";

/** Home lists only the first of a long queue, so an unknown item that starts was one of the rest. */
function countQueued(home: Home, item: Item): number {
  const listed = home.waiting.filter(isQueued);
  const known = [home.needs_you, home.downloading, home.waiting, home.arrived]
    .flat()
    .find((candidate) => candidate.id === item.id);
  const wasQueued = known ? isQueued(known) : !isQueued(item) && home.queued_count > listed.length;
  return home.queued_count + Number(isQueued(item)) - Number(wasQueued);
}

const FEW = 10;

/** True when the queue is longer than what is left of the part that Home loaded. */
export const isRunningLow = (home: Home) =>
  home.waiting.filter(isQueued).length < Math.min(FEW, home.queued_count);

// ---- Updates that overtake a load ----

const loads = new Set<Item[]>();

/** Remembers an update for any load of Home that is under way. */
export function noteItem(item: Item) {
  for (const missed of loads) missed.push(item);
}

/**
 * Loads Home, then applies the updates that arrived meanwhile. Without this, an answer written
 * before a download finished could replace the news that it had, and show it as running for ever.
 */
export async function withMissedItems(load: () => Promise<Home>): Promise<Home> {
  const missed: Item[] = [];
  loads.add(missed);
  try {
    return missed.reduce(placeItem, await load());
  } finally {
    loads.delete(missed);
  }
}
