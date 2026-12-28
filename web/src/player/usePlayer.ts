// Turns a video element into something React can show: what it is doing, what one can tell it, and what
// went wrong. It also notes how far someone is, and steps down when a way of playing does not work.
import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useRef, useState } from "react";
import { ApiError, request, tell } from "../api/client";
import type { Playback, Way } from "../api/gen/api";
import { isBrowsing, watchKey } from "../api/watch";
import { addressOf, attach, canPlay, type Trouble, VIEWER } from "./ways";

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
    hasEnded: video.ended && !video.error,
    isInPicture: document.pictureInPictureElement === video,
  };
}

// ---- Which way ----

interface Attempt {
  /** The video this is about, so that the choice for one never applies to the next. */
  id: number;
  way: Way | undefined;
  at: number;
  /** Whether it should play by itself. A video that was paused stays paused when it is connected again. */
  plays: boolean;
  /** Counts up, so that the same way can be tried again. */
  number: number;
}

/** Where a video was when its way failed. Read again later, because the person may go on seeking. */
interface Whereabouts {
  at: () => number;
  plays: () => boolean;
  /** It played on for a while since it was last tried, so this browser does know how. */
  hasWorked: boolean;
}

/** How many seconds of video a way must have shown to count as one that works. Standing still does not count. */
const WORKED_SECONDS = 5;
/** The place moves by less than this between two events while playing, also at twice the speed. More is a jump. */
const JUMP_SECONDS = 3;
/** How often a way that should work is tried again, each time after twice the wait. */
const MAX_AGAIN = 3;
const AGAIN_MS = 500;
/** A restart of dlish takes up to a minute. Asking goes on for longer than that, at most this far apart. */
const AWAY_MS = 90_000;
const MAX_WAIT_MS = 5000;

const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms));

const isAway = (error: unknown) => error instanceof ApiError && error.code === "NO_ANSWER";

/** Asks until dlish answers about a video. Returns whether it was away. Throws its refusal, or that it stayed away. */
async function waitForServer(id: number, isWanted: () => boolean): Promise<boolean> {
  const since = performance.now();
  for (let wait = AGAIN_MS, wasAway = false; ; wait = Math.min(wait * 2, MAX_WAIT_MS), wasAway = true) {
    try {
      await request<Playback>("GET", `/items/${id}/playback`);
      return wasAway;
    } catch (error) {
      if (!isWanted() || !isAway(error) || performance.now() - since > AWAY_MS) throw error;
    }
    await sleep(wait);
  }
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
  const [attempt, setAttempt] = useState<Attempt>({ id: 0, way: undefined, at: 0, plays: true, number: 0 });
  const [failure, setFailure] = useState<string>();
  const [isRecovering, setRecovering] = useState(false);
  // Changes with every attempt and every video, so that a late answer about an old one is not used.
  const turn = useRef(0);
  const again = useRef(0);
  const firstWay = useCallback(
    (from = 0) => playback.ways.slice(from).find((way) => video.current && canPlay(way, video.current)),
    [playback, video],
  );

  const tryWay = useCallback(
    (way: Way | undefined, at: number, plays: boolean) => {
      turn.current++;
      setFailure(undefined);
      setRecovering(false);
      setAttempt((old) => ({ id, way, at, plays, number: old.number + 1 }));
    },
    [id],
  );

  // biome-ignore lint/correctness/useExhaustiveDependencies: only another video starts afresh, not newer facts about this one.
  useEffect(() => {
    const way = firstWay();
    again.current = 0;
    tryWay(way, start, true);
    if (!way) setFailure("This browser cannot play video from dlish. Try another, or update it.");
    return () => void turn.current++;
  }, [id]);

  /**
   * Goes on after a way failed. One that should work is tried again where it was, once dlish answers. Else
   * the next way has its turn, unless the server says that none can work now.
   */
  const recover = useCallback(
    async (failed: Way, trouble: Trouble, { at, plays, hasWorked }: Whereabouts) => {
      const mine = ++turn.current;
      const isWanted = () => mine === turn.current;
      setRecovering(true);
      if (hasWorked) again.current = 0;
      try {
        const wasAway = await waitForServer(id, isWanted);
        // Pieces were asked for several times already before their way gave up.
        const limit = failed.kind === "file" || wasAway ? MAX_AGAIN : 1;
        if ((trouble === "network" || wasAway || hasWorked) && again.current < limit) {
          await sleep(AGAIN_MS * 2 ** again.current);
          if (!isWanted()) return;
          again.current++;
          tryWay(failed, at(), plays());
          return;
        }
      } catch (error) {
        if (!isWanted()) return;
        setRecovering(false);
        setFailure((error as Error).message);
        return;
      }
      if (!isWanted()) return;
      const next = firstWay(playback.ways.findIndex((way) => way.url === failed.url) + 1);
      if (next) {
        again.current = 0;
        tryWay(next, at(), plays());
        return;
      }
      const reason = await reasonFor(failed, at());
      if (!isWanted()) return;
      setRecovering(false);
      setFailure(reason);
    },
    [id, playback, firstWay, tryWay],
  );
  /** Tries a way because the person asked for it. */
  const choose = useCallback(
    (way: Way | undefined, at: number) => {
      again.current = 0;
      tryWay(way, at, true);
    },
    [tryWay],
  );
  return { attempt: attempt.id === id ? attempt : undefined, failure, isRecovering, choose, recover };
}

