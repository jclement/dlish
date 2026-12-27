// Turns a video element into something React can show: what it is doing, what one can tell it, and what
// went wrong. It also notes how far someone is, and steps down when a way of playing does not work.
import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useRef, useState } from "react";
import { request, tell } from "../api/client";
import type { Playback, Way } from "../api/gen/api";
import { isBrowsing, watchKey } from "../api/watch";
import { addressOf, attach, canPlay, VIEWER } from "./ways";

const REPORT_MS = 15_000;

export interface PlayerState {
  isPlaying: boolean;
  /** It should be playing, and the next picture is not there yet. */
  isWaiting: boolean;
  time: number;
  duration: number;
  /** Up to where it is loaded, from the current place. */
  buffered: number;
  hasEnded: boolean;
  isInPicture: boolean;
}

const START: PlayerState = {
  isPlaying: false,
  isWaiting: true,
  time: 0,
  duration: 0,
  buffered: 0,
  hasEnded: false,
  isInPicture: false,
};

const EVENTS = [
  "play",
  "playing",
  "pause",
  "waiting",
  "seeking",
  "seeked",
  "timeupdate",
  "durationchange",
  "progress",
  "ended",
  "canplay",
  "enterpictureinpicture",
  "leavepictureinpicture",
];

function bufferedUntil({ buffered, currentTime }: HTMLVideoElement): number {
  for (let i = 0; i < buffered.length; i++)
    if (buffered.start(i) <= currentTime + 0.5 && buffered.end(i) > currentTime) return buffered.end(i);
  return currentTime;
}

const HAVE_FUTURE_DATA = 3;

function stateOf(video: HTMLVideoElement, known: number): PlayerState {
  return {
    isPlaying: !video.paused && !video.ended,
    isWaiting: !video.paused && !video.ended && video.readyState < HAVE_FUTURE_DATA,
    time: video.currentTime,
    // A stream may not say how long it is until all of it is there.
    duration: Number.isFinite(video.duration) && video.duration > 0 ? video.duration : known,
    buffered: bufferedUntil(video),
    hasEnded: video.ended,
    isInPicture: document.pictureInPictureElement === video,
  };
}

// ---- Which way ----

interface Attempt {
  /** The video this is about, so that the choice for one never applies to the next. */
  id: number;
  way: Way | undefined;
  at: number;
  /** Counts up, so that the same way can be tried again. */
  number: number;
}

/** Why a conversion does not come, in the server's words. Other ways fail without any. */
async function reasonFor(way: Way | undefined, at: number): Promise<string> {
  const words = "This video does not play in this browser. Try another browser, or open the file itself.";
  if (way?.kind !== "convert") return words;
  const list = addressOf(way, at);
  try {
    // The first piece it would ask for. A refusal says who is in the way.
    const response = await fetch(list.replace(/index\.m3u8.*/, `${Math.floor(at / 4)}.m4s`));
    return response.ok
      ? "The converted video stopped coming. Try again."
      : ((await response.json())?.error?.message ?? words);
  } catch {
    return "dlish is not answering. Check that it is running, then try again.";
  }
}

