// Home: paste a link, see what needs a person, what is downloading and what has arrived.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { request } from "../api/client";
import type { Hold, Home as HomeData, Item, Status } from "../api/gen/api";
import { keys, useHome, useLibraries, useStatus } from "../api/queries";
import { bytes, count, dayName, versionAge } from "../lib/format";
import { siteName } from "../lib/link";
import { LOW_SPACE_BYTES, OLD_YTDLP_DAYS } from "../ui/Frame";
import { explainItem, JobActions, useRetryAll, useSiteRetry, useUpdateAndRetry } from "../ui/jobs";
import { toastError } from "../ui/messages";
import { PasteBox, usePasteAnywhere } from "../ui/PasteBox";
import { LoadError, Loading, Notice, Tape, Thumb, useTitle } from "../ui/parts";
import {
  isGettingSubtitles,
  ProgressLine,
  percentOf,
  VideoCard,
  VideoLink,
  VideoRow,
  Whereabouts,
} from "../ui/video";

export function Home() {
  const home = useHome();
  useTitle("");
  usePasteAnywhere();
  const pasteKey = /Mac|iPhone|iPad/.test(navigator.userAgent) ? "⌘V" : "Ctrl V";
  return (
    <>
      <div className="bg-panel py-4.5 md:pt-8.5 md:pb-7.5">
        <div className="wrap">
          <h1 className="sr-only">Home</h1>
          <PasteBox big />
          <p className="mt-3 hidden text-[13px] text-mute md:block">
            Or press{" "}
            <kbd className="rounded-[3px] border border-field px-1.5 py-px font-mono font-semibold">
              {pasteKey}
            </kbd>{" "}
            anywhere on this page. You see where it will be filed before anything downloads.
          </p>
        </div>
      </div>
      <div className="wrap">
        {home.isPending ? (
          <Loading />
        ) : home.isError ? (
          <LoadError error={home.error} retry={home.refetch} />
        ) : (
          <Lists home={home.data} />
        )}
      </div>
    </>
  );
}

function Section({ title, aside, children }: { title: string; aside?: ReactNode; children: ReactNode }) {
  return (
    <section className="mt-7.5 md:mt-10">
      <div className="mb-3.5 flex flex-wrap items-center gap-x-3.5">
        <h2>{title}</h2>
        {aside}
      </div>
      {children}
    </section>
  );
}

const hasClass = (errorClass: string) => (item: Item) => item.job?.error_class === errorClass;

interface SiteTrouble {
  site: string;
  items: Item[];
  /** How many more wait without being tried. */
  held: number;
}

/** Stopped videos of one class by site. A single one is left out, as it can speak for itself. */
function bySite(items: Item[], errorClass: string, holds: Hold[] = []): SiteTrouble[] {
  const stopped = items.filter(hasClass(errorClass));
  const sites = new Set([
    ...holds.flatMap(({ site }) => site ?? []),
    ...stopped.flatMap(({ job }) => job?.site ?? []),
  ]);
  return [...sites]
    .map((site) => ({
      site,
      items: stopped.filter(({ job }) => job?.site === site),
      held: holds.find((hold) => hold.site === site)?.count ?? 0,
    }))
    .filter(({ items, held }) => held > 0 || items.length > 1);
}

function Lists({ home }: { home: HomeData }) {
  const { data: status } = useStatus();
  const stuck = [...home.needs_you, ...home.waiting];
  const outdated = home.needs_you.filter(hasClass("extractor"));
  const noSpace = stuck.filter(hasClass("disk_full"));
  const signIn = bySite(home.needs_you, "needs_login", home.holds);
  const members = bySite(home.needs_you, "members_only");
  const away = home.holds.filter(
    ({ library_id: library }) => library && !noSpace.some((item) => item.library_id === library),
  );
  // One cause gives one notice, so those videos are not repeated below it.
  const noticed = new Set([
    ...outdated,
    ...noSpace,
    ...[...signIn, ...members].flatMap(({ items }) => items),
  ]);
  const needsYou = home.needs_you.filter((item) => !noticed.has(item));
  const later = home.waiting.filter((item) => item.job?.error_class && !item.job.held && !noticed.has(item));
  const queued = home.waiting.filter((item) => !item.job?.error_class);
  const isEmpty = !stuck.length && !home.downloading.length && !home.arrived.length;

  if (isEmpty) return <FirstVisit status={status} />;
  return (
    <>
      {noSpace.length > 0 && <DiskFull items={noSpace} status={status} />}
      {outdated.length > 0 && <Outdated items={outdated} status={status} />}
      {away.map((hold) => (
        <LibraryAway key={hold.library_id} hold={hold} />
      ))}
      {signIn.map((trouble) => (
        <SignIn key={trouble.site} {...trouble} />
      ))}
      {members.map(({ site, items }) => (
        <MembersOnly key={site} site={site} items={items} />
      ))}
      {needsYou.length > 0 && <NeedsYou items={needsYou} />}
      <Queue
        downloading={home.downloading}
        queued={queued}
        queuedCount={home.queued_count}
        isPaused={status?.paused ?? false}
      />
      {later.length > 0 && (
        <Section title="Trying again later" aside={<span className="text-mute">Nothing for you to do</span>}>
          <ul>
            {later.map((item) => (
              <Trouble key={item.id} item={item} />
            ))}
          </ul>
        </Section>
      )}
      <Arrived items={home.arrived} />
    </>
  );
}

