// Live updates. Listens to GET /events, puts what it hears into the query cache, and reconnects.
import type { QueryClient } from "@tanstack/react-query";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useSyncExternalStore } from "react";
import { announce } from "../ui/messages";
import type { Page } from "./client";
import type { Event, Home, Item, Status } from "./gen/api";
import { isRunningLow, noteItem, placeItem, placeOf } from "./home";
import { keys } from "./queries";
import { isBrowsing, watchKey } from "./watch";

const FIRST_RETRY_MS = 1000;
const LONGEST_RETRY_MS = 30_000;

// ---- Applying one event ----

/** Puts one event into the cache. */
export function applyEvent(client: QueryClient, event: Event) {
  if (event.type === "resync") {
    // Anything may have changed while nobody was listening. A lookup is an answer to a question
    // the person asked, so it stays, and so do a list that someone reads before deleting and the session.
    client.invalidateQueries({
      predicate: ({ queryKey }) =>
        ![keys.lookup[0], keys.deletePlan[0], "move-preview", keys.session[0]].some(
          (kept) => kept === queryKey[0],
        ) && isBrowsing({ queryKey }),
    });
  }
  if (event.type === "status" && event.status) {
    // A library that went away or came back changes what waits for it.
    const before = problemsOf(client.getQueryData<Status>(keys.status));
    if (before !== problemsOf(event.status)) client.invalidateQueries({ queryKey: keys.home });
    client.setQueryData(keys.status, event.status);
  }
  if (event.type === "subscriptions") {
    client.invalidateQueries({ queryKey: keys.subscriptions });
    client.invalidateQueries({ queryKey: keys.home }); // one may wait for someone to sign in
  }
  if (event.type === "item" && event.item) applyItem(client, event.item);
}

const problemsOf = (status: Status | undefined) =>
  JSON.stringify(status?.libraries.map(({ library_id, problem }) => [library_id, problem]));

function applyItem(client: QueryClient, item: Item) {
  noteItem(item);
  const home = client.getQueryData<Home>(keys.home);
  if (home) {
    const before = [home.needs_you, home.downloading, home.waiting, home.arrived]
      .flat()
      .find((known) => known.id === item.id);
    const change = describeChange(before, item);
    if (change) announce(change);
    // Subtitles that came count as well, so a job that ends is news.
    if (item.state === "have" && (before?.state !== "have" || (before.job && !item.job)))
      refreshShelves(client);
    const placed = placeItem(home, item);
    client.setQueryData(keys.home, placed);
    if (isRunningLow(placed) || item.job?.held) client.invalidateQueries({ queryKey: keys.home });
  }
  if (item.state === "deleted") refreshAfterDeleting(client);
  // Their counts change when a video starts, arrives or fails, not with each percentage.
  else if (item.job?.state !== "running") client.invalidateQueries({ queryKey: keys.subscriptions });
  client.setQueryData(keys.item(item.id), item);
  client.setQueriesData<Page<Item[]>>(
    { queryKey: keys.items },
    (page) => page && { ...page, data: page.data.map((known) => (known.id === item.id ? item : known)) },
  );
}

/** Asks again what is on disk: how full the libraries are, and what there is to watch. */
function refreshShelves(client: QueryClient) {
  client.invalidateQueries({ queryKey: keys.libraries });
  client.invalidateQueries({ queryKey: watchKey, predicate: isBrowsing });
}

const CALM_MS = 2000;
const calm = new WeakMap<QueryClient, { isStale: boolean }>();

/** Hundreds of videos can go in a row. The first counts at once, and the others together every two seconds. */
function refreshAfterDeleting(client: QueryClient) {
  const wait = calm.get(client);
  if (wait) {
    wait.isStale = true;
    return;
  }
  const next = { isStale: false };
  calm.set(client, next);
  refreshShelves(client);
  client.invalidateQueries({ queryKey: keys.subscriptions });
  setTimeout(() => {
    calm.delete(client);
    if (next.isStale) refreshAfterDeleting(client);
  }, CALM_MS);
}

/** What to tell a screen reader: starts, finishes and failures, never each percentage. */
export function describeChange(before: Item | undefined, after: Item): string | undefined {
  const [from, to] = [before && placeOf(before), placeOf(after)];
  if (from === to) return undefined;
  if (to === "downloading")
    return `${after.job?.kind === "recording" ? "Recording" : after.job?.kind === "subtitles" ? "Getting subtitles for" : "Downloading"} ${after.media.title}`;
  if (to === "arrived" && before?.state === "have") return undefined; // only its subtitles did
  if (to === "arrived") return `${after.media.title} has arrived`;
  if (to === "needs_you") return `${after.media.title} needs you`;
  return undefined;
}

// ---- The connection ----

let isLive = true;
const watchers = new Set<() => void>();

function setLive(live: boolean) {
  if (live === isLive) return;
  isLive = live;
  for (const watcher of watchers) watcher();
}

/** False while the event stream is down and what is on screen may be old. */
export function useIsLive(): boolean {
  return useSyncExternalStore(
    (watcher) => {
      watchers.add(watcher);
      return () => watchers.delete(watcher);
    },
    () => isLive,
  );
}

/**
 * Connects and stays connected until the returned function is called. The browser reconnects by
 * itself after a dropped connection, but gives up for good after an HTTP error, which is what a
 * restarting container or a proxy in front of it sends. So closed streams are opened again here.
 */
export function listen(client: QueryClient): () => void {
  let source: EventSource;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let wait = FIRST_RETRY_MS;

  const connect = () => {
    clearTimeout(timer);
    source = new EventSource("/api/v1/events");
    source.onopen = () => {
      wait = FIRST_RETRY_MS;
      setLive(true);
    };
    const receive = (message: MessageEvent<string>) => applyEvent(client, JSON.parse(message.data));
    // The type is inside the data. A server may name the event as well, and then only a listener
    // for that name hears it.
    for (const name of ["message", "item", "status", "subscriptions", "resync"])
      source.addEventListener(name, receive);
    source.onerror = () => {
      setLive(false);
      if (source.readyState !== EventSource.CLOSED) return;
      // The usual reason for a refusal is that the session ended.
      client.invalidateQueries({ queryKey: keys.session });
      timer = setTimeout(connect, wait);
      wait = Math.min(wait * 2, LONGEST_RETRY_MS);
    };
  };

  connect();
  return () => {
    clearTimeout(timer);
    source.close();
    setLive(true);
  };
}

/** Listens for as long as the calling component is on the page. */
export function useLiveUpdates() {
  const client = useQueryClient();
  useEffect(() => listen(client), [client]);
}