function useWay(video: RefObject<HTMLVideoElement | null>, playback: Playback, start: number) {
  const id = playback.video.item_id;
  const [attempt, setAttempt] = useState<Attempt>({ id: 0, way: undefined, at: 0, number: 0 });
  const [failure, setFailure] = useState<string>();
  const firstWay = useCallback(
    (from = 0) => playback.ways.slice(from).find((way) => video.current && canPlay(way, video.current)),
    [playback, video],
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: only another video starts afresh, not newer facts about this one.
  useEffect(() => {
    const way = firstWay();
    setFailure(way ? undefined : "This browser cannot play video from dlish. Try another, or update it.");
    setAttempt({ id, way, at: start, number: 0 });
  }, [id]);

  const tryWay = useCallback((way: Way | undefined, at: number) => {
    setFailure(undefined);
    setAttempt((old) => ({ ...old, way, at, number: old.number + 1 }));
  }, []);

  /** Goes on with the next way, unless the server says that no way can work now. */
  const stepDown = useCallback(
    async (failed: Way, at: number) => {
      try {
        await request<Playback>("GET", `/items/${id}/playback`);
      } catch (error) {
        setFailure((error as Error).message);
        return;
      }
      const next = firstWay(playback.ways.indexOf(failed) + 1);
      if (next) tryWay(next, at);
      else setFailure(await reasonFor(failed, at));
    },
    [id, playback, firstWay, tryWay],
  );
  return { attempt: attempt.id === id ? attempt : undefined, failure, tryWay, stepDown };
}

// ---- The player ----

export function usePlayer(video: RefObject<HTMLVideoElement | null>, playback: Playback, start: number) {
  const id = playback.video.item_id;
  const known = playback.video.duration_seconds;
  const [state, setState] = useState(START);
  const { attempt, failure, tryWay, stepDown } = useWay(video, playback, start);
  const place = useRef(start);

  useEffect(() => {
    const element = video.current;
    if (!element) return;
    const read = () => {
      // While a source is being changed, the element forgets where it was.
      if (element.readyState > 0) place.current = element.currentTime;
      setState(stateOf(element, known));
    };
    for (const name of EVENTS) element.addEventListener(name, read);
    return () => {
      for (const name of EVENTS) element.removeEventListener(name, read);
    };
  }, [video, known]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: a new attempt is what connects again.
  useEffect(() => {
    const element = video.current;
    const way = attempt?.way;
    if (!element || !way) return;
    place.current = attempt.at;
    setState({ ...START, time: attempt.at, duration: known });
    const detach = attach(element, way, attempt.at, () => stepDown(way, place.current));
    // Refused when the page was opened by its address. Then the big button starts it.
    element.play().catch(() => setState((old) => ({ ...old, isPlaying: false, isWaiting: false })));
    const leave = () => way.kind === "convert" && tell("DELETE", `/items/${id}/convert/${VIEWER}`);
    window.addEventListener("pagehide", leave);
    return () => {
      window.removeEventListener("pagehide", leave);
      detach();
      leave();
    };
  }, [attempt?.id, attempt?.number, attempt?.way?.kind]);

  useReports(video, id, attempt !== undefined);
  const again = () => tryWay(attempt?.way ?? playback.ways[0], place.current);
  const choose = (way: Way) => tryWay(way, place.current);
  return { state, way: attempt?.way, failure, again, choose };
}

/** Tells the server how far someone is, now and then and whenever it matters. */
function useReports(video: RefObject<HTMLVideoElement | null>, id: number, isReady: boolean) {
  const client = useQueryClient();
  useEffect(() => {
    const element = video.current;
    if (!element || !isReady) return;
    // Another screen may be further. Only one that has played has anything to say.
    let hasPlayed = false;
    let place = 0;
    let duration = 0;
    let told = -1;
    const note = () => {
      if (element.readyState === 0) return;
      if (!element.paused) hasPlayed = true;
      place = element.currentTime;
      if (Number.isFinite(element.duration)) duration = element.duration;
    };
    const report = () => {
      if (!hasPlayed || Math.abs(place - told) < 1) return;
      told = place;
      // Whatever lists this video is out of date from then on, and one may be on the screen already.
      tell("PUT", `/items/${id}/progress`, { position_seconds: place, duration_seconds: duration }).then(() =>
        client.invalidateQueries({ queryKey: watchKey, predicate: isBrowsing }),
      );
    };
    const noteAndReport = () => {
      note();
      report();
    };
    const timer = setInterval(report, REPORT_MS);
    const onHide = () => document.visibilityState === "hidden" && report();
    element.addEventListener("timeupdate", note);
    for (const name of ["pause", "seeked", "ended"]) element.addEventListener(name, noteAndReport);
    document.addEventListener("visibilitychange", onHide);
    window.addEventListener("pagehide", report);
    return () => {
      clearInterval(timer);
      element.removeEventListener("timeupdate", note);
      for (const name of ["pause", "seeked", "ended"]) element.removeEventListener(name, noteAndReport);
      document.removeEventListener("visibilitychange", onHide);
      window.removeEventListener("pagehide", report);
      report();
    };
  }, [video, id, isReady, client]);
}
