// Add: what a link is, where it would go and why, then one button. Nothing is stored until then.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { ApiError, request } from "../api/client";
import type { AddRequest, Item, Listing, Lookup, Media, Rule } from "../api/gen/api";
import { keys, lookupOptions, useLibraries, useProfiles, useRules, useStatus } from "../api/queries";
import { ACTION_TEXT, type Action, explainLookup } from "../lib/failures";
import { bytes, clock, count, published } from "../lib/format";
import { siteOf } from "../lib/link";
import { placedBefore } from "../lib/rules";
import { FolderTree } from "../ui/FolderTree";
import { useYtdlpUpdate } from "../ui/jobs";
import { toast, toastError } from "../ui/messages";
import { PasteBox } from "../ui/PasteBox";
import { Detail, Field, FormError, Loading, Tape, Thumb, Tick, useTitle } from "../ui/parts";
import { VideoLink } from "../ui/video";

export function Add({ url }: { url: string }) {
  const lookup = useQuery(lookupOptions(url));
  useTitle("Add a link");
  return (
    <>
      <div className="bg-panel py-4">
        <div className="wrap">
          <PasteBox url={url} />
        </div>
      </div>
      <div className="wrap">
        {!url ? (
          <h1 className="pt-10">Paste a link to see what it is</h1>
        ) : lookup.isFetching ? (
          <Loading>
            <span className="text-[20px]">Looking at {siteOf(url)}. This can take a few seconds.</span>
          </Loading>
        ) : lookup.isError ? (
          <Refused url={url} error={lookup.error} retry={() => lookup.refetch()} />
        ) : lookup.data?.listing ? (
          <ListingPreview lookup={lookup.data} listing={lookup.data.listing} />
        ) : lookup.data?.media ? (
          <MediaPreview key={lookup.data.id} lookup={lookup.data} media={lookup.data.media} url={url} />
        ) : null}
      </div>
    </>
  );
}

const TwoColumns = ({ children }: { children: ReactNode }) => (
  <div className="grid items-start gap-6.5 md:mt-8 md:grid-cols-2 md:gap-12">{children}</div>
);

// ---- Where it goes ----

function Reason({ lookup }: { lookup: Lookup }) {
  const { data: rules = [] } = useRules();
  const { decision } = lookup;
  const number = rules.findIndex((rule) => rule.id === decision.rule_id) + 1;
  const why = decision.text.replace(/^Fits: /, "");
  const tested = lookup.media?.url ?? lookup.listing?.url;
  return (
    <p className="my-4 max-w-[60ch]">
      {number ? `Rule ${number} matched: ${why} ` : `${why} `}
      <Link to="/libraries" search={{ test: tested }}>
        See the rules
      </Link>
    </p>
  );
}

// ---- One video ----

/** Asks where a video would go in another library. The rules' own answer is already known. */
function usePreview(lookup: Lookup, libraryID: number) {
  const isOwnChoice = libraryID !== lookup.decision.library_id;
  const preview = useQuery({
    queryKey: [...keys.preview, lookup.id, libraryID],
    queryFn: () => request<Lookup>("POST", `/lookup/${lookup.id}/preview`, { library_id: libraryID }),
    enabled: isOwnChoice,
    staleTime: Infinity,
    retry: false,
  });
  return { isOwnChoice, shown: isOwnChoice ? preview.data : lookup, error: preview.error };
}

interface Choice {
  libraryID: number;
  profileID: number;
  /** Also make a rule that sends this channel here. */
  always: boolean;
}

function MediaPreview({ lookup, media, url }: { lookup: Lookup; media: Media; url: string }) {
  const [choice, setChoice] = useState<Choice>({
    libraryID: lookup.decision.library_id,
    profileID: 0,
    always: false,
  });
  const change = (part: Partial<Choice>) => setChoice((old) => ({ ...old, ...part }));
  const { existing } = lookup;
  const isHere = existing && (existing.state === "have" || existing.job);
  return (
    <TwoColumns>
      <div>
        <Thumb src={media.thumbnail} seconds={media.duration_seconds} className="-mx-4 md:mx-0" />
        <h1 className="mt-4">{media.title}</h1>
        <p className="mt-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1">
          {media.kind === "live" && <b className="rec">Live now</b>}
          {media.channel && <b>{media.channel}</b>}
          {media.published_at && <span className="text-mute">{published(media.published_at)}</span>}
          <span className="text-mute">{media.site}</span>
        </p>
        {media.description && (
          <p className="mt-3 line-clamp-4 max-w-[60ch] whitespace-pre-line text-mute">{media.description}</p>
        )}
      </div>
      <div>
        {isHere ? (
          <AlreadyHere item={existing} />
        ) : (
          <>
            <GoesTo lookup={lookup} media={media} choice={choice} change={change} />
            <DownloadBar lookup={lookup} media={media} choice={choice} change={change} url={url} />
          </>
        )}
      </div>
    </TwoColumns>
  );
}

