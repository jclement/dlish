// One video in a list: its picture, title, channel and library.
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import type { Item } from "../api/gen/api";
import { bytes, recordingProgress, timeLeft } from "../lib/format";
import { Tape, Thumb } from "./parts";

/** Opens a video's sheet over whatever page this is on. */
export function VideoLink({
  item,
  className = "",
  children,
}: {
  item: Item;
  className?: string;
  children: ReactNode;
}) {
  return (
    <Link
      to="."
      search={(old) => ({ ...old, item: item.id })}
      resetScroll={false}
      className={`no-underline hover:underline ${className}`}
    >
      {children}
    </Link>
  );
}

/** The channel, and the library on tape. */
export function Whereabouts({ item }: { item: Item }) {
  return (
    <p className="mt-1.5 flex flex-wrap items-center gap-x-3.5 gap-y-1">
      {item.media.channel && <span className="text-[13px] text-mute">{item.media.channel}</span>}
      <Tape id={item.library_id} />
    </p>
  );
}

/** A picture above its title. */
export function VideoCard({ item, isBig = false }: { item: Item; isBig?: boolean }) {
  return (
    <>
      <VideoLink item={item} className="block">
        <Thumb
          src={item.media.thumbnail}
          seconds={item.media.duration_seconds}
          className={isBig ? "-mx-4 md:mx-0" : ""}
        />
        <h3 className={isBig ? "mt-3 text-[22px] leading-[1.15] font-stretch-[92%]" : "mt-2"}>
          {item.media.title}
        </h3>
      </VideoLink>
      <Whereabouts item={item} />
    </>
  );
}

/** A small picture beside its title, with anything else below. */
export function VideoRow({
  item,
  isGrey,
  percent,
  children,
}: {
  item: Item;
  isGrey?: boolean;
  percent?: number;
  children?: ReactNode;
}) {
  return (
    <div className="grid grid-cols-[120px_1fr] gap-3 md:grid-cols-[144px_1fr] md:gap-3.5">
      <Thumb
        src={item.media.thumbnail}
        seconds={percent === undefined ? item.media.duration_seconds : undefined}
        percent={percent}
        isGrey={isGrey}
        className="self-start"
      />
      <div>
        <h3>
          <VideoLink item={item}>{item.media.title}</VideoLink>
        </h3>
        {children}
        <Whereabouts item={item} />
      </div>
    </div>
  );
}

/** A cancelled replacement can leave files on record without a playable video. */
export const hasEarlierCopy = ({ state, job, files }: Item) => state === "wanted" && !job && files.length > 0;

export function DownloadAgain({ item, className }: { item: Item; className?: string }) {
  return (
    <Link to="/add" search={{ url: item.media.url }} state={{ lookup: item.media.url }} className={className}>
      Download again
    </Link>
  );
}

export function EarlierCopy({ item, inSheet = false }: { item: Item; inSheet?: boolean }) {
  return (
    <div>
      <p className="problem">The download was cancelled. An earlier copy may still be on disk.</p>
      <DownloadAgain item={item} className={inSheet ? "btn mt-3" : undefined} />
    </div>
  );
}

// ---- Progress ----

/** True for a video that is on disk already and whose job only looks for subtitles. */
export const isGettingSubtitles = ({ job }: Item) => job?.kind === "subtitles";

/** How far a download is, in whole percent, or undefined for a live recording and a job not begun. */
export function percentOf(item: Item): number | undefined {
  const { job } = item;
  if (!job?.progress || isGettingSubtitles(item) || job.kind === "recording") return undefined;
  return Math.floor(job.progress.percent);
}

const STAGES: Record<string, string> = { merge: "Joining picture and sound", file: "Filing it" };

/** Progress in words. The picture shows the same thing, but never on its own. */
export function ProgressLine({ item, isPaused }: { item: Item; isPaused: boolean }) {
  const progress = item.job?.progress;
  const percent = percentOf(item);
  let parts: ReactNode;
  if (isPaused) {
    parts = (
      <>
        <b>{percent === undefined ? "Paused" : `Paused at ${percent}%`}</b>
        <span className="text-mute">Nothing is lost</span>
      </>
    );
  } else if (isGettingSubtitles(item)) {
    parts = <b>Getting subtitles</b>;
  } else if (item.job?.kind === "recording") {
    parts = (
      <>
        <b className="rec">{(progress && STAGES[progress.stage]) || "Recording"}</b>
        {progress?.stage === "recording" && (
          <span>
            {recordingProgress(progress.downloaded_bytes, progress.elapsed_seconds, progress.live_seconds)}
          </span>
        )}
      </>
    );
  } else if (!progress || percent === undefined) {
    parts = <b>Starting</b>;
  } else {
    parts = (
      <>
        <b>{percent}%</b>
        {STAGES[progress.stage] ?? (
          <>
            {progress.bytes_per_second > 0 && <span>{bytes(progress.bytes_per_second)}/s</span>}
            {progress.eta_seconds > 0 && <span>{timeLeft(progress.eta_seconds)} left</span>}
          </>
        )}
      </>
    );
  }
  return <p className="mt-1.5 flex flex-wrap items-center gap-x-3.5 gap-y-1">{parts}</p>;
}
