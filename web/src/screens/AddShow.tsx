// Adding a whole channel or playlist: subscribe or download once, which videos, and where they go.
// The button always says how many videos it will download.
import {
  keepPreviousData,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { ApiError, request, requestPage } from "../api/client";
import type {
  AddedShow,
  AddShowRequest,
  Listing,
  ListingEntry,
  Lookup,
  Pick,
  PickCount,
  PreviewRequest,
} from "../api/gen/api";
import { keys, lookupOptions, useLibraries, useStatus } from "../api/queries";
import { clock, count } from "../lib/format";
import { SKIP_NOTHING, type SkipDraft, skipOf } from "../lib/keeping";
import { FolderTree } from "../ui/FolderTree";
import { toast, toastError } from "../ui/messages";
import { FormError, Tape, Thumb, Tick } from "../ui/parts";
import { ActionBar, LibraryChoice, QualityChoice, Reason, TwoColumns } from "./addParts";
import { SkipFields } from "./SkipFields";

type What = "all" | "newest" | "since" | "chosen" | "none";

const NEWEST_AT_FIRST = 10;

interface Choice {
  subscribe: boolean;
  what: What;
  newest: number;
  since: string;
  ticked: ReadonlySet<number>;
  /** Also take those that were deleted or skipped before. */
  again: boolean;
  libraryID: number;
  profileID: number;
  skip: SkipDraft;
}

/** A channel can hold thousands of videos, so everything is never its first offer. */
function firstPick(listing: Listing, subscribe: boolean): What {
  if (listing.source !== "channel") return "all";
  return subscribe ? "none" : "newest";
}

function pickOf({ what, newest, since, ticked, again }: Choice): Pick {
  const also = again ? { again } : {};
  switch (what) {
    case "newest":
      return { what, newest, ...also };
    case "since":
      return { what, since, ...also };
    case "chosen":
      // A tick is on purpose, and the list says which ones were deleted.
      return { what, entries: [...ticked].sort((a, b) => a - b), again: true };
    default:
      return { what, ...also };
  }
}

const wordFor = (listing: Listing) => (listing.source === "channel" ? "channel" : "playlist");

export function AddShow({ lookup, listing, url }: { lookup: Lookup; listing: Listing; url: string }) {
  const [choice, setChoice] = useState<Choice>(() => {
    const subscribe = !listing.subscription_id;
    return {
      subscribe,
      what: firstPick(listing, subscribe),
      newest: NEWEST_AT_FIRST,
      since: "",
      ticked: new Set(),
      again: false,
      libraryID: lookup.decision.library_id,
      profileID: 0,
      // Few people want these from a whole channel. A playlist was put together on purpose.
      skip: listing.source === "channel" ? { ...SKIP_NOTHING, shorts: true, members: true } : SKIP_NOTHING,
    };
  });
  const change = (part: Partial<Choice>) => setChoice((old) => ({ ...old, ...part }));
  const { preview, isOwnLibrary } = usePreview(lookup, choice);
  const add = useAdd(lookup, listing, choice, url);
  const { data: status } = useStatus();
  const health = status?.libraries.find((library) => library.library_id === choice.libraryID);
  const picked = preview.data?.picked;
  // While a new count is on its way, the button still shows the old one.
  const isCounted = picked && !preview.isPlaceholderData;
  return (
    <>
      <TwoColumns>
        <About listing={listing} />
        <div>
          <GoesTo
            lookup={lookup}
            shown={preview.data}
            isOwnLibrary={isOwnLibrary}
            choice={choice}
            change={change}
          />
          <HowOften listing={listing} choice={choice} change={change} />
          <WhichVideos listing={listing} choice={choice} change={change} />
          {choice.subscribe && (
            <div className="border-b border-line py-4.5">
              <SkipFields
                value={choice.skip}
                change={(part) => change({ skip: { ...choice.skip, ...part } })}
              />
            </div>
          )}
          <div className="border-b border-line py-4.5">
            <QualityChoice
              libraryID={choice.libraryID}
              value={choice.profileID}
              onChange={(profileID) => change({ profileID })}
            />
          </div>
          {health?.problem && <p className="problem problem-mark pt-4.5">{health.problem}</p>}
          <FormError error={preview.error} />
          <div aria-live="polite" className="pt-4.5">
            {picked &&
              (listing.count ? (
                <Outcome picked={picked} subscribe={choice.subscribe} />
              ) : (
                <NothingListed choice={choice} />
              ))}
          </div>
          {choice.what !== "chosen" && (choice.again || Boolean(picked?.removed)) && (
            <Tick
              label="Also download the videos I deleted or skipped before"
              checked={choice.again}
              onChange={(again) => change({ again })}
            />
          )}
          <ActionBar
            label={add.isPending ? "Adding" : buttonLabel(choice.subscribe, picked)}
            isDisabled={add.isPending || !isCounted || (!choice.subscribe && picked?.new === 0)}
            onPress={() => add.mutate()}
          />
        </div>
      </TwoColumns>
      <Entries lookup={lookup} listing={listing} choice={choice} change={change} />
    </>
  );
}

/** "Subscribe and download 24", "Subscribe", "Download 24" or "Download up to 24". */
export function buttonLabel(subscribe: boolean, picked: PickCount | undefined): string {
  if (!picked?.new) return subscribe ? "Subscribe" : "Download";
  const amount = `${picked.is_limit ? "up to " : ""}${picked.new.toLocaleString("en")}`;
  return subscribe ? `Subscribe and download ${amount}` : `Download ${amount}`;
}

// ---- Talking to the server ----

/** Asks what the choices come to: the count for the button, and an example of a path. */
function usePreview(lookup: Lookup, choice: Choice) {
  const isOwnLibrary = choice.libraryID !== lookup.decision.library_id;
  const body: PreviewRequest = {
    library_id: isOwnLibrary ? choice.libraryID : 0,
    pick: pickOf(choice),
    ...(choice.subscribe && { skip: skipOf(choice.skip) }),
  };
  const preview = useQuery({
    queryKey: [...keys.preview, lookup.id, body],
    queryFn: () => request<Lookup>("POST", `/lookup/${lookup.id}/preview`, body),
    placeholderData: keepPreviousData,
    retry: false,
  });
  return { preview, isOwnLibrary };
}

function useAdd(lookup: Lookup, listing: Listing, choice: Choice, url: string) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const send = async () => {
    const isOwnLibrary = choice.libraryID !== lookup.decision.library_id;
    const wanted: AddShowRequest = {
      lookup_id: lookup.id,
      subscribe: choice.subscribe,
      pick: pickOf(choice),
      ...(choice.subscribe && { skip: skipOf(choice.skip) }),
      ...(isOwnLibrary && { library_id: choice.libraryID }),
      ...(choice.profileID && { profile_id: choice.profileID }),
    };
    try {
      return await request<AddedShow>("POST", "/shows", wanted);
    } catch (error) {
      if (!(error instanceof ApiError && error.code === "NOT_FOUND")) throw error;
    }
    // The server forgets a lookup after a while. Ticks point into the old list, so they cannot be sent.
    const fresh = await client.fetchQuery({ ...lookupOptions(url), staleTime: 0 });
    if (choice.what === "chosen")
      throw new Error("The list was too old, so dlish read it again. Tick your videos once more.");
    if (fresh.decision.library_id !== lookup.decision.library_id)
      throw new Error("The rules have changed since you looked. Check where it goes, then add it.");
    return request<AddedShow>("POST", "/shows", { ...wanted, lookup_id: fresh.id });
  };
  return useMutation({
    mutationFn: send,
    onSuccess: ({ subscription_id: id, counts }) => {
      const queued = counts.new
        ? `${count(counts.new, "video")} added to the queue.`
        : listing.count
          ? "Nothing to download now."
          : "The site listed no videos yet.";
      toast(choice.subscribe ? `Subscribed to ${listing.title}. ${queued}` : queued);
      if (choice.subscribe) navigate({ to: "/subscriptions", search: { show: id } });
      else navigate({ to: "/" });
    },
    onError: toastError,
    onSettled: () => {
      for (const queryKey of [keys.home, keys.subscriptions]) client.invalidateQueries({ queryKey });
      for (const queryKey of [keys.lookup, keys.preview])
        client.removeQueries({ queryKey, type: "inactive" });
    },
  });
}

