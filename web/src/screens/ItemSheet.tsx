// One video, opened as a sheet over the page it was chosen from: where it is, why it is there, where
// it came from, and what can be done about it.
import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef, useState } from "react";
import type { Item } from "../api/gen/api";
import { useItem, useStatus } from "../api/queries";
import { bytes, dayName, published, timeOfDay } from "../lib/format";
import { siteName } from "../lib/link";
import { explainItem, JobActions, useDelete, useJobChange } from "../ui/jobs";
import { Detail, Icon, LoadError, Loading, Tape, Thumb } from "../ui/parts";
import { ProgressLine, percentOf } from "../ui/video";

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
  const isGone = item.state === "missing" || item.state === "deleted" || item.state === "ignored";
  return (
    <>
      <Thumb
        src={media.thumbnail}
        seconds={media.duration_seconds}
        percent={job ? percentOf(item) : undefined}
        isGrey={isGone || job?.state === "needs_user"}
      />
      <div>
        <h2 className="text-[26px] leading-[1.1]">{media.title}</h2>
        <p className="mt-2 flex flex-wrap gap-x-3.5 text-mute">
          {media.channel && <b className="text-ink">{media.channel}</b>}
          {media.published_at && <span>{published(media.published_at)}</span>}
        </p>
      </div>
      {item.state === "have" && !job && (
        <div>
          <Link to="/watch/$id" params={{ id: String(item.id) }} className="btn btn-go">
            Watch
          </Link>
        </div>
      )}
      {job && <JobState item={item} isPaused={status?.paused ?? false} />}
      {isGone && <Gone item={item} />}
      {item.state === "have" && !job && <Delete item={item} />}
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
  if (job?.error_class) {
    const { label, text } = explainItem(item);
    return (
      <div className="grid gap-3">
        <p>
          <span className="problem problem-mark">{label}</span> {text}
        </p>
        <JobActions item={item} />
        <Detail text={job.detail} />
      </div>
    );
  }
  return (
    <div className="grid gap-3">
      {job?.progress ? <ProgressLine item={item} isPaused={isPaused} /> : <b>In the queue</b>}
      {job?.held && <p>{job.held} It goes on by itself once that is settled.</p>}
      <div>
        <button
          type="button"
          className="btn"
          disabled={cancel.isPending}
          onClick={() => cancel.mutate("cancel")}
        >
          {job?.state === "running" ? "Stop the download" : "Take it out of the queue"}
        </button>
      </div>
    </div>
  );
}

/** Deletes the video, after asking in place. */
function Delete({ item }: { item: Item }) {
  const [isAsking, setAsking] = useState(false);
  const remove = useDelete(item);
  const first = useRef<HTMLButtonElement>(null);
  const safe = useRef<HTMLButtonElement>(null);
  const ask = (asking: boolean) => {
    setAsking(asking);
    // The other buttons are there only after this change is on screen.
    setTimeout(() => (asking ? safe : first).current?.focus());
  };
  if (!isAsking) {
    return (
      <div>
        <button ref={first} type="button" className="btn btn-text -ml-2" onClick={() => ask(true)}>
          Delete the video
        </button>
      </div>
    );
  }
  const size = item.files.reduce((sum, file) => sum + file.size_bytes, 0);
  return (
    <div role="alert" className="grid gap-3 bg-panel p-4.5">
      <p>
        <b>Delete this video and its files, {bytes(size)}?</b> It cannot be undone. dlish does not fetch the
        video again unless you ask.
      </p>
      <p className="flex flex-wrap gap-2">
        <button type="button" className="btn" disabled={remove.isPending} onClick={() => remove.mutate()}>
          {remove.isPending ? "Deleting" : "Delete"}
        </button>
        <button ref={safe} type="button" className="btn btn-text" onClick={() => ask(false)}>
          Keep it
        </button>
      </p>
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
      <p>{GONE_TEXT[item.state]} dlish does not fetch it again unless you ask.</p>
      <div>
        <Link to="/add" search={{ url: item.media.url }} className="btn">
          Download again
        </Link>
      </div>
    </div>
  );
}
