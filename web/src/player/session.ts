// The lock screen, the media keys and the headphones: the browser's Media Session.
import { useEffect, useRef } from "react";
import type { Playback } from "../api/gen/api";
import type { PlayerState } from "./usePlayer";

interface SessionActions {
  toggle: () => void;
  skip: (seconds: number) => void;
  seek: (time: number) => void;
}

const SKIP_SECONDS = 10;
const session: MediaSession | undefined = navigator.mediaSession; // absent without HTTPS

export function useMediaSession(
  { video, show_title: show, next }: Playback,
  { isPlaying, time, duration }: PlayerState,
  actions: SessionActions,
  onNext: (id: number) => void,
) {
  const latest = useRef({ actions, onNext });
  latest.current = { actions, onNext };
  const nextID = next?.item_id;

  useEffect(() => {
    if (!session || typeof MediaMetadata === "undefined") return;
    session.metadata = new MediaMetadata({
      title: video.title,
      artist: video.channel,
      album: show ?? "",
      artwork: [{ src: `${video.thumbnail}?width=640`, sizes: "640x360" }],
    });
    const handlers: [MediaSessionAction, MediaSessionActionHandler | null][] = [
      ["play", () => latest.current.actions.toggle()],
      ["pause", () => latest.current.actions.toggle()],
      ["seekbackward", ({ seekOffset }) => latest.current.actions.skip(-(seekOffset || SKIP_SECONDS))],
      ["seekforward", ({ seekOffset }) => latest.current.actions.skip(seekOffset || SKIP_SECONDS)],
      ["seekto", ({ seekTime }) => seekTime !== undefined && latest.current.actions.seek(seekTime)],
      ["nexttrack", nextID ? () => latest.current.onNext(nextID) : null],
    ];
    const set = (action: MediaSessionAction, handler: MediaSessionActionHandler | null) => {
      try {
        session.setActionHandler(action, handler);
      } catch {
        // This browser does not know the action.
      }
    };
    for (const [action, handler] of handlers) set(action, handler);
    return () => {
      for (const [action] of handlers) set(action, null);
      session.metadata = null;
    };
  }, [video.title, video.channel, video.thumbnail, show, nextID]);

  const second = Math.floor(time);
  useEffect(() => {
    if (!session) return;
    session.playbackState = isPlaying ? "playing" : "paused";
    if (duration > 0) session.setPositionState?.({ duration, position: Math.min(second, duration) });
  }, [isPlaying, second, duration]);
}