interface ChoiceProps {
  lookup: Lookup;
  media: Media;
  choice: Choice;
  change: (part: Partial<Choice>) => void;
}

function GoesTo({ lookup, media, choice, change }: ChoiceProps) {
  const { data: libraries = [] } = useLibraries();
  const { isOwnChoice, shown, error } = usePreview(lookup, choice.libraryID);
  const nameOf = (id: number) => libraries.find((library) => library.id === id)?.name ?? "";
  return (
    <div className="border-b border-line pb-5">
      <div aria-live="polite">
        <div className="flex flex-wrap items-center gap-4">
          <h2 className="text-[26px]">Goes to</h2>
          <Tape id={choice.libraryID} big stick />
        </div>
        {isOwnChoice ? (
          <p className="my-4 max-w-[60ch]">
            <b>Your choice, for this video only.</b> The rules said {nameOf(lookup.decision.library_id)}.
          </p>
        ) : (
          <Reason lookup={lookup} />
        )}
        {shown?.destination ? <FolderTree destination={shown.destination} /> : !error && <Loading />}
        <FormError error={error} />
      </div>
      {isOwnChoice && media.channel && (
        <div className="mt-2.5">
          <Tick
            checked={choice.always}
            onChange={(always) => change({ always })}
            label={`Always send ${media.channel} to ${nameOf(choice.libraryID)} (adds a rule)`}
          />
        </div>
      )}
      <fieldset className="mt-4.5">
        <legend className="mb-2 font-[650]">Change the library</legend>
        <div className="flex flex-wrap gap-x-4.5 gap-y-1">
          {libraries.map((library) => (
            <label key={library.id} className="inline-flex min-h-11 cursor-pointer items-center gap-2.5">
              <input
                type="radio"
                name="library"
                className="tick"
                checked={library.id === choice.libraryID}
                onChange={() => change({ libraryID: library.id, always: false })}
              />
              {library.name}
            </label>
          ))}
        </div>
      </fieldset>
    </div>
  );
}

/** Adds a rule for the channel, placed before the rule that sent this video elsewhere. */
async function addChannelRule(lookup: Lookup, media: Media, libraryID: number) {
  const rule = await request<Rule>("POST", "/rules", {
    library_id: libraryID,
    match: { channels: [{ id: media.channel_id, name: media.channel }] },
  });
  const rules = await request<Rule[]>("GET", "/rules");
  await request("PUT", "/rules/order", { ids: placedBefore(rules, rule.id, lookup.decision.rule_id) });
}

/** Queues the video. A lookup the server has forgotten is made again, unless its answer changed. */
function useDownload({ lookup, media, choice }: ChoiceProps, url: string) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const add = async () => {
    const isOwnChoice = choice.libraryID !== lookup.decision.library_id;
    const wanted: AddRequest = {
      lookup_id: lookup.id,
      ...(isOwnChoice && { library_id: choice.libraryID }),
      ...(choice.profileID && { profile_id: choice.profileID }),
      ...(lookup.existing && { again: true }),
    };
    try {
      return await request<Item>("POST", "/items", wanted);
    } catch (error) {
      if (!(error instanceof ApiError && error.code === "NOT_FOUND")) throw error;
    }
    const fresh = await client.fetchQuery({ ...lookupOptions(url), staleTime: 0 });
    if (fresh.decision.library_id !== lookup.decision.library_id) {
      throw new Error("The rules have changed since you looked. Check where it goes, then download.");
    }
    return request<Item>("POST", "/items", { ...wanted, lookup_id: fresh.id });
  };
  return useMutation({
    mutationFn: async () => {
      const item = await add();
      if (choice.always)
        await addChannelRule(lookup, media, choice.libraryID).catch((error: Error) => {
          // The download itself is safe, so say only what is missing.
          throw new Error(`It is downloading, but the rule was not added. ${error.message}`);
        });
      return item;
    },
    onSuccess: () => {
      toast(
        choice.always ? "Added, and the new rule is saved." : "Added. It starts as soon as there is room.",
      );
      navigate({ to: "/" });
    },
    onError: toastError,
    onSettled: () => {
      client.invalidateQueries({ queryKey: keys.home });
      client.invalidateQueries({ queryKey: keys.rules });
      client.removeQueries({ queryKey: keys.lookup, type: "inactive" });
    },
  });
}