// ---- Trouble ----

function DiskFull({ items, status }: { items: Item[]; status: Status | undefined }) {
  const retry = useRetryAll(items);
  const free = status && Math.min(...status.libraries.map((library) => library.free_bytes));
  return (
    <section className="mt-7.5 md:mt-10">
      <Notice
        title="The disk is full, so downloads are waiting"
        actions={
          <button
            type="button"
            className="btn btn-go"
            disabled={retry.isPending}
            onClick={() => retry.mutate()}
          >
            {items.length === 1 ? "Try again" : `Try ${items.length} again`}
          </button>
        }
      >
        <p>
          {free !== undefined && Number.isFinite(free) && `There is ${bytes(free)} left. `}
          dlish stops at {bytes(LOW_SPACE_BYTES)} so no file is cut off half way. Make some room, then try
          again. What was already downloaded is kept.
        </p>
        <TitleList items={items} />
      </Notice>
    </section>
  );
}

function Outdated({ items, status }: { items: Item[]; status: Status | undefined }) {
  const update = useUpdateAndRetry(items);
  const age = versionAge(status?.ytdlp.current ?? "") ?? 0;
  const sites = [...new Set(items.map((item) => siteName(item.media.site)))].join(" and ");
  const isUpdating = update.isPending || status?.ytdlp.updating;
  return (
    <section className="mt-7.5 md:mt-10">
      <Notice
        title={`${sites} changed something. yt-dlp needs an update`}
        actions={
          <button type="button" className="btn btn-go" disabled={isUpdating} onClick={() => update.mutate()}>
            {isUpdating ? "Updating yt-dlp" : `Update and retry ${items.length}`}
          </button>
        }
      >
        <p>
          {count(items.length, "download")} failed.
          {age > OLD_YTDLP_DAYS && ` Your yt-dlp is ${count(age, "day")} old.`} dlish tests a new version
          first and goes back to the old one if that fails.
        </p>
        <TitleList items={items} />
      </Notice>
    </section>
  );
}

/** Says why downloads for a library wait. They go on by themselves, so there is no button. */
function LibraryAway({ hold }: { hold: Hold }) {
  const { data: libraries = [] } = useLibraries();
  const name = libraries.find((library) => library.id === hold.library_id)?.name ?? "a library";
  return (
    <section className="mt-7.5 md:mt-10">
      <Notice
        title={`${count(hold.count, "download")} for ${name} ${hold.count === 1 ? "is" : "are"} waiting`}
      >
        <p>
          {hold.problem} Once that is put right, they go on by themselves. Other libraries are not held up.
        </p>
      </Notice>
    </section>
  );
}

function CookiesLink({ site, items }: { site: string; items: Item[] }) {
  return (
    <Link to="/cookies" search={{ site, retry: items[0]?.id }} className="btn btn-go">
      Add cookies
    </Link>
  );
}

function SignIn({ site, items, held }: SiteTrouble) {
  const retry = useSiteRetry(site);
  return (
    <section className="mt-7.5 md:mt-10">
      <Notice
        title={`${siteName(site)} wants you signed in`}
        actions={
          <>
            <CookiesLink site={site} items={items} />
            <button
              type="button"
              className="btn btn-text"
              disabled={retry.isPending}
              onClick={() => retry.mutate()}
            >
              Try again
            </button>
          </>
        }
      >
        <p>
          {items.length > 0 && `It refused ${count(items.length, "video")}. `}
          {held > 0 &&
            `${count(held, "more", "more")} of the same channel or playlist ${held === 1 ? "waits" : "wait"} until this is settled. `}
          Add a cookies file and dlish goes on.
        </p>
        {items.length > 0 && <TitleList items={items} />}
      </Notice>
    </section>
  );
}

function MembersOnly({ site, items }: { site: string; items: Item[] }) {
  const retry = useRetryAll(items);
  return (
    <section className="mt-7.5 md:mt-10">
      <Notice
        title={`${count(items.length, "video")} from ${siteName(site)} are for paying members`}
        actions={
          <>
            <CookiesLink site={site} items={items} />
            <button
              type="button"
              className="btn btn-text"
              disabled={retry.isPending}
              onClick={() => retry.mutate()}
            >
              Try again
            </button>
          </>
        }
      >
        <p>If you are a member, add a cookies file and dlish tries them again.</p>
        <TitleList items={items} />
      </Notice>
    </section>
  );
}

