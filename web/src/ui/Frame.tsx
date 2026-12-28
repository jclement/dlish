// What surrounds every screen: the bar at the top, the navigation (at the bottom on a phone), and
// the short state of the disk and yt-dlp.
import { Link, useNavigate, useRouterState } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef } from "react";
import { useIsLive } from "../api/events";
import type { Status } from "../api/gen/api";
import { useStatus } from "../api/queries";
import { bytes, count, versionAge } from "../lib/format";
import { SEARCH_BOX, TYPING } from "../lib/keys";
import { Moving } from "../screens/Refile";
import { Deleting } from "./Deleting";

/** dlish pauses downloads below this, so that no file is cut off half way. */
export const LOW_SPACE_BYTES = 5e9;
/** YouTube changes often enough that a version this old is likely to fail. */
export const OLD_YTDLP_DAYS = 30;

export function Logo() {
  return (
    <svg width="86" height="34" viewBox="0 0 86 34" role="img" aria-label="dlish">
      <path fill="#8fc7f4" d="M0 0H86L81 6 86 12 82 17 86 23 81 28 86 34H0L5 28 0 22 4 17 0 11 5 6Z" />
      <g fill="none" stroke="#0b1a26" strokeWidth="4.2">
        <circle cx="18" cy="19.5" r="5.4" />
        <path d="M23.400 5v22M32 5v22M40 13v14M40 5.500v4M57 15.200c-1.800-1.600-8.800-2.100-8.800 1.300 0 3.700 9 1.600 9 5.600 0 3.800-7.600 3.500-9.700 1.200M64.500 5v22M64.500 19c0-5.600 9-5.800 9 0v8" />
      </g>
    </svg>
  );
}

const NAVIGATION = [
  { to: "/", name: "Home", icon: <path d="M3 10l7-6 7 6v7H3z" />, also: ["/add", "/videos", "/cookies"] },
  {
    to: "/watch",
    name: "Watch",
    icon: <path d="M2 4h16v12H2zM8 7.500v5l4.500-2.500z" />,
    also: [] as string[],
  },
  {
    to: "/subscriptions",
    name: "Subscriptions",
    icon: <path d="M3 5h14v8H3zM6 16h8M10 7v4M8 9h4" />,
    also: [] as string[],
  },
  {
    to: "/libraries",
    name: "Libraries",
    icon: <path d="M3 4h8v4H3zM3 12h14v4H3zM14 4l3 2-3 2" />,
    also: [] as string[],
  },
  {
    to: "/settings",
    name: "Settings",
    icon: (
      <>
        <path d="M3 6h8M15 6h2M3 14h2M9 14h8" />
        <circle cx="13" cy="6" r="2" />
        <circle cx="7" cy="14" r="2" />
      </>
    ),
    also: [] as string[],
  },
] as const;

/** The disk with the least room, as that is the one that will stop a download. */
function DiskState({ status }: { status: Status }) {
  const broken = status.libraries.find((library) => library.problem);
  if (broken) {
    return (
      <Link to="/libraries" className="problem">
        A library has a problem
      </Link>
    );
  }
  if (!status.libraries.length) return null;
  const free = Math.min(...status.libraries.map((library) => library.free_bytes));
  return free < LOW_SPACE_BYTES ? (
    <b className="problem">{bytes(free)} free</b>
  ) : (
    <span>{bytes(free)} free</span>
  );
}

function YtdlpState({ ytdlp }: Pick<Status, "ytdlp">) {
  const age = versionAge(ytdlp.current) ?? 0;
  const [text, isBad] = ytdlp.updating
    ? ["updating", false]
    : ytdlp.problem
      ? ["needs a look", true]
      : age > OLD_YTDLP_DAYS
        ? [`${count(age, "day")} old`, true]
        : ["up to date", false];
  return (
    <Link to="/settings" className="hidden no-underline hover:underline md:inline">
      yt-dlp {isBad ? <b className="problem">{text}</b> : text}
    </Link>
  );
}

function SystemState() {
  const { data: status } = useStatus();
  const isLive = useIsLive();
  return (
    <p className="ml-auto flex gap-4.5 text-[13px] whitespace-nowrap text-mute">
      {!isLive && <b className="problem">Reconnecting</b>}
      {status?.paused && <b className="text-ink">Paused</b>}
      {status && <DiskState status={status} />}
      {status && <YtdlpState ytdlp={status.ytdlp} />}
    </p>
  );
}

/** `/` goes to the search box from anywhere, except while someone is typing. */
function useSearchKey() {
  const navigate = useNavigate();
  useEffect(() => {
    const onKey = async (event: KeyboardEvent) => {
      if (event.key !== "/" || event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey)
        return;
      const target = event.target instanceof Element ? event.target : document.body;
      if (target.closest(TYPING) || document.querySelector("dialog[open]")) return;
      event.preventDefault();
      if (!document.getElementById(SEARCH_BOX)) await navigate({ to: "/watch" });
      document.getElementById(SEARCH_BOX)?.focus();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [navigate]);
}

export function Frame({ children }: { children: ReactNode }) {
  const path = useRouterState({ select: (state) => state.location.pathname });
  const main = useRef<HTMLElement>(null);
  const lastPath = useRef(path);

  // A new page is announced and read from its start, as it would be without a client-side router.
  useEffect(() => {
    if (lastPath.current === path) return;
    lastPath.current = path;
    window.scrollTo(0, 0);
    if (!main.current?.contains(document.activeElement)) main.current?.focus({ preventScroll: true });
  }, [path]);

  useSearchKey();

  return (
    <>
      <a href="#main" className="absolute -top-20 left-3 z-30 bg-ink p-3 text-bg focus:top-2">
        Skip to content
      </a>
      <header className="z-10 border-b border-line bg-bg md:sticky md:top-0">
        <div className="wrap flex h-13 items-center gap-7 md:h-14">
          <Link to="/" aria-label="dlish, home" className="block leading-none">
            <Logo />
          </Link>
          <nav
            aria-label="Main"
            className="fixed inset-x-0 bottom-0 z-10 flex h-[calc(60px+env(safe-area-inset-bottom))] border-t border-line bg-bg pb-[env(safe-area-inset-bottom)] md:static md:h-full md:gap-1 md:border-0 md:pb-0"
          >
            {NAVIGATION.map(({ to, name, icon, also }) => {
              const isBelow = to !== "/" && path.startsWith(`${to}/`);
              const isHere = path === to || isBelow || (also as readonly string[]).includes(path);
              return (
                <Link
                  key={to}
                  to={to}
                  aria-current={isHere ? "page" : undefined}
                  className={`flex flex-auto flex-col items-center justify-center gap-0.5 border-t-3 text-[13px] font-semibold no-underline hover:text-ink md:flex-none md:border-y-3 md:border-t-transparent md:px-3 md:text-[15px] ${isHere ? "border-ink text-ink" : "border-transparent text-mute"}`}
                >
                  <svg
                    className="size-5 md:hidden"
                    viewBox="0 0 20 20"
                    fill="none"
                    stroke="currentColor"
                    strokeWidth="1.8"
                    aria-hidden="true"
                  >
                    {icon}
                  </svg>
                  {name}
                </Link>
              );
            })}
          </nav>
          <SystemState />
        </div>
      </header>
      <Deleting />
      <Moving />
      <main id="main" ref={main} tabIndex={-1}>
        {children}
      </main>
    </>
  );
}
