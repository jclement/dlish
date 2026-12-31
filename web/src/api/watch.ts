// Reads and changes for browsing and playing. See queries.ts for how the cache is used.
import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type Page, request, requestPage } from "./client";
import type { Playback, WatchCard, WatchFound, WatchFront, WatchShow } from "./gen/api";

/** Everything about watching lives under one key, as one mark changes most of it. */
export const watchKey = ["watch"] as const;

/** False for a video that is playing: asking about it again would only disturb it. */
export const isBrowsing = ({ queryKey }: { queryKey: readonly unknown[] }) =>
  !(queryKey[0] === "watch" && queryKey[1] === "playback");

export interface CardSearch {
  library?: number;
  unwatched?: boolean;
  watched?: "yes" | "no";
  group?: number | "none";
  archived?: boolean;
  sort?: string;
}

export const useWatchFront = () =>
  useQuery({ queryKey: [...watchKey, "front"], queryFn: () => request<WatchFront>("GET", "/watch") });

export function useWatchCards({ library, unwatched, watched, group, archived, sort }: CardSearch) {
  const query = new URLSearchParams();
  if (library) query.set("library", String(library));
  if (group) query.set("group", String(group));
  if (archived) query.set("archived", "true");
  if (watched) query.set("watched", watched);
  else if (unwatched) query.set("unwatched", "true");
  const filters = query.toString();
  if (sort) query.set("sort", sort);
  return useInfiniteQuery({
    queryKey: [...watchKey, "cards", filters, sort],
    placeholderData: (previous, last) => (last?.queryKey[2] === filters ? previous : undefined),
    queryFn: ({ pageParam }) => requestPage<WatchCard[]>(`/watch/cards?${query}&page=${pageParam}`),
    initialPageParam: 1,
    getNextPageParam: ({ meta }: Page<WatchCard[]>) =>
      meta.page * meta.per_page < meta.total ? meta.page + 1 : undefined,
  });
}

/** Finds videos by words. What was found last stays until the next answer, so that typing does not flicker. */
export const useSearch = (words: string) =>
  useQuery({
    queryKey: [...watchKey, "search", words],
    // Using the signal ends a search whose words are not the last any more.
    queryFn: ({ signal }) =>
      request<WatchFound>("GET", `/watch/search?${new URLSearchParams({ q: words })}`, undefined, signal),
    enabled: words !== "",
    placeholderData: (last) => (words ? last : undefined),
  });

export const useShow = (library: number, key: string) =>
  useQuery({
    queryKey: [...watchKey, "show", library, key],
    queryFn: () =>
      request<WatchShow>("GET", `/shows?${new URLSearchParams({ library: String(library), key })}`),
  });

export const usePlayback = (id: number) =>
  useQuery({
    queryKey: [...watchKey, "playback", id],
    queryFn: () => request<Playback>("GET", `/items/${id}/playback`),
    // Where to go on must be true at the start, and must not jump after that.
    staleTime: 0,
    gcTime: 0,
    refetchOnReconnect: false,
    // The old video stays until the next one is known, so that full screen survives.
    placeholderData: keepPreviousData,
  });
