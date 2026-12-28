// Shown when an episode ends: what comes next, and how to stop it from coming.
import { useEffect, useRef, useState } from "react";
import type { WatchCard } from "../api/gen/api";

const COUNTDOWN_SECONDS = 8;

interface UpNextProps {
  card: WatchCard;
  isAutomatic: boolean;
  onPlay: () => void;
}

export function UpNext({ card, isAutomatic, onPlay }: UpNextProps) {
  const [left, setLeft] = useState(COUNTDOWN_SECONDS);
  const [isStopped, setStopped] = useState(!isAutomatic);
  const button = useRef<HTMLButtonElement>(null);
  const play = useRef(onPlay);
  play.current = onPlay;

  useEffect(() => button.current?.focus({ preventScroll: true }), []);
  useEffect(() => {
    if (isStopped) return;
    if (left === 0) {
      play.current(); // not returned: React would call whatever it gives as this effect's end
      return;
    }
    const timer = setTimeout(() => setLeft(left - 1), 1000);
    return () => clearTimeout(timer);
  }, [left, isStopped]);

  return (
    <div className="player-message bg-[#141413]/90">
      <p>
        {/* Counting aloud every second would drown out everything else. */}
        <span role="status">{isStopped ? "Next" : "The next episode starts by itself"}</span>
        {!isStopped && <span aria-hidden="true"> in {left}</span>}
      </p>
      <h2 className="max-w-[30ch]">{card.title}</h2>
      <div className="flex flex-wrap justify-center gap-2">
        {!isStopped && (
          <button type="button" ref={button} className="player-choice" onClick={() => setStopped(true)}>
            Stop here
          </button>
        )}
        <button
          type="button"
          ref={isStopped ? button : undefined}
          className="player-choice player-choice-go"
          onClick={onPlay}
        >
          Play now
        </button>
      </div>
    </div>
  );
}
