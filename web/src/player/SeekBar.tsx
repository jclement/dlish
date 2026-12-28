// The bar under the picture: where one is, what is loaded, and the chapters. It is a range input, so
// that keyboards, screen readers and thumbs all know how to use it.
import { type CSSProperties, type PointerEvent, useEffect, useRef, useState } from "react";
import type { Chapter } from "../api/gen/api";
import { clock } from "../lib/format";

interface SeekBarProps {
  time: number;
  duration: number;
  buffered: number;
  chapters: Chapter[];
  onSeek: (time: number) => void;
}

/** The chapter at this time, if it has a name. */
export const chapterAt = (chapters: Chapter[], time: number) =>
  chapters.findLast(({ start_seconds }) => start_seconds <= time + 0.05);

export function SeekBar({ time, duration, buffered, chapters, onSeek }: SeekBarProps) {
  const input = useRef<HTMLInputElement>(null);
  // While dragging, the bar follows the finger and the video waits: it seeks once, on letting go.
  const [dragged, setDragged] = useState<number>();
  const [pointed, setPointed] = useState<number>();
  const seek = useRef(onSeek);
  seek.current = onSeek;

  useEffect(() => {
    const element = input.current;
    // React's onChange fires for every movement. The browser's own change event is the letting go.
    const commit = () => {
      seek.current(Number(element?.value));
      setDragged(undefined);
    };
    element?.addEventListener("change", commit);
    return () => element?.removeEventListener("change", commit);
  }, []);

  const shown = dragged ?? time;
  const share = (seconds: number) => `${duration ? Math.min(100, (seconds / duration) * 100) : 0}%`;
  const point = (event: PointerEvent<HTMLDivElement>) => {
    const { left, width } = event.currentTarget.getBoundingClientRect();
    setPointed(Math.min(1, Math.max(0, (event.clientX - left) / width)) * duration);
  };
  const hint = dragged ?? pointed;
  const title = chapterAt(chapters, shown)?.title;
  return (
    <div
      className="seek"
      style={{ "--at": share(shown), "--loaded": share(Math.max(buffered, time)) } as CSSProperties}
      onPointerMove={point}
      onPointerLeave={() => setPointed(undefined)}
    >
      <span className="seek-line" aria-hidden="true">
        {chapters.slice(1).map(({ start_seconds }) => (
          <i key={start_seconds} style={{ left: share(start_seconds) }} />
        ))}
      </span>
      {hint !== undefined && duration > 0 && (
        <output className="seek-hint" aria-hidden="true" style={{ left: share(hint) }}>
          {chapterAt(chapters, hint)?.title && <span>{chapterAt(chapters, hint)?.title}</span>}
          <b>{clock(hint)}</b>
        </output>
      )}
      <input
        ref={input}
        type="range"
        aria-label="Place in the video"
        aria-valuetext={`${clock(shown)} of ${clock(duration)}${title ? `, ${title}` : ""}`}
        min={0}
        max={duration || 1}
        step={1}
        value={Math.min(shown, duration || 1)}
        onChange={(event) => setDragged(Number(event.target.value))}
      />
    </div>
  );
}