const BEFORE_TEXT: Record<string, string> = {
  missing: "You had this, but its file is gone.",
  deleted: "You deleted this before.",
  ignored: "You skipped this before.",
};

function DownloadBar(props: ChoiceProps & { url: string }) {
  const { lookup, media, choice, change, url } = props;
  const { data: profiles = [] } = useProfiles();
  const { data: libraries = [] } = useLibraries();
  const { data: status } = useStatus();
  const download = useDownload(props, url);
  const button = useRef<HTMLButtonElement>(null);
  const library = libraries.find((candidate) => candidate.id === choice.libraryID);
  const usual = profiles.find((profile) => profile.id === library?.profile_id);
  const health = status?.libraries.find((candidate) => candidate.library_id === choice.libraryID);
  const { existing } = lookup;

  // Enter accepts the preview, for someone who has just pasted and looked.
  useEffect(() => button.current?.focus({ preventScroll: true }), []);

  const size =
    choice.profileID || !media.size_bytes ? "Size not known yet" : `About ${bytes(media.size_bytes)}`;
  return (
    <>
      <div className="grid grid-cols-2 gap-4 border-b border-line py-4.5">
        <Field label="Quality">
          {(ids) => (
            <select
              {...ids}
              className="field"
              value={choice.profileID}
              onChange={(event) => change({ profileID: Number(event.target.value) })}
            >
              <option value={0}>
                {usual ? `${usual.name} (from ${library?.name})` : "The library’s own"}
              </option>
              {profiles
                .filter((profile) => profile.id !== usual?.id)
                .map((profile) => (
                  <option key={profile.id} value={profile.id}>
                    {profile.name}
                  </option>
                ))}
            </select>
          )}
        </Field>
        <div>
          <span className="mb-1.5 block font-[650]">Size</span>
          <p className="flex min-h-11 items-center">
            {size}
            {health && `, ${bytes(health.free_bytes)} free`}
          </p>
        </div>
      </div>
      {health?.problem && <p className="problem problem-mark pt-4.5">{health.problem}</p>}
      {existing && (
        <p className="pt-4.5">
          <b>{BEFORE_TEXT[existing.state] ?? "You have had this before."}</b> dlish fetches it again only if
          you ask.
        </p>
      )}
      <div className="sticky bottom-[calc(60px+env(safe-area-inset-bottom))] z-[4] -mx-4 flex flex-wrap items-center gap-3 border-t border-line bg-bg px-4 py-3 md:static md:mx-0 md:border-0 md:px-0 md:pt-5">
        <button
          ref={button}
          type="button"
          className="btn btn-go min-h-13 flex-auto text-[17px] md:flex-none md:px-6.5"
          disabled={download.isPending}
          onClick={() => download.mutate()}
        >
          {download.isPending ? "Adding" : existing ? "Download again" : "Download"}
        </button>
        <Link to="/" className="btn btn-text">
          Cancel
        </Link>
      </div>
    </>
  );
}

function AlreadyHere({ item }: { item: Item }) {
  return (
    <div>
      <h2>{item.state === "have" ? "You already have this" : "This is already in the queue"}</h2>
      <p className="mt-2 mb-4 flex flex-wrap items-center gap-2">
        {item.state === "have" ? "It is filed in" : "It will go to"} <Tape id={item.library_id} />
      </p>
      <VideoLink item={item} className="btn">
        Show it
      </VideoLink>
    </div>
  );
}

// ---- A playlist or channel ----

const SHOWN_AT_FIRST = 5;