function TitleList({ items }: { items: Item[] }) {
  return (
    <details className="mt-2">
      <summary className="inline-flex min-h-8 items-center underline underline-offset-3">
        Show {count(items.length, "video")}
      </summary>
      <ul>
        {items.map((item) => (
          <li key={item.id}>
            <VideoLink item={item}>{item.media.title}</VideoLink>
          </li>
        ))}
      </ul>
    </details>
  );
}

function NeedsYou({ items }: { items: Item[] }) {
  return (
    <Section title="Needs you" aside={<span className="text-mute">{count(items.length, "video")}</span>}>
      <ul>
        {items.map((item) => (
          <Trouble key={item.id} item={item} />
        ))}
      </ul>
    </Section>
  );
}

function Trouble({ item }: { item: Item }) {
  const { label, text } = explainItem(item);
  return (
    <li className="grid grid-cols-[84px_1fr] items-start gap-x-3 gap-y-2 border-t border-line py-3 last:border-b md:grid-cols-[112px_1fr_auto] md:items-center md:gap-4.5">
      <Thumb src={item.media.thumbnail} isGrey />
      <div>
        <h3>
          <VideoLink item={item}>{item.media.title}</VideoLink>
        </h3>
        <p>
          <span className="problem problem-mark">{label}</span> {text}
        </p>
      </div>
      <div className="col-start-2 md:col-start-3">
        <JobActions item={item} />
      </div>
    </li>
  );
}

// ---- Downloading ----

function PauseButton({ isPaused }: { isPaused: boolean }) {
  const client = useQueryClient();
  const change = useMutation({
    mutationFn: () => request<Status>("POST", isPaused ? "/queue/resume" : "/queue/pause"),
    onSuccess: (status) => client.setQueryData(keys.status, status),
    onError: toastError,
  });
  return (
    <button
      type="button"
      className={`btn ml-auto ${isPaused ? "btn-go" : "btn-text"}`}
      disabled={change.isPending}
      onClick={() => change.mutate()}
    >
      {isPaused ? "Resume" : "Pause all"}
    </button>
  );
}

function Queue({
  downloading,
  queued,
  queuedCount,
  isPaused,
}: {
  downloading: Item[];
  queued: Item[];
  /** All that wait, of which `queued` is the start. */
  queuedCount: number;
  isPaused: boolean;
}) {
  // Pausing puts running downloads back in the queue. Those already begun stay in view.
  const begun = isPaused ? [...downloading, ...queued.filter((item) => item.job?.progress)] : downloading;
  const [lead, ...others] = begun;
  const waiting = Math.max(queuedCount, queued.length) + downloading.length - begun.length;
  if (!lead && !waiting && !isPaused) return null;
  // That page lists what is not on disk yet, so it has nothing to show for subtitles.
  const isListed = !queued.length || queued.some((item) => !isGettingSubtitles(item));
  const queueLink = waiting > 0 && (
    <p>
      <b>{lead ? `${count(waiting, "more", "more")} waiting.` : `${count(waiting, "video")} waiting.`}</b>{" "}
      {isListed && (
        <Link to="/videos" search={{ state: "wanted" }}>
          Show the queue
        </Link>
      )}
    </p>
  );
  return (
    <Section
      title={isPaused ? "Downloads are paused" : lead ? "Downloading now" : "Waiting"}
      aside={<PauseButton isPaused={isPaused} />}
    >
      {lead ? (
        <div className="grid gap-5.5 md:grid-cols-[minmax(0,1.12fr)_minmax(0,1fr)] md:gap-8">
          <article>
            <Thumb src={lead.media.thumbnail} percent={percentOf(lead)} className="-mx-4 md:mx-0" />
            <h3 className="mt-3.5 text-[22px] leading-[1.15] font-stretch-[92%]">
              <VideoLink item={lead}>{lead.media.title}</VideoLink>
            </h3>
            <ProgressLine item={lead} isPaused={isPaused} />
            <Whereabouts item={lead} />
          </article>
          <ul className="grid content-start gap-4">
            {others.map((item) => (
              <li key={item.id} className="border-b border-line pb-4 last:border-0">
                <VideoRow item={item} percent={percentOf(item)}>
                  <ProgressLine item={item} isPaused={isPaused} />
                </VideoRow>
              </li>
            ))}
            {queueLink && <li>{queueLink}</li>}
          </ul>
        </div>
      ) : (
        queueLink || (
          <p className="text-mute">Nothing is waiting. New links you add will stay in the queue.</p>
        )
      )}
    </Section>
  );
}

