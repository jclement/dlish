// The routes, and the door in front of them. Search parameters are read here once, so screens get
// clean values whatever someone typed into the address bar.
import {
  createRootRoute,
  createRoute,
  createRouter,
  Link,
  Outlet,
  type RouterHistory,
  useLocation,
  useNavigate,
} from "@tanstack/react-router";
import { createContext, useContext, useEffect, useState } from "react";
import { useLiveUpdates } from "./api/events";
import { useSession } from "./api/queries";
import type { CardSearch } from "./api/watch";
import { sharedLink } from "./lib/link";
import { Add } from "./screens/Add";
import { AddCookies } from "./screens/AddCookies";
import { FrontDoor } from "./screens/FrontDoor";
import { Home } from "./screens/Home";
import { ItemSheet } from "./screens/ItemSheet";
import { Libraries } from "./screens/libraries/Libraries";
import { Settings } from "./screens/Settings";
import { Subscriptions } from "./screens/Subscriptions";
import { Videos } from "./screens/Videos";
import { Playing } from "./screens/watch/Playing";
import { ShowPage } from "./screens/watch/Show";
import { SortPage } from "./screens/watch/Sort";
import { SORTS, Watch } from "./screens/watch/Watch";
import { Frame } from "./ui/Frame";
import { Messages } from "./ui/messages";
import { LoadError, Loading, useTitle } from "./ui/parts";

type Search = Record<string, unknown>;

/** Text, or undefined. The router reads "12" as a number, so numbers are turned back. */
const text = (value: unknown) =>
  typeof value === "string" || typeof value === "number" ? String(value) || undefined : undefined;
const id = (value: unknown) => (Number.isInteger(value) && Number(value) > 0 ? Number(value) : undefined);

// ---- The door ----

// Keep incoming text in memory through sign-in. Never put it in a return
// address, history state or the lookup cache.
const Draft = createContext("");

function Root() {
  const navigate = useNavigate();
  const { pathname, searchStr, state } = useLocation();
  const [draft, setDraft] = useState("");
  useEffect(() => {
    if (pathname !== "/add") {
      setDraft("");
      return;
    }
    const params = new URLSearchParams(searchStr);
    // Links inside dlish have a usable href for a new tab. Only an in-app
    // click also supplies lookup state. A URL alone can never request it.
    if (state.lookup) setDraft("");
    if (params.has("url") || params.has("text")) {
      if (!state.lookup) setDraft(sharedLink(params.get("url") ?? "", params.get("text") ?? ""));
      navigate({ to: "/add", replace: true, search: {}, state: { lookup: state.lookup } });
    }
  }, [navigate, pathname, searchStr, state.lookup]);

  const session = useSession();
  return (
    <>
      {session.isPending ? (
        <main className="wrap">
          <Loading />
        </main>
      ) : session.isError ? (
        <main className="wrap">
          <LoadError error={session.error} retry={session.refetch} />
        </main>
      ) : session.data.signed_in ? (
        <Draft value={draft}>
          <App />
        </Draft>
      ) : (
        <FrontDoor key={String(session.data.setup_needed)} isFirstRun={session.data.setup_needed} />
      )}
      <Messages />
    </>
  );
}

function App() {
  useLiveUpdates();
  const { item } = rootRoute.useSearch();
  return (
    <Frame>
      <Outlet />
      {item && <ItemSheet key={item} id={item} />}
    </Frame>
  );
}

function NotFound() {
  useTitle("Not found");
  return (
    <div className="wrap pt-10">
      <h1>There is no page here</h1>
      <p className="mt-3">
        <Link to="/">Go to Home</Link>, or paste a link there.
      </p>
    </div>
  );
}

// ---- Routes ----

const rootRoute = createRootRoute({
  component: Root,
  notFoundComponent: NotFound,
  /** The video whose sheet is open, over any screen. */
  validateSearch: (search: Search): { item?: number } => ({ item: id(search.item) }),
});

const homeRoute = createRoute({ getParentRoute: () => rootRoute, path: "/", component: Home });

const addRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/add",
  validateSearch: (search: Search): { url?: string; text?: string } => ({
    url: text(search.url),
    text: text(search.text),
  }),
  component: function AddRoute() {
    const url = useLocation({ select: (location) => location.state.lookup ?? "" });
    return <Add key={url} url={url} draft={useContext(Draft)} />;
  },
});

const videosRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/videos",
  validateSearch: (search: Search): { q?: string; state?: string; library?: number; page?: number } => ({
    q: text(search.q),
    state: text(search.state),
    library: id(search.library),
    page: id(search.page),
  }),
  component: function VideosRoute() {
    const { q, state, library, page } = videosRoute.useSearch();
    return <Videos search={{ q, state, library, page }} />;
  },
});

const librariesRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/libraries",
  validateSearch: (search: Search): { test?: string } => ({ test: text(search.test) }),
  component: function LibrariesRoute() {
    return <Libraries test={librariesRoute.useSearch().test} />;
  },
});

const subscriptionsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/subscriptions",
  validateSearch: (search: Search): { show?: number } => ({ show: id(search.show) }),
  component: function SubscriptionsRoute() {
    return <Subscriptions show={subscriptionsRoute.useSearch().show} />;
  },
});

const cookiesRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/cookies",
  // `retry` is the stuck video to try again. It cannot be called `item`, which opens a sheet.
  validateSearch: (search: Search): { site?: string; retry?: number; url?: string } => ({
    site: text(search.site),
    retry: id(search.retry),
    url: text(search.url),
  }),
  component: function CookiesRoute() {
    const { site, retry, url } = cookiesRoute.useSearch();
    return <AddCookies key={site} site={site} item={retry} url={url} />;
  },
});

const settingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/settings",
  component: Settings,
});

const watchedFilter = (v: unknown): CardSearch["watched"] => (v === "yes" || v === "no" ? v : undefined);
const sortRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/watch/sort",
  validateSearch: (s: Search): { library?: number } => ({ library: id(s.library) }),
  component: function SortRoute() {
    return <SortPage library={sortRoute.useSearch().library} />;
  },
});
const watchRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/watch",
  validateSearch: (search: Search): CardSearch & { q?: string } => ({
    q: text(search.q),
    library: id(search.library),
    watched: watchedFilter(search.watched) ?? (search.unwatched === true ? "no" : undefined),
    group: search.group === "none" ? "none" : id(search.group),
    archived: search.archived === true || undefined,
    sort: SORTS.some(([sort]) => sort && sort === search.sort) ? text(search.sort) : undefined,
  }),
  component: function WatchRoute() {
    const { q, ...search } = watchRoute.useSearch();
    return <Watch words={q ?? ""} search={search} />;
  },
});

const showRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/watch/show",
  // A show's key comes from its site and may hold anything, so it is not part of the path.
  validateSearch: (
    search: Search,
  ): { library?: number; key?: string; watched?: CardSearch["watched"]; archived?: boolean } => ({
    library: id(search.library),
    key: text(search.key),
    watched: watchedFilter(search.watched),
    archived: search.archived === true || undefined,
  }),
  component: function ShowRoute() {
    const { library, key, watched, archived } = showRoute.useSearch();
    return library && key ? (
      <ShowPage library={library} showKey={key} watched={watched} archived={archived} />
    ) : (
      <NotFound />
    );
  },
});

const playingRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/watch/$id",
  /** Where to begin, in seconds, for a link to a moment. */
  validateSearch: (search: Search): { t?: number } => ({
    t: Number(search.t) >= 0 ? Number(search.t) : undefined,
  }),
  component: function PlayingRoute() {
    const { id: item } = playingRoute.useParams();
    const { t } = playingRoute.useSearch();
    return id(Number(item)) ? <Playing id={Number(item)} at={t} /> : <NotFound />;
  },
});

const routeTree = rootRoute.addChildren([
  homeRoute,
  addRoute,
  videosRoute,
  watchRoute,
  sortRoute,
  showRoute,
  playingRoute,
  subscriptionsRoute,
  librariesRoute,
  cookiesRoute,
  settingsRoute,
]);

/** Makes the router. Tests pass a history of their own. */
export function createAppRouter(history?: RouterHistory) {
  return createRouter({ routeTree, history, scrollRestoration: true });
}

declare module "@tanstack/react-router" {
  interface HistoryState {
    lookup?: string;
  }
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}