// ---- What it is, and where it goes ----

function About({ listing }: { listing: Listing }) {
  return (
    <div>
      <Thumb src={listing.thumbnail} className="-mx-4 md:mx-0" />
      <h1 className="mt-4">{listing.title}</h1>
      <p className="mt-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1">
        {listing.channel && listing.channel !== listing.title && <b>{listing.channel}</b>}
        <span className="text-mute">{listing.source === "channel" ? "Channel" : "Playlist"}</span>
        <span className="text-mute">{count(listing.count, "video")}</span>
        <span className="text-mute">{listing.site}</span>
      </p>
      {listing.subscription_id && (
        <p className="mt-4">
          <b>You are subscribed to this.</b>{" "}
          <Link to="/subscriptions" search={{ show: listing.subscription_id }}>
            Show the subscription
          </Link>
        </p>
      )}
    </div>
  );
}

interface ChoiceProps {
  choice: Choice;
  change: (part: Partial<Choice>) => void;
}

function GoesTo({
  lookup,
  shown,
  isOwnLibrary,
  choice,
  change,
}: ChoiceProps & { lookup: Lookup; shown: Lookup | undefined; isOwnLibrary: boolean }) {
  const { data: libraries = [] } = useLibraries();
  const ruled = libraries.find((library) => library.id === lookup.decision.library_id)?.name;
  const destination = shown?.destination ?? lookup.destination;
  return (
    <div className="border-b border-line pb-5">
      <div aria-live="polite">
        <div className="flex flex-wrap items-center gap-4">
          <h2 className="text-[26px]">Goes to</h2>
          <Tape id={choice.libraryID} big stick />
        </div>
        {isOwnLibrary ? (
          <p className="my-4 max-w-[60ch]">
            <b>Your choice, for all of its videos.</b> The rules said {ruled}.
          </p>
        ) : (
          <Reason lookup={lookup} />
        )}
        {destination && (
          <>
            <FolderTree destination={destination} />
            <p className="mt-2 text-[13px] text-mute">
              One video as an example. The others go beside it. Its date can be a guess until the video itself
              is opened, and then the number changes with it.
            </p>
          </>
        )}
      </div>
      <LibraryChoice value={choice.libraryID} onChange={(libraryID) => change({ libraryID })} />
    </div>
  );
}

