// The routes, and the door in front of them. Search parameters are read here once, so screens get
// clean values whatever someone typed into the address bar.
import {
  createRootRoute,
  createRoute,
  createRouter,
  Link,
  Outlet,
  type RouterHistory,
} from "@tanstack/react-router";
import { useLiveUpdates } from "./api/events";
import { useSession } from "./api/queries";
import { Add } from "./screens/Add";
import { AddCookies } from "./screens/AddCookies";
import { FrontDoor } from "./screens/FrontDoor";
import { Home } from "./screens/Home";
import { ItemSheet } from "./screens/ItemSheet";
import { Libraries } from "./screens/libraries/Libraries";
import { Settings } from "./screens/Settings";
import { Subscriptions } from "./screens/Subscriptions";
import { Videos } from "./screens/Videos";
import { Frame } from "./ui/Frame";
import { Messages } from "./ui/messages";
import { LoadError, Loading, useTitle } from "./ui/parts";

type Search = Record<string, unknown>;

/** Text, or undefined. The router reads "12" as a number, so numbers are turned back. */
const text = (value: unknown) =>
  typeof value === "string" || typeof value === "number" ? String(value) || undefined : undefined;
const id = (value: unknown) => (Number.isInteger(value) && Number(value) > 0 ? Number(value) : undefined);

// ---- The door ----

function Root() {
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
        <App />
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
  validateSearch: (search: Search): { url?: string } => ({ url: text(search.url) }),
  component: function AddRoute() {
    return <Add url={addRoute.useSearch().url ?? ""} />;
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

const routeTree = rootRoute.addChildren([
  homeRoute,
  addRoute,
  videosRoute,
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
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}
