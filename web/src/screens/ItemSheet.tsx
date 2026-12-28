// One video, opened as a sheet over the page it was chosen from: where it is, why it is there, where
// it came from, and what can be done about it.
import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef, useState } from "react";
import type { DeletePreview, File, Item } from "../api/gen/api";
import { useDeletePreview, useItem, useStatus } from "../api/queries";
import { bytes, count, dayName, published, timeOfDay } from "../lib/format";
import { siteName } from "../lib/link";
import { explainItem, JobActions, useDelete, useJobChange, useTakeOff } from "../ui/jobs";
import { Detail, Icon, LoadError, Loading, Tape, Thumb } from "../ui/parts";
import {
  DownloadAgain,
  EarlierCopy,
  hasEarlierCopy,
  isGettingSubtitles,
  ProgressLine,
  percentOf,
} from "../ui/video";
import { GetSubtitles } from "./Subtitles";

export function ItemSheet({ id }: { id: number }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const navigate = useNavigate();
  const item = useItem(id);
  useEffect(() => {
    if (!dialog.current?.open) dialog.current?.showModal();
  }, []);
  const close = () =>
    navigate({ to: ".", search: (old) => ({ ...old, item: undefined }), resetScroll: false });

  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: Escape closes a dialog already, and so does the button.
    <dialog
      ref={dialog}
      className="sheet"
      aria-label={item.data?.media.title ?? "Video"}
      onClose={close}
      onClick={(event) => event.target === dialog.current && dialog.current.close()}
    >
      <div className="grid gap-4.5 p-4 pb-10 md:p-6">
        <button
          type="button"
          className="btn btn-text -mt-1 -mb-2 justify-self-end"
          onClick={() => dialog.current?.close()}
        >
          <Icon name="close" /> Close
        </button>
        {item.isPending ? (
          <Loading />
        ) : item.isError ? (
          <LoadError error={item.error} retry={item.refetch} />
        ) : (
          <Facts item={item.data} />
        )}
      </div>
    </dialog>
  );
}

function Facts({ item }: { item: Item }) {
  const { media, job, files } = item;
  const { data: status } = useStatus();
  const earlier = hasEarlierCopy(item);
  const isFiled = item.state === "have" && (!job || isGettingSubtitles(item));
  const isGone = item.state === "missing" || item.state === "deleted" || item.state === "ignored";
  return (
    <>
      <Thumb
        src={media.thumbnail}
        seconds={media.duration_seconds}
        percent={job ? percentOf(item) : undefined}
        isGrey={earlier || isGone || job?.state === "needs_user"}
      />
      <div>
        <h2 className="text-[26px] leading-[1.1]">{media.title}</h2>
        {media.late && <p className="problem">Recording started late. The beginning may be missing.</p>}
        {media.partial && !media.late && <p className="problem">Part of the stream is missing.</p>}
        <p className="mt-2 flex flex-wrap gap-x-3.5 text-mute">
          {media.channel && <b className="text-ink">{media.channel}</b>}
          {media.published_at && <span>{published(media.published_at)}</span>}
        </p>
      </div>
      {isFiled && (
        <div>
          <Link to="/watch/$id" params={{ id: String(item.id) }} className="btn btn-go">
            Watch
          </Link>
        </div>
      )}
      {job && <JobState item={item} isPaused={status?.paused ?? false} />}
      {isGone && <Gone item={item} />}
      {earlier && <EarlierCopy item={item} inSheet />}
      {isFiled && !job && (
        <div>
          <GetSubtitles of={{ item }} />
        </div>
      )}
      {(isFiled || earlier) && <Delete item={item} />}
      <dl className="grid gap-x-5 gap-y-4 border-t border-line pt-4.5 md:grid-cols-[110px_1fr]">
        <Fact name="Library">
          <Tape id={item.library_id} />
          <p className="mt-1.5 text-mute">
            {item.route_reason.replace(/^Fits: (.)/, (_, first: string) => first.toUpperCase())}
          </p>
        </Fact>
        {files.length > 0 && (
          <Fact name={files.length === 1 ? "File" : "Files"}>
            <ul className="grid gap-2">
              {files.map((file) => (
                <li key={file.path}>
                  <code>{file.path}</code>{" "}
                  <span className="text-[13px] whitespace-nowrap text-mute">{bytes(file.size_bytes)}</span>
                </li>
              ))}
            </ul>
          </Fact>
        )}
        <Fact name="Source">
          <a href={media.url} target="_blank" rel="noreferrer">
            Watch on {siteName(media.site)}
          </a>
        </Fact>
        <Fact name="Added">
          {dayName(item.added_at)}, {timeOfDay(item.added_at, new Date(item.added_at))}
        </Fact>
        {media.description && (
          <Fact name="Description">
            <p className="line-clamp-6 whitespace-pre-line">{media.description}</p>
          </Fact>
        )}
      </dl>
    </>
  );
}

