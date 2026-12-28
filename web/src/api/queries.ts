// Every server read and the cache keys they live under. Screens use these hooks and never call the
// client for reads, so the event stream in events.ts knows where to put what it hears.
import { QueryClient, queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, request, requestPage } from "./client";
import type {
  Cookies,
  DeletePreview,
  Home,
  Item,
  Library,
  Lookup,
  Profile,
  Rule,
  Session,
  Settings,
  Status,
  Subscription,
} from "./gen/api";
import { withMissedItems } from "./home";

export const keys = {
  session: ["session"],
  status: ["status"],
  home: ["home"],
  items: ["items"],
  item: (id: number) => ["item", id],
  lookup: ["lookup"],
  preview: ["preview"],
  deletePlan: ["delete-plan"],
  libraries: ["libraries"],
  rules: ["rules"],
  profiles: ["profiles"],
  settings: ["settings"],
  cookies: ["cookies"],
  subscriptions: ["subscriptions"],
  subscription: (id: number) => ["subscriptions", id],
} as const;

/** Makes the cache. Events keep it fresh, so nothing is refetched on a timer or on focus. */
export function createQueryClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 30_000,
        refetchOnWindowFocus: false,
        // Trying again helps when dlish is restarting, never when it has said no.
        retry: (count, error) => count < 2 && error instanceof ApiError && error.code === "NO_ANSWER",
      },
    },
  });
  // A session can end at any moment. Asking again shows the sign-in page in place of the app.
  const onError = (error: Error) => {
    if (error instanceof ApiError && error.code === "UNAUTHORIZED")
      client.invalidateQueries({ queryKey: keys.session });
  };
  client.getQueryCache().config.onError = onError;
  client.getMutationCache().config.onError = onError;
  return client;
}

// ---- Reads ----

export const useSession = () =>
  useQuery({
    queryKey: keys.session,
    queryFn: () => request<Session>("GET", "/session"),
    staleTime: Infinity,
  });
export const useStatus = () =>
  useQuery({ queryKey: keys.status, queryFn: () => request<Status>("GET", "/status") });
export const useHome = () =>
  useQuery({ queryKey: keys.home, queryFn: () => withMissedItems(() => request<Home>("GET", "/home")) });
export const useLibraries = () =>
  useQuery({ queryKey: keys.libraries, queryFn: () => request<Library[]>("GET", "/libraries") });
export const useRules = () =>
  useQuery({ queryKey: keys.rules, queryFn: () => request<Rule[]>("GET", "/rules") });
export const useProfiles = () =>
  useQuery({ queryKey: keys.profiles, queryFn: () => request<Profile[]>("GET", "/profiles") });
export const useSettings = () =>
  useQuery({ queryKey: keys.settings, queryFn: () => request<Settings>("GET", "/settings") });
export const useCookies = () =>
  useQuery({ queryKey: keys.cookies, queryFn: () => request<Cookies[]>("GET", "/cookies") });
export const useItem = (id: number) =>
  useQuery({ queryKey: keys.item(id), queryFn: () => request<Item>("GET", `/items/${id}`) });

/** What deleting a video would do. It is asked afresh each time, since files change without a word. */
export const useDeletePreview = (id: number) =>
  useQuery({
    queryKey: [...keys.item(id), "delete-preview"],
    queryFn: () => request<DeletePreview>("GET", `/items/${id}/delete-preview`),
    gcTime: 0,
    staleTime: 0,
  });

export const useSubscriptions = () =>
  useQuery({ queryKey: keys.subscriptions, queryFn: () => request<Subscription[]>("GET", "/subscriptions") });
export const useSubscription = (id: number) =>
  useQuery({
    queryKey: keys.subscription(id),
    queryFn: () => request<Subscription>("GET", `/subscriptions/${id}`),
  });

export interface ItemSearch {
  q?: string;
  state?: string;
  library?: number;
  page?: number;
}

export function useItems(search: ItemSearch) {
  const query = new URLSearchParams();
  for (const [name, value] of Object.entries(search)) if (value) query.set(name, String(value));
  return useQuery({
    queryKey: [...keys.items, query.toString()],
    queryFn: () => requestPage<Item[]>(`/items?${query}`),
    placeholderData: (previous) => previous,
  });
}

/** Asks what a link is. It may take many seconds, and the answer's ID lasts only a few minutes. */
export const lookupOptions = (url: string) =>
  queryOptions({
    queryKey: [...keys.lookup, url],
    queryFn: () => request<Lookup>("POST", "/lookup", { url }),
    enabled: url !== "",
    staleTime: 2 * 60_000,
    gcTime: 2 * 60_000,
    retry: false,
  });

/**
 * Asks the server to decide again for every link already looked up, after the rules or libraries
 * changed. Library 0 means "follow the rules", so no site is asked twice.
 */
export async function refreshDecisions(client: QueryClient) {
  client.removeQueries({ queryKey: keys.preview });
  const known = client.getQueryCache().findAll({ queryKey: keys.lookup });
  await Promise.all(
    known.map(async ({ queryKey, state }) => {
      const lookup = state.data as Lookup | undefined;
      if (!lookup) return;
      try {
        const fresh = await request<Lookup>("POST", `/lookup/${lookup.id}/preview`, { library_id: 0 });
        // Its age stays, because the server forgets a lookup a few minutes after the first one.
        client.setQueryData(queryKey, fresh, { updatedAt: state.dataUpdatedAt });
      } catch {
        await client.invalidateQueries({ queryKey });
      }
    }),
  );
}

// ---- Changes ----

/** What a change makes out of date, so callers name keys rather than touch the cache. */
export function useChange<Input, Output>(
  run: (input: Input) => Promise<Output>,
  ...stale: (readonly unknown[])[]
) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: run,
    onSuccess: () => Promise.all(stale.map((queryKey) => client.invalidateQueries({ queryKey }))),
  });
}