// ---- The choices ----

interface OptionProps {
  group: string;
  isChosen: boolean;
  onChoose: () => void;
  label: string;
  /** A control that belongs to this option, beside it so that it has a label of its own. */
  extra?: ReactNode;
  children?: ReactNode;
}

function Option({ group, isChosen, onChoose, label, extra, children }: OptionProps) {
  return (
    <div className="flex flex-wrap items-center gap-x-3">
      <label className="flex min-h-11 cursor-pointer items-center gap-2.5 py-1">
        <input type="radio" name={group} className="tick" checked={isChosen} onChange={onChoose} />
        <span>
          <span className={children ? "font-[650]" : ""}>{label}</span>
          {children && <span className="block text-mute">{children}</span>}
        </span>
      </label>
      {isChosen && extra}
    </div>
  );
}

function HowOften({ listing, choice, change }: ChoiceProps & { listing: Listing }) {
  if (listing.subscription_id) return null;
  const choose = (subscribe: boolean) => change({ subscribe, what: firstPick(listing, subscribe) });
  return (
    <fieldset className="border-b border-line py-4.5">
      <legend className="sr-only">How often</legend>
      <Option group="how" label="Subscribe" isChosen={choice.subscribe} onChoose={() => choose(true)}>
        Download it, then keep checking for new videos.
      </Option>
      <Option group="how" label="Download once" isChosen={!choice.subscribe} onChoose={() => choose(false)}>
        Take what is there today and forget the {wordFor(listing)}.
      </Option>
    </fieldset>
  );
}

function WhichVideos({ listing, choice, change }: ChoiceProps & { listing: Listing }) {
  const option = (what: What, label: string, extra?: ReactNode) => (
    <Option
      group="what"
      label={label}
      isChosen={choice.what === what}
      onChoose={() => change({ what })}
      extra={extra}
    />
  );
  return (
    <fieldset className="border-b border-line py-4.5">
      <legend className="float-left mb-1 w-full font-[650]">Which videos</legend>
      <div className="clear-both">
        {choice.subscribe && option("none", "New videos only")}
        {option("all", `Everything there is, ${count(listing.count, "video")}`)}
        {option(
          "newest",
          "The newest",
          <input
            type="number"
            aria-label="How many of the newest"
            className="field w-24"
            min={1}
            max={listing.count}
            value={choice.newest || ""}
            onChange={(event) => change({ newest: Math.max(0, Math.floor(Number(event.target.value))) })}
          />,
        )}
        {option(
          "since",
          "Published since",
          <input
            type="date"
            aria-label="Published since this day"
            className="field w-auto"
            value={choice.since}
            onChange={(event) => change({ since: event.target.value })}
          />,
        )}
        {!choice.subscribe && option("chosen", "The ones I tick below")}
      </div>
    </fieldset>
  );
}

/** An empty answer can be a passing fault of the site, so it is never taken for an empty list. */
function NothingListed({ choice: { subscribe, what } }: { choice: Choice }) {
  const later =
    what === "none" || what === "newest"
      ? "What is there at the first check that finds any counts as already seen, and only later ones are downloaded."
      : "They are downloaded once a check finds them.";
  return (
    <p>
      <b>The site listed no videos yet.</b> {subscribe ? later : "Look it up again later, or subscribe."}
    </p>
  );
}