function Fact({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div className="contents">
      <dt className="-mb-3 font-[650] md:mb-0">{name}</dt>
      <dd>{children}</dd>
    </div>
  );
}

function JobState({ item, isPaused }: { item: Item; isPaused: boolean }) {
  const cancel = useJobChange(item);
  const { job } = item;
  const recording = job?.kind === "recording" && job.state === "running";
  if (job?.error_class && !recording) {
    const { label, text } = explainItem(item);
    return (
      <div className="grid gap-3">
        <p>
          <span className="problem problem-mark">{label}</span> {text}
        </p>
        {job.held && <p>{job.held}</p>}
        <JobActions item={item} />
        <Detail text={job.detail} />
      </div>
    );
  }
  return (
    <div className="grid gap-3">
      {job?.progress ? (
        <ProgressLine item={item} isPaused={isPaused} />
      ) : (
        <b>{isGettingSubtitles(item) ? "In the queue for subtitles" : "In the queue"}</b>
      )}
      {job?.held && <p>{job.held} It goes on by itself once that is settled.</p>}
      {job?.recorded_bytes ? (
        <JobActions item={item} />
      ) : (
        <div>
          <button
            type="button"
            className="btn"
            disabled={cancel.isPending || (recording && !!job.progress && job.progress.stage !== "recording")}
            onClick={() => cancel.mutate(recording && job.progress?.downloaded_bytes ? "stop" : "cancel")}
          >
            {recording
              ? job.progress?.downloaded_bytes
                ? "Stop and keep"
                : "Cancel"
              : job?.state === "running"
                ? isGettingSubtitles(item)
                  ? "Stop"
                  : "Stop the download"
                : "Take it out of the queue"}
          </button>
        </div>
      )}
    </div>
  );
}

/** Deletes the video, after asking in place. */
function Delete({ item }: { item: Item }) {
  const [isAsking, setAsking] = useState(false);
  const opener = useRef<HTMLButtonElement>(null);
  const close = () => {
    setAsking(false);
    // The button is back only after this change is on screen.
    setTimeout(() => opener.current?.focus());
  };
  if (isAsking) return <Question item={item} close={close} />;
  return (
    <div>
      <button ref={opener} type="button" className="btn btn-text -ml-2" onClick={() => setAsking(true)}>
        Delete the video
      </button>
    </div>
  );
}

/** Says what would go and what would stay, and deletes after a yes. */
function Question({ item, close }: { item: Item; close: () => void }) {
  const remove = useDelete(item);
  const takeOff = useTakeOff(item);
  const preview = useDeletePreview(item.id);
  const safe = useRef<HTMLButtonElement>(null);
  const isKnown = !preview.isPending;
  useEffect(() => {
    if (isKnown) safe.current?.focus();
  }, [isKnown]);
  if (preview.isPending) return <Loading />;
  const shown = preview.data ?? NOTHING;
  const { goes, stays, missing } = shown;
  const isPossible = preview.isSuccess && (goes.length > 0 || stays.length + missing.length === 0);
  const canTakeOff = item.state === "have";
  const isGone = !isPossible && missing.length > 0 && stays.length === 0;
  return (
    <div role="alert" className="grid gap-3 bg-panel p-4.5">
      {preview.isError ? (
        <p>{preview.error.message}</p>
      ) : isPossible ? (
        <Fates preview={shown} />
      ) : isGone ? (
        <FilesGone canTakeOff={canTakeOff} />
      ) : (
        <NothingGoes preview={shown} canTakeOff={canTakeOff} />
      )}
      <p className="flex flex-wrap gap-2">
        {isPossible && (
          <button type="button" className="btn" disabled={remove.isPending} onClick={() => remove.mutate()}>
            {remove.isPending ? "Deleting" : "Delete"}
          </button>
        )}
        {isGone && canTakeOff && (
          <button type="button" className="btn" disabled={takeOff.isPending} onClick={() => takeOff.mutate()}>
            Take it off the list
          </button>
        )}
        <button ref={safe} type="button" className="btn btn-text" onClick={close}>
          {isPossible ? "Keep it" : "Go back"}
        </button>
      </p>
    </div>
  );
}