// ---- Where it is ----

/** The place in a video, which an element forgets whenever its source changes. */
class Place {
  time = 0;
  private hasArrived = false;

  /** A new source is on its way, and is to begin here. */
  begin(at: number) {
    this.time = at;
    this.hasArrived = at === 0;
  }

  /** Reads the element, unless it has failed. Until it has gone to where it is to begin, it says zero, which is not the place. */
  read(element: HTMLVideoElement): number {
    // When a connection breaks, Firefox goes to the end and says that the video has ended.
    if (element.readyState > 0 && !element.error) {
      this.hasArrived ||= element.currentTime > 0;
      if (this.hasArrived) this.time = element.currentTime;
    }
    return this.time;
  }
}

// ---- The player ----

export function usePlayer(video: RefObject<HTMLVideoElement | null>, playback: Playback, start: number) {
  const id = playback.video.item_id;
  const known = playback.video.duration_seconds;
  const [state, setState] = useState(START);
  const { attempt, failure, isRecovering, choose, recover } = useWay(video, playback, start);
  const place = useRef(new Place()).current;

  useEffect(() => {
    const element = video.current;
    if (!element) return;
    const read = () => {
      const time = place.read(element);
      setState({ ...stateOf(element, known), time });
    };
    for (const name of EVENTS) element.addEventListener(name, read);
    return () => {
      for (const name of EVENTS) element.removeEventListener(name, read);
    };
  }, [video, known, place]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: a new attempt is what connects again.
  useEffect(() => {
    const element = video.current;
    const way = attempt?.way;
    if (!element || !way) return;
    place.begin(attempt.at);
    setState({ ...START, time: attempt.at, duration: known, isWaiting: attempt.plays });
    let isOver = false;
    let isConnected = false;
    // What the person wants. A failing element may stop by itself.
    let isMeantToPlay = attempt.plays;
    const onPlay = () => {
      isMeantToPlay = true;
    };
    const onPause = () => {
      if (!element.error) isMeantToPlay = false;
    };
    let shown = 0;
    let last = attempt.at;
    const onTime = () => {
      const step = element.currentTime - last;
      if (step > 0 && step < JUMP_SECONDS) shown += step;
      last = element.currentTime;
    };
    element.addEventListener("play", onPlay);
    element.addEventListener("pause", onPause);
    element.addEventListener("timeupdate", onTime);
    const detach = attach(element, way, attempt.at, {
      onConnected: () => {
        const isFirst = !isConnected;
        isConnected = true;
        if (isFirst && !attempt.plays) return;
        // Refused when the page was opened by its address. Then the big button starts it.
        element.play().catch(() => {
          if (!isOver) setState((old) => ({ ...old, isPlaying: false, isWaiting: false }));
        });
      },
      onFail: (trouble) =>
        recover(way, trouble, {
          at: () => place.read(element),
          plays: () => isMeantToPlay,
          hasWorked: shown > WORKED_SECONDS,
        }),
    });
    const leave = () => way.kind === "convert" && tell("DELETE", `/items/${id}/convert/${VIEWER}`);
    window.addEventListener("pagehide", leave);
    return () => {
      isOver = true;
      element.removeEventListener("play", onPlay);
      element.removeEventListener("pause", onPause);
      element.removeEventListener("timeupdate", onTime);
      window.removeEventListener("pagehide", leave);
      detach();
      leave();
    };
  }, [attempt?.id, attempt?.number, attempt?.way?.kind]);

  useReports(video, place, id, attempt !== undefined);
  // What is loaded goes on playing while the rest is fetched again. Only when that runs out does it wait.
  const hasMore = video.current?.error == null && state.isPlaying && !state.isWaiting;
  return {
    state: isRecovering && !hasMore ? { ...state, isWaiting: true } : state,
    way: attempt?.way,
    failure,
    again: () => choose(attempt?.way ?? playback.ways[0], place.time),
    choose: (way: Way) => choose(way, place.time),
  };
}

/** Tells the server how far someone is, now and then and whenever it matters. */
function useReports(video: RefObject<HTMLVideoElement | null>, place: Place, id: number, isReady: boolean) {
  const client = useQueryClient();
  useEffect(() => {
    const element = video.current;
    if (!element || !isReady) return;
    // Another screen may be further. Only one that has played has anything to say.
    let hasPlayed = false;
    let time = 0;
    let duration = 0;
    let told = -1;
    const note = () => {
      if (element.readyState === 0) return;
      if (!element.paused) hasPlayed = true;
      time = place.read(element);
      if (Number.isFinite(element.duration)) duration = element.duration;
    };
    const report = () => {
      if (!hasPlayed || Math.abs(time - told) < 1) return;
      told = time;
      // Whatever lists this video is out of date from then on, and one may be on the screen already.
      tell("PUT", `/items/${id}/progress`, { position_seconds: time, duration_seconds: duration }).then(() =>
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
  }, [video, place, id, isReady, client]);
}
