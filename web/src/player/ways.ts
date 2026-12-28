// Choosing how to play a video, and connecting it to the page's video element. The server offers up to
// three ways, best first; see "Playing" in DESIGN.md. The browser's own answers decide, never its name.
import type { Way } from "../api/gen/api";

// ---- Choosing ----

type SourceClass = Pick<typeof MediaSource, "isTypeSupported">;

/** What can take a video in pieces. On an iPhone only the managed kind exists. */
function sourceClass(): SourceClass | undefined {
  const { ManagedMediaSource, MediaSource } = globalThis as Record<string, unknown>;
  return (ManagedMediaSource ?? MediaSource) as SourceClass | undefined;
}

/** Safari knows Opus in MP4 only by the name with a capital, and other browsers only without. */
const spellings = (type: string) => [type, type.replace("opus", "Opus")];

/** Whether this browser says it can play a video this way. It can be wrong: see step-down in usePlayer. */
export function canPlay(way: Way, video: HTMLVideoElement): boolean {
  if (way.kind === "file") return video.canPlayType(way.type) !== "";
  const source = sourceClass();
  if (source) return spellings(way.type).some((type) => source.isTypeSupported(type));
  return way.kind === "convert" && playsPlaylists(video);
}

const playsPlaylists = (video: HTMLVideoElement) => video.canPlayType("application/vnd.apple.mpegurl") !== "";

// ---- Connecting ----

/** This page's name among all that are open. The server converts for one at a time. */
export const VIEWER = Array.from(crypto.getRandomValues(new Uint8Array(12)), (byte) =>
  byte.toString(16).padStart(2, "0"),
).join("");

/** A way's address, for this page and starting at this second. */
export const addressOf = (way: Way, at: number) =>
  way.url.replace("{viewer}", VIEWER).replace("{at}", String(Math.floor(at)));

const BUFFER_SECONDS = 30;
/** A conversion on a slow computer needs a while for its first piece. */
const FIRST_BYTE_MS = 60_000;
const PIECE_MS = 5 * 60_000;
const HTTP_CONFLICT = 409;
/** A piece that did not come is asked for again after half a second, one and two. */
const PIECE_RETRIES = 3;
const RETRY_MS = 500;
/** Shorter than the first wait, and longer than between a header and a piece asked for together. */
const GOODBYE_MS = 400;
/** What a proxy in between answers while dlish restarts. */
const GATEWAY_ERRORS = [502, 503, 504];

/**
 * Why a way stopped working. "network": the video did not come, which says nothing about whether this
 * browser can play it. "unplayable": it came, or was refused, and there is no use in asking again.
 */
export type Trouble = "network" | "unplayable";

export interface Connection {
  /** The element has its source, so that it can be told to play. Any earlier, the source would stop it. */
  onConnected: () => void;
  /** Called at most once, when this way does not work after all. */
  onFail: (trouble: Trouble) => void;
}

/** Connects a video element. Returns how to disconnect. */
export function attach(
  video: HTMLVideoElement,
  way: Way,
  at: number,
  { onConnected, onFail }: Connection,
): () => void {
  let isOver = false;
  const fail = (trouble: Trouble) => {
    if (isOver) return;
    isOver = true;
    onFail(trouble);
  };
  const connected = () => !isOver && onConnected();
  // hls.js begins at the right place by itself. The browser's own loading has to be told.
  const isNative = way.kind === "file" || !sourceClass();
  const onMetadata = () => {
    if (isNative && at > 0) video.currentTime = at;
  };
  const onPlaying = () => {
    // Some browsers play the sound of a file whose picture they do not know. Safari learns the size of a
    // picture only after the metadata, so this cannot be asked any earlier.
    if (/avc1|hvc1|vp0?[89]|av01/.test(way.type) && video.videoWidth === 0) fail("unplayable");
  };
  const onError = () => fail(video.error?.code === MEDIA_ERR_NETWORK ? "network" : "unplayable");
  video.addEventListener("loadedmetadata", onMetadata);
  video.addEventListener("playing", onPlaying);
  video.addEventListener("error", onError);
  let release = () => {};
  if (isNative) {
    video.src = addressOf(way, at);
    connected();
  } else
    attachPieces(video, way, at, { onConnected: connected, onFail: fail }, () => isOver).then(
      (destroy) => {
        if (isOver) destroy();
        else release = destroy;
      },
      () => fail("network"), // the script for it did not come
    );
  return () => {
    isOver = true;
    video.removeEventListener("loadedmetadata", onMetadata);
    video.removeEventListener("playing", onPlaying);
    video.removeEventListener("error", onError);
    release();
    video.removeAttribute("src");
    video.load(); // stops the transfer
  };
}

const MEDIA_ERR_NETWORK = 2;

async function attachPieces(
  video: HTMLVideoElement,
  way: Way,
  at: number,
  { onConnected, onFail }: Connection,
  isOver: () => boolean,
): Promise<() => void> {
  // Only fetched by those who need it: most browsers play most files as they are.
  const { default: Hls } = await import("hls.js/light");
  if (isOver()) return () => {};
  const patient = {
    default: {
      maxTimeToFirstByteMs: FIRST_BYTE_MS,
      maxLoadTimeMs: PIECE_MS,
      timeoutRetry: { maxNumRetry: 1, retryDelayMs: 0, maxRetryDelayMs: 0 },
      errorRetry: {
        maxNumRetry: PIECE_RETRIES,
        retryDelayMs: RETRY_MS,
        maxRetryDelayMs: RETRY_MS * 4,
      },
    },
  };
  const hls = new Hls({
    enableWorker: false, // it would need script from a blob, which the content policy forbids
    startPosition: at,
    maxBufferLength: BUFFER_SECONDS,
    maxMaxBufferLength: BUFFER_SECONDS * 2,
    backBufferLength: BUFFER_SECONDS,
    fragLoadPolicy: patient,
  });
  let hasRecovered = false;
  let refusedAt = 0;
  hls.on(Hls.Events.ERROR, (_, problem) => {
    if (problem.response?.code === HTTP_CONFLICT) {
      // Another viewer has the conversion. It may be this page before a reload, whose goodbye is still on
      // its way, so only a second refusal counts: hls.js asks again, as there is no other quality to switch
      // to. Asking for longer would only put off saying why.
      refusedAt ||= performance.now();
      if (performance.now() - refusedAt > GOODBYE_MS) return onFail("unplayable");
    }
    if (!problem.fatal) return;
    if (problem.type === Hls.ErrorTypes.MEDIA_ERROR && !hasRecovered) {
      hasRecovered = true;
      const wasPlaying = !video.paused;
      hls.recoverMediaError();
      if (wasPlaying) onConnected(); // it got a new source, which stopped it
      return;
    }
    const status = problem.response?.code;
    const isAway =
      problem.type === Hls.ErrorTypes.NETWORK_ERROR && (!status || GATEWAY_ERRORS.includes(status));
    onFail(isAway ? "network" : "unplayable");
  });
  hls.loadSource(addressOf(way, at));
  hls.attachMedia(video);
  onConnected();
  return () => hls.destroy();
}