/** What the button's number leaves out, and why. */
function Outcome({ picked, subscribe }: { picked: PickCount; subscribe: boolean }) {
  const skipped = [
    picked.skipped && `${count(picked.skipped, "video")} skipped.`,
    picked.have && `You have ${picked.have.toLocaleString("en")} already.`,
    picked.queued && `${picked.queued.toLocaleString("en")} already in the queue.`,
    picked.removed &&
      `${count(picked.removed, "video")} you deleted or skipped before ${picked.removed === 1 ? "is" : "are"} left out.`,
  ].filter(Boolean);
  return (
    <p>
      {subscribe && !picked.new && "Nothing downloads today. New videos come as they are published. "}
      {skipped.join(" ")}
      {picked.is_limit &&
        " Some videos show their date or length only when they are opened, so it may be fewer."}
    </p>
  );
}

// ---- The videos ----

const SHOWN_AT_FIRST = 5;
const KNOWN_TEXT: Record<string, string> = {
  have: "You have this, so it is skipped",
  queued: "In the queue already",
  removed: "Deleted or skipped before",
};

/** Loads the rest of a long list one page at a time. The first page came with the lookup. */
function useEntries(lookup: Lookup, listing: Listing) {
  return useInfiniteQuery({
    queryKey: [...keys.preview, lookup.id, "entries"],
    queryFn: ({ pageParam }) => requestPage<ListingEntry[]>(`/lookup/${lookup.id}/entries?page=${pageParam}`),
    initialPageParam: 1,
    initialData: {
      pages: [
        { data: listing.entries, meta: { total: listing.count, page: 1, per_page: listing.entries.length } },
      ],
      pageParams: [1],
    },
    getNextPageParam: (last, pages) =>
      pages.reduce((sum, page) => sum + page.data.length, 0) < last.meta.total
        ? last.meta.page + 1
        : undefined,
    staleTime: Infinity,
    retry: false,
  });
}

function Entries({ lookup, listing, choice, change }: ChoiceProps & { lookup: Lookup; listing: Listing }) {
  const [isLong, setLong] = useState(false);
  const query = useEntries(lookup, listing);
  const isPicking = choice.what === "chosen";
  const all = query.data.pages.flatMap((page) => page.data);
  const entries = isLong || isPicking ? all : all.slice(0, SHOWN_AT_FIRST);
  const beyond = listing.count - entries.length;
  const toggle = (index: number) => {
    const ticked = new Set(choice.ticked);
    if (!ticked.delete(index)) ticked.add(index);
    change({ ticked });
  };
  const more = () => {
    if (!isLong && !isPicking) setLong(true);
    else query.fetchNextPage();
  };
  return (
    <section className="mt-8">
      <h2 className="mb-3">{isPicking ? "Tick the videos you want" : "Videos"}</h2>
      <ul>
        {entries.map((entry) => (
          <li key={entry.index} className="border-t border-line">
            {isPicking ? (
              <Pickable
                entry={entry}
                isTicked={choice.ticked.has(entry.index)}
                onToggle={() => toggle(entry.index)}
              />
            ) : (
              <Link
                to="/add"
                search={{ url: entry.url }}
                state={{ lookup: entry.url }}
                className="flex min-h-11 items-center justify-between gap-4 py-2 no-underline hover:underline"
              >
                <EntryText entry={entry} />
              </Link>
            )}
          </li>
        ))}
      </ul>
      <FormError error={query.error} />
      {beyond > 0 && (
        <div className="flex flex-wrap items-center gap-3 border-t border-line py-3">
          <button
            type="button"
            className="btn btn-text -ml-2"
            disabled={query.isFetchingNextPage}
            onClick={more}
          >
            Show more
          </button>
          <span className="text-mute">{count(beyond, "more", "more")}</span>
        </div>
      )}
    </section>
  );
}

function EntryText({ entry }: { entry: ListingEntry }) {
  return (
    <>
      <span>
        <span className="font-semibold">{entry.title}</span>
        {entry.known && <span className="block text-[13px] text-mute">{KNOWN_TEXT[entry.known]}</span>}
      </span>
      {entry.duration_seconds > 0 && (
        <span className="shrink-0 text-mute">{clock(entry.duration_seconds)}</span>
      )}
    </>
  );
}

function Pickable({
  entry,
  isTicked,
  onToggle,
}: {
  entry: ListingEntry;
  isTicked: boolean;
  onToggle: () => void;
}) {
  // One that was deleted can be ticked, and is then downloaded again.
  const isHere = entry.known === "have" || entry.known === "queued";
  return (
    <label className={`flex min-h-11 items-center gap-3 py-2 ${isHere ? "text-mute" : "cursor-pointer"}`}>
      <input type="checkbox" className="tick" checked={isTicked} disabled={isHere} onChange={onToggle} />
      <span className="flex flex-1 items-center justify-between gap-4">
        <EntryText entry={entry} />
      </span>
    </label>
  );
}