function ListingPreview({ lookup, listing }: { lookup: Lookup; listing: Listing }) {
  const [isLong, setLong] = useState(false);
  const { data: libraries = [] } = useLibraries();
  const word = listing.source === "channel" ? "channel" : "playlist";
  const path = libraries.find((library) => library.id === lookup.decision.library_id)?.path;
  const entries = isLong ? listing.entries : listing.entries.slice(0, SHOWN_AT_FIRST);
  const beyond = listing.count - listing.entries.length;
  return (
    <>
      <TwoColumns>
        <div>
          <Thumb src={listing.thumbnail} className="-mx-4 md:mx-0" />
          <h1 className="mt-4">{listing.title}</h1>
          <p className="mt-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1">
            {listing.channel && listing.channel !== listing.title && <b>{listing.channel}</b>}
            <span className="text-mute">{word === "channel" ? "Channel" : "Playlist"}</span>
            <span className="text-mute">{count(listing.count, "video")}</span>
            <span className="text-mute">{listing.site}</span>
          </p>
        </div>
        <div>
          <div className="flex flex-wrap items-center gap-4">
            <h2 className="text-[26px]">Would go to</h2>
            <Tape id={lookup.decision.library_id} big stick />
          </div>
          <Reason lookup={lookup} />
          {path && (
            <p className="text-mute">
              The whole {word} would stay together under <code className="text-ink">{path}</code>
            </p>
          )}
          <div className="mt-6 border-2 border-ink p-4 md:p-5">
            <h2>dlish cannot download a whole {word} yet</h2>
            <p className="mt-2">
              Downloading lists, and following them for new videos, is coming next. Until then, open one video
              below and download that.
            </p>
          </div>
        </div>
      </TwoColumns>
      <section className="mt-8">
        <h2 className="mb-3">Videos</h2>
        <ul>
          {entries.map((entry, index) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: a list may hold a video twice, and it never changes.
            <li key={`${entry.url}#${index}`} className="border-t border-line">
              <Link
                to="/add"
                search={{ url: entry.url }}
                className="flex min-h-11 items-center justify-between gap-4 py-2 no-underline hover:underline"
              >
                <span className="font-semibold">{entry.title}</span>
                {entry.duration_seconds > 0 && (
                  <span className="text-mute">{clock(entry.duration_seconds)}</span>
                )}
              </Link>
            </li>
          ))}
        </ul>
        <div className="border-t border-line py-3">
          {!isLong && listing.entries.length > SHOWN_AT_FIRST ? (
            <button type="button" className="btn btn-text -ml-2" onClick={() => setLong(true)}>
              Show {listing.entries.length - SHOWN_AT_FIRST} more
            </button>
          ) : (
            beyond > 0 && <p className="text-mute">And {count(beyond, "more", "more")}.</p>
          )}
        </div>
      </section>
    </>
  );
}

// ---- When the lookup fails ----

function Refused({ url, error, retry }: { url: string; error: Error; retry: () => void }) {
  const site = siteOf(url);
  const failure = error instanceof ApiError && error.code === "LOOKUP_FAILED" ? error : undefined;
  const update = useYtdlpUpdate(async () => retry());
  // A failure that is not about the link, such as no answer from dlish, speaks for itself.
  const { label, text, actions } = failure
    ? explainLookup(failure.errorClass, { site, error: failure.message })
    : { label: "The link could not be looked up", text: error.message, actions: ["retry"] as Action[] };

  const show = (action: Action, index: number) => {
    const look = `btn ${index ? "btn-text" : "btn-go"}`;
    switch (action) {
      case "cookies":
        return (
          <Link key={action} to="/cookies" search={{ site, url }} className={look}>
            {ACTION_TEXT.cookies}
          </Link>
        );
      case "network":
        return (
          <Link key={action} to="/settings" hash="networks" className={look}>
            {ACTION_TEXT.network}
          </Link>
        );
      case "another":
        return (
          <Link key={action} to="/" className={look}>
            {ACTION_TEXT.another}
          </Link>
        );
      case "update":
        return (
          <button
            key={action}
            type="button"
            className={look}
            disabled={update.isPending}
            onClick={() => update.mutate()}
          >
            {update.isPending ? "Updating yt-dlp" : ACTION_TEXT.update}
          </button>
        );
      default:
        return (
          <button key={action} type="button" className={look} onClick={retry}>
            {ACTION_TEXT.retry}
          </button>
        );
    }
  };
  return (
    <div className="grid max-w-[68ch] gap-4 pt-10">
      <h1>{label}</h1>
      <p>{text}</p>
      {failure?.errorClass === "unsupported" && <UnsupportedCauses site={site} url={url} />}
      <div className="flex flex-wrap gap-2">{actions.map(show)}</div>
      <Detail text={failure?.detail} />
    </div>
  );
}

function UnsupportedCauses({ site, url }: { site: string; url: string }) {
  return (
    <ol className="steps">
      <li>The link goes to a page about the video. Open the video itself and copy that link.</li>
      <li>
        The page needs a sign-in.{" "}
        <Link to="/cookies" search={{ site, url }}>
          Add cookies for this site
        </Link>
        .
      </li>
      <li>yt-dlp has no support for this site.</li>
    </ol>
  );
}
