// The question before a limit deletes videos. It names every one of them, because a number alone would hide
// a limit that takes the wrong ones.
import { useEffect, useRef } from "react";
import type { KeepPreview } from "../api/gen/api";
import { bytes, count, published } from "../lib/format";

/** Why a limit leaves some videos alone, or nothing if it knows them all. */
export function unclearText(videos: number): string {
  if (!videos) return "";
  return videos === 1
    ? "1 video stays because dlish cannot tell whether it is among the newest: neither dates nor the list say so."
    : `${videos.toLocaleString("en")} videos stay because dlish cannot tell whether they are among the newest: neither dates nor the list say so.`;
}

export function KeepQuestion({
  comes,
  verb,
  safeText,
  isBusy,
  agree,
  refuse,
}: {
  comes: KeepPreview;
  /** What a yes does besides deleting, such as "save". */
  verb: string;
  safeText: string;
  isBusy: boolean;
  agree: () => void;
  refuse: () => void;
}) {
  const safe = useRef<HTMLButtonElement>(null);
  useEffect(() => safe.current?.focus(), []);
  const { videos, unclear_count: unclear } = comes;
  const number = count(videos.length, "video");
  return (
    <div>
      <div role="alert" className="grid gap-2">
        {videos.length > 0 ? (
          <p>
            <b>
              This deletes {number}, {bytes(comes.size_bytes)}.
            </b>{" "}
            More follow by themselves as new ones arrive. dlish does not fetch them again unless you ask.
          </p>
        ) : (
          <p>
            <b>This deletes nothing now.</b>
          </p>
        )}
        {unclear > 0 && <p>{unclearText(unclear)}</p>}
      </div>
      {videos.length > 0 && (
        // biome-ignore lint/a11y/noNoninteractiveTabindex: without it the keyboard cannot scroll the list.
        <section aria-label="Videos that go" tabIndex={0} className="mt-3 max-h-[40vh] overflow-y-auto">
          <ul className="grid">
            {videos.map((video) => (
              <li key={video.item_id} className="border-t border-line py-2 wrap-anywhere">
                {video.title}{" "}
                <span className="block text-[13px] text-mute">
                  {video.published_at ? published(video.published_at) : "No date"}
                </span>
              </li>
            ))}
          </ul>
        </section>
      )}
      <p className="mt-3 flex flex-wrap gap-2">
        <button type="button" className="btn" disabled={isBusy} onClick={agree}>
          {videos.length > 0
            ? `Delete ${number} and ${verb}`
            : verb.replace(/^./, (first) => first.toUpperCase())}
        </button>
        <button ref={safe} type="button" className="btn btn-text" onClick={refuse}>
          {safeText}
        </button>
      </p>
    </div>
  );
}