// ---- Arrived ----

/** Groups videos, already newest first, by the day they were added. */
function byDay(items: Item[]): [string, Item[]][] {
  const days = new Map<string, Item[]>();
  for (const item of items) {
    const day = dayName(item.added_at);
    days.set(day, [...(days.get(day) ?? []), item]);
  }
  return [...days];
}

/** Enough videos for one large picture with small ones beside it. */
const MOSAIC_MIN = 3;
const MOSAIC_MAX = 5;

function Arrived({ items }: { items: Item[] }) {
  const { data: libraries = [] } = useLibraries();
  if (!items.length) return null;
  const total = libraries.reduce((sum, library) => sum + library.item_count, 0);
  const size = libraries.reduce((sum, library) => sum + library.size_bytes, 0);
  return (
    <Section
      title="Arrived"
      aside={
        <>
          {total > 0 && (
            <span className="text-mute">
              {count(total, "video")}, {bytes(size)}
            </span>
          )}
          <Link to="/videos" className="ml-auto flex min-h-11 items-center">
            Search everything
          </Link>
        </>
      }
    >
      {byDay(items).map(([day, videos], index) => (
        <Day key={day} name={day} items={videos} hasMosaic={index === 0 && videos.length >= MOSAIC_MIN} />
      ))}
    </Section>
  );
}

function Day({ name, items, hasMosaic }: { name: string; items: Item[]; hasMosaic: boolean }) {
  const mosaic = hasMosaic ? items.slice(0, MOSAIC_MAX) : [];
  const rows = items.slice(mosaic.length);
  const [big, ...small] = mosaic;
  return (
    <div className="grid gap-2.5 border-t border-line pt-4.5 pb-7 md:grid-cols-[120px_1fr] md:gap-5">
      <h3>{name}</h3>
      <div className="grid gap-6">
        {big && (
          <ul className="grid gap-5.5 md:grid-cols-[minmax(0,1.04fr)_minmax(0,1fr)] md:gap-5">
            <li>
              <VideoCard item={big} isBig />
            </li>
            <li>
              <ul className="grid grid-cols-2 gap-x-5 gap-y-4">
                {small.map((item) => (
                  <li key={item.id}>
                    <VideoCard item={item} />
                  </li>
                ))}
              </ul>
            </li>
          </ul>
        )}
        {rows.length > 0 && (
          <ul className="grid gap-x-7 gap-y-3.5 md:grid-cols-2">
            {rows.map((item) => (
              <li key={item.id}>
                <VideoRow item={item} />
              </li>
            ))}
          </ul>
        )}
      </div>
    </div>
  );
}

// ---- First visit ----

function FirstVisit({ status }: { status: Status | undefined }) {
  const { data: libraries } = useLibraries();
  const fallback = libraries?.find((library) => library.is_default);
  const broken = status?.libraries.filter((library) => library.problem) ?? [];
  const free = status?.libraries.length
    ? Math.min(...status.libraries.map((library) => library.free_bytes))
    : undefined;
  return (
    <>
      <section className="mt-10">
        <h2>Nothing here yet. Paste a link above and it will be the first.</h2>
      </section>
      {fallback && (
        <section className="mt-10 border-t border-line py-5.5">
          <p className="flex flex-wrap items-center gap-x-5 gap-y-3">
            A video goes to <Tape id={fallback.id} big />
          </p>
          <p className="mt-3 text-mute">
            On disk, that is <code className="text-ink">{fallback.path}</code>
          </p>
        </section>
      )}
      <p className="max-w-[62ch] text-mute">
        dlish starts with a few libraries and rules. When you want kids’ channels in one folder and concerts
        in another, <Link to="/libraries">add a library and a rule</Link>.
      </p>
      {status && (
        <Section title={broken.length ? "Not ready yet" : "Ready to go"}>
          <ul className="border-t border-line">
            <Check isReady={!status.ytdlp.problem}>
              {status.ytdlp.problem ?? `yt-dlp ${status.ytdlp.current} is installed.`}
            </Check>
            {broken.map((library) => (
              <Check key={library.library_id} isReady={false}>
                <Tape id={library.library_id} /> {library.problem}
              </Check>
            ))}
            {!broken.length && free !== undefined && (
              <Check isReady>Every library can be written to, and there is {bytes(free)} free.</Check>
            )}
          </ul>
        </Section>
      )}
    </>
  );
}

function Check({ isReady, children }: { isReady: boolean; children: ReactNode }) {
  return (
    <li className="grid grid-cols-[80px_1fr] gap-3 border-b border-line py-3">
      <b className={isReady ? "" : "problem"}>{isReady ? "Ready" : "Problem"}</b>
      <span>{children}</span>
    </li>
  );
}