function Fates({ preview: { goes, stays, missing, is_unsure: isUnsure } }: { preview: DeletePreview }) {
  return (
    <>
      <p>
        <b>
          {goes.length
            ? `Delete this video and ${count(goes.length, "file")}, ${bytes(total(goes))}?`
            : "Delete this video from dlish? No file goes."}
        </b>{" "}
        It cannot be undone. dlish does not fetch the video again unless you ask.
      </p>
      <FileList title="These go:" files={goes} />
      {isUnsure && (
        <p>
          This video is from before dlish noted which files it wrote itself. If one of these is your own, move
          it away first.
        </p>
      )}
      <FileList title={STAYS} files={stays} />
      <FileList title={MISSING} files={missing} />
    </>
  );
}

function FilesGone({ canTakeOff }: { canTakeOff: boolean }) {
  return (
    <>
      <p>
        <b>None of this video’s files are where dlish put them.</b> Someone may have moved or deleted them, or
        another disk is in place of the right one.
      </p>
      {canTakeOff && (
        <p>
          If they are only elsewhere, put them back and the video plays again. If they are gone for good, take
          the video off the list. It leaves Watch, no file is touched, and you can download it again.
        </p>
      )}
    </>
  );
}

function NothingGoes({
  preview: { stays, missing },
  canTakeOff,
}: {
  preview: DeletePreview;
  canTakeOff: boolean;
}) {
  return (
    <>
      <p>
        <b>dlish cannot delete this video.</b> It deletes only files that it wrote and that are unchanged
        since, and none of these are. That can also happen when a disk or a backup shows other times than
        before.
      </p>
      {canTakeOff && (
        <p>To be rid of it, delete the files yourself, then come back here to take the video off the list.</p>
      )}
      <FileList title={STAYS} files={stays} />
      <FileList title={MISSING} files={missing} />
    </>
  );
}

const STAYS = "These stay, because dlish did not write them or someone has changed them:";
const MISSING = "These are not where dlish put them:";

const NOTHING: DeletePreview = { goes: [], stays: [], missing: [], is_unsure: false };

const total = (files: File[]) => files.reduce((sum, file) => sum + file.size_bytes, 0);

/** Names files without their folders, which the sheet has further down. */
function FileList({ title, files }: { title: string; files: File[] }) {
  if (!files.length) return null;
  return (
    <div>
      <p>{title}</p>
      <ul className="mt-1 grid gap-1 text-[13px]">
        {files.map((file) => (
          <li key={file.path}>
            <code>{file.path.split("/").pop()}</code>
          </li>
        ))}
      </ul>
    </div>
  );
}

const GONE_TEXT: Record<string, string> = {
  missing: "The file is no longer where dlish put it. It may have been moved or deleted by hand.",
  deleted: "This was deleted.",
  ignored: "This was skipped, so there is no file.",
};

function Gone({ item }: { item: Item }) {
  return (
    <div className="grid gap-3">
      {item.state === "deleted" && item.files.length > 0 && (
        <p>
          <span className="problem problem-mark">Its files could not all be deleted yet.</span> dlish tries
          again by itself until they are gone. Its log says what is in the way.
        </p>
      )}
      <p>{GONE_TEXT[item.state]} dlish does not fetch it again unless you ask.</p>
      <div>
        <DownloadAgain item={item} className="btn" />
      </div>
    </div>
  );
}
