// Add: what a link is, where it would go and why, then one button. Nothing is stored until then.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { ApiError, request } from "../api/client";
import type { AddRequest, Item, Lookup, Media, Rule } from "../api/gen/api";
import { keys, lookupOptions, useLibraries, useStatus } from "../api/queries";
import { ACTION_TEXT, type Action, explainLookup } from "../lib/failures";
import { bytes, published, timeOfDay } from "../lib/format";
import { siteOf } from "../lib/link";
import { placedBefore } from "../lib/rules";
import { FolderTree } from "../ui/FolderTree";
import { useYtdlpUpdate } from "../ui/jobs";
import { toast, toastError } from "../ui/messages";
import { PasteBox } from "../ui/PasteBox";
import { Detail, FormError, Loading, Tape, Thumb, Tick, useTitle } from "../ui/parts";
import { VideoLink } from "../ui/video";
import { AddShow } from "./AddShow";
import { ActionBar, LibraryChoice, QualityChoice, Reason, TwoColumns } from "./addParts";

export function Add({ url: initial, draft }: { url: string; draft: string }) {
  const [url, setUrl] = useState(initial);
  const lookup = useQuery(lookupOptions(url));
  useTitle("Add a link");
  return (
    <>
      <div className="bg-panel py-4">
        <div className="wrap">
          <PasteBox url={url || draft} onLookup={setUrl} />
        </div>
      </div>
      <div className="wrap">
        {!url ? (
          <h1 className="pt-10">
            {draft ? "Check the link, then choose Look it up" : "Paste a link to see what it is"}
          </h1>
        ) : lookup.isFetching ? (
          <Loading>
            <span className="text-[20px]">Looking at {siteOf(url)}. This can take a few seconds.</span>
          </Loading>
        ) : lookup.isError ? (
          <Refused url={url} error={lookup.error} retry={() => lookup.refetch()} />
        ) : lookup.data?.listing ? (
          <AddShow key={lookup.data.id} lookup={lookup.data} listing={lookup.data.listing} url={url} />
        ) : lookup.data?.media ? (
          <MediaPreview key={lookup.data.id} lookup={lookup.data} media={lookup.data.media} url={url} />
        ) : null}
      </div>
    </>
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

const canRecord = (media: Media) => media.live_status === "is_live" || media.live_status === "is_upcoming";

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
          {media.live_status === "is_live" && <b className="rec">Live now</b>}
          {media.live_status === "is_upcoming" && (
            <b>{media.starts_at ? `Starts ${timeOfDay(media.starts_at)}` : "Starts later"}</b>
          )}
          {media.channel && <b>{media.channel}</b>}
          {!canRecord(media) && media.published_at && (
            <span className="text-mute">{published(media.published_at)}</span>
          )}
          <span className="text-mute">{media.site}</span>
        </p>
        {canRecord(media) && lookup.recording && !isHere && (
          <p>Another recording is in progress. This one starts after it. The beginning may be missing.</p>
        )}
        {media.description && (
          <p className="mt-3 line-clamp-4 max-w-[60ch] whitespace-pre-line text-mute">{media.description}</p>
        )}
      </div>
      <div>
        {isHere ? (
          <AlreadyHere item={existing} lookup={lookup} />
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
      <LibraryChoice
        value={choice.libraryID}
        onChange={(libraryID) => change({ libraryID, always: false })}
      />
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
      ...(canRecord(media) && { record: true }),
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
    if (
      fresh.media?.video_id !== media.video_id ||
      fresh.media.extractor !== media.extractor ||
      canRecord(fresh.media) !== canRecord(media)
    )
      throw new Error("The stream has changed. Look up the link again.");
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
        media.live_status === "is_upcoming"
          ? "Recording scheduled."
          : choice.always
            ? "Added, and the new rule is saved."
            : "Added. It starts as soon as there is room.",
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
  const { data: status } = useStatus();
  const download = useDownload(props, url);
  const health = status?.libraries.find((candidate) => candidate.library_id === choice.libraryID);
  const { existing } = lookup;

  const size =
    canRecord(media) || choice.profileID || !media.size_bytes
      ? "Size not known yet"
      : `About ${bytes(media.size_bytes)}`;
  return (
    <>
      <div className="grid grid-cols-2 gap-4 border-b border-line py-4.5">
        {canRecord(media) ? (
          <p>From the beginning, up to 12 hours. You can stop and keep it sooner.</p>
        ) : (
          <QualityChoice
            libraryID={choice.libraryID}
            value={choice.profileID}
            onChange={(profileID) => change({ profileID })}
          />
        )}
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
      <ActionBar
        label={
          download.isPending
            ? "Adding"
            : canRecord(media)
              ? media.live_status === "is_live"
                ? "Record it"
                : "Schedule recording"
              : existing
                ? "Download again"
                : "Download"
        }
        isDisabled={download.isPending}
        onPress={() => download.mutate()}
      />
    </>
  );
}

/** Asks for a video that dlish has or is about to have. */
function AskAgain({
  wanted,
  label,
  done,
  children,
}: {
  wanted: AddRequest;
  label: string;
  /** What to say afterwards. */
  done: (item: Item) => string;
  children: ReactNode;
}) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const ask = useMutation({
    mutationFn: () => request<Item>("POST", "/items", wanted),
    onSuccess: (item) => {
      toast(done(item));
      navigate({ to: "/" });
    },
    onError: toastError,
    onSettled: () => {
      client.invalidateQueries({ queryKey: keys.home });
      client.removeQueries({ queryKey: keys.lookup, type: "inactive" });
    },
  });
  return (
    <>
      <p className="mb-4">{children}</p>
      <ActionBar label={label} isDisabled={ask.isPending} onPress={() => ask.mutate()} />
    </>
  );
}

function AlreadyHere({ item, lookup }: { item: Item; lookup: Lookup }) {
  if (item.job?.behind && item.job.state !== "running") {
    return (
      <div>
        <h2>This is in the queue, but not next</h2>
        <p className="mt-2 mb-4 flex flex-wrap items-center gap-2">
          It will go to <Tape id={item.library_id} />
        </p>
        <AskAgain
          wanted={{ lookup_id: lookup.id }}
          label="Download it next"
          done={() => "Moved to the front of the queue."}
        >
          It came with a whole channel or playlist, and waits behind newer links.
        </AskAgain>
      </div>
    );
  }
  if (item.is_doomed) {
    return (
      <div>
        <h2 className="mb-2">You have this, but it is about to be deleted</h2>
        <AskAgain
          wanted={{ lookup_id: lookup.id, again: true }}
          label="Keep it"
          done={(now) =>
            now.state === "have" ? "It stays." : "It was just deleted, so dlish downloads it again."
          }
        >
          Someone chose it with others, and its turn has not come yet.
        </AskAgain>
      </div>
    );
  }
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
