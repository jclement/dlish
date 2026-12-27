// The player: a video element, its captions, and the controls over it. What it plays may change while it
// stays on the page, so that full screen lasts from one episode to the next.
import { type ReactNode, type RefObject, useCallback, useEffect, useRef, useState } from "react";
import type { Playback, Way } from "../api/gen/api";
import { clock } from "../lib/format";
import { languageName, likelyLanguage, trackFor, useCaptions } from "./captions";
import { type Controls, useKeys } from "./keys";
import { type Preferences, RATES, usePreferences } from "./preferences";
import { chapterAt, SeekBar } from "./SeekBar";
import { useMediaSession } from "./session";
import { UpNext } from "./UpNext";
import { usePlayer } from "./usePlayer";

const HIDE_MS = 2800;

interface PlayerProps {
  playback: Playback;
  /** Where to begin, in seconds. */
  start: number;
  /** Told a way to seek, for the chapters beside the player. */
  seekRef: RefObject<((time: number) => void) | undefined>;
  onNext: (id: number) => void;
}

export function Player({ playback, start, seekRef, onNext }: PlayerProps) {
  const box = useRef<HTMLDivElement>(null);
  const video = useRef<HTMLVideoElement>(null);
  const [preferences, change] = usePreferences();
  const player = usePlayer(video, playback, start);
  const { state, way, failure } = player;
  const [isActive, touch] = useActivity(state.isPlaying);
  const areControlsShown = isActive || !state.isPlaying || failure !== undefined;
  const captions = useCaptions(video, playback, preferences.captions, areControlsShown);
  const actions = useActions(video, box, state.duration, preferences, change, playback.captions);

  useElementSettings(video, preferences, playback.video.item_id);
  useKeys(
    {
      ...actions,
      toggle: () => {
        touch();
        actions.toggle();
      },
    },
    box,
  );
  useMediaSession(playback, state, actions, onNext);
  seekRef.current = actions.seek;

  const { video: card, next, is_audio: isAudio } = playback;
  // The big button is for a video that has not begun. Later it would only cover the picture.
  const played = useRef(0);
  if (state.isPlaying) played.current = card.item_id;
  return (
    // The pointer only wakes the controls here. Everything that can be pressed is a button inside.
    <section
      ref={box}
      aria-label="Player"
      className={`player ${areControlsShown ? "" : "player-quiet"} ${isAudio ? "player-audio" : ""}`}
      onPointerMove={(event) => event.pointerType === "mouse" && touch()}
      onFocus={touch}
      onKeyDown={touch}
    >
      {/* biome-ignore lint/a11y/useMediaCaption: the tracks are there whenever the video has any. */}
      <video ref={video} playsInline preload="auto" poster={`${card.thumbnail}?width=1280`}>
        {captions}
      </video>
      <button
        type="button"
        tabIndex={-1}
        aria-hidden="true"
        className="absolute inset-0 cursor-default"
        onPointerUp={(event) => {
          // A mouse plays and pauses. A finger does while it is paused, and otherwise asks for the controls
          // or sends them away.
          if (event.pointerType === "mouse" || !state.isPlaying) actions.toggle();
          else touch(!areControlsShown);
        }}
        onDoubleClick={actions.fullScreen}
      >
        {played.current !== card.item_id && !state.isPlaying && !state.isWaiting && !failure && (
          <span className="player-start">
            <PlayerIcon>{ICONS.play}</PlayerIcon>
          </span>
        )}
      </button>
      {state.isWaiting && !failure && <Waiting way={way} />}
      {failure && <Failure text={failure} again={player.again} />}
      {state.hasEnded && next && !failure && (
        <UpNext
          key={next.item_id}
          card={next}
          isAutomatic={preferences.playsNext}
          onPlay={() => onNext(next.item_id)}
        />
      )}
      <div className="player-controls">
        <SeekBar
          time={state.time}
          duration={state.duration}
          buffered={state.buffered}
          chapters={playback.chapters}
          onSeek={actions.seek}
        />
        <div className="flex items-center gap-0.5 md:gap-1">
          <PlayerButton
            label={state.isPlaying ? "Pause" : "Play"}
            icon={state.isPlaying ? ICONS.pause : ICONS.play}
            onClick={actions.toggle}
          />
          <PlayerButton label="Back 10 seconds" icon={ICONS.back} onClick={() => actions.skip(-10)} />
          <PlayerButton label="On 10 seconds" icon={ICONS.on} onClick={() => actions.skip(10)} />
          <Volume preferences={preferences} change={change} />
          <p className="px-1.5 text-[13px] whitespace-nowrap md:text-[15px]">
            {clock(state.time)} <span className="opacity-75">/ {clock(state.duration)}</span>
          </p>
          <p className="hidden flex-1 truncate px-2 md:block">
            {chapterAt(playback.chapters, state.time)?.title}
          </p>
          <span className="flex-1 md:hidden" />
          {playback.captions.length > 0 && (
            <PlayerButton
              label="Captions"
              isOn={trackFor(playback.captions, preferences.captions) !== undefined}
              icon={ICONS.captions}
              onClick={actions.captions}
            />
          )}
          <Options
            playback={playback}
            way={way}
            choose={player.choose}
            preferences={preferences}
            change={change}
          />
          {document.pictureInPictureEnabled && !isAudio && (
            <PlayerButton
              label="Picture in picture"
              isOn={state.isInPicture}
              className="hidden md:grid"
              icon={ICONS.picture}
              onClick={actions.picture}
            />
          )}
          {!isAudio && <PlayerButton label="Full screen" icon={ICONS.full} onClick={actions.fullScreen} />}
        </div>
      </div>
    </section>
  );
}

// ---- What the controls do ----

interface Actions extends Controls {
  seek: (time: number) => void;
  picture: () => void;
}

type SafariVideo = HTMLVideoElement & { webkitEnterFullscreen?: () => void };

function useActions(
  video: RefObject<HTMLVideoElement | null>,
  box: RefObject<HTMLElement | null>,
  duration: number,
  { volume, isMuted, rate, captions }: Preferences,
  change: (part: Partial<Preferences>) => void,
  tracks: Playback["captions"],
): Actions {
  // Turning captions on again brings back the language that was off.
  const lastLanguage = useRef(captions);
  if (captions) lastLanguage.current = captions;
  const seek = (time: number) => {
    if (video.current) video.current.currentTime = Math.max(0, Math.min(time, duration || time));
  };
  return {
    seek,
    toggle: () => {
      if (!video.current?.paused) video.current?.pause();
      else video.current.play().catch(() => {}); // a failure is told by the element's own error
    },
    skip: (seconds) => seek((video.current?.currentTime ?? 0) + seconds),
    louder: (by) =>
      change({ volume: Math.round(Math.min(1, Math.max(0, volume + by)) * 100) / 100, isMuted: false }),
    mute: () => change({ isMuted: !isMuted }),
    faster: (steps) => change({ rate: RATES[RATES.indexOf(rate) + steps] ?? rate }),
    captions: () => {
      const last = trackFor(tracks, lastLanguage.current) ? lastLanguage.current : likelyLanguage(tracks);
      change({ captions: trackFor(tracks, captions) ? "" : last });
    },
    picture: () => {
      if (document.pictureInPictureElement) document.exitPictureInPicture();
      else video.current?.requestPictureInPicture().catch(() => {}); // the browser says no by doing nothing
    },
    fullScreen: () => {
      if (document.fullscreenElement) document.exitFullscreen();
      else if (box.current?.requestFullscreen) box.current.requestFullscreen().catch(() => {});
      else (video.current as SafariVideo | null)?.webkitEnterFullscreen?.(); // an iPhone knows only this
    },
  };
}

function useElementSettings(
  video: RefObject<HTMLVideoElement | null>,
  { volume, isMuted, rate }: Preferences,
  id: number,
) {
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new source sets the speed back to normal.
  useEffect(() => {
    if (!video.current) return;
    video.current.volume = volume;
    video.current.muted = isMuted;
    video.current.defaultPlaybackRate = rate;
    video.current.playbackRate = rate;
  }, [video, volume, isMuted, rate, id]);
}

/** Whether someone did something just now. Until then the controls stay out of the picture. */
function useActivity(isPlaying: boolean) {
  const [isActive, setActive] = useState(true);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const touch = useCallback((active: unknown = true) => {
    clearTimeout(timer.current);
    setActive(active !== false);
    timer.current = setTimeout(() => setActive(false), HIDE_MS);
  }, []);
  useEffect(() => {
    if (isPlaying) touch();
    return () => clearTimeout(timer.current);
  }, [isPlaying, touch]);
  return [isActive, touch] as const;
}

// ---- Parts ----

const ICONS = {
  play: <path d="M6 3.500v13l11-6.500z" stroke="none" fill="currentColor" />,
  pause: <path d="M5 3.500h3.500v13H5zM11.500 3.500H15v13h-3.500z" fill="currentColor" stroke="none" />,
  back: <path d="M9 5L4 10l5 5M16 5l-5 5 5 5" />,
  on: <path d="M11 5l5 5-5 5M4 5l5 5-5 5" />,
  sound: <path d="M3 7.500v5h3l4 3.500V4L6 7.500zM13 7a4 4 0 010 6M15 4.500a7.500 7.500 0 010 11" />,
  muted: <path d="M3 7.500v5h3l4 3.500V4L6 7.500zM13 7.500l5 5M18 7.500l-5 5" />,
  captions: <path d="M2 4h16v12H2zM8.500 8.500a2 2 0 100 3M14 8.500a2 2 0 100 3" />,
  options: (
    <>
      <path d="M2 6h9M15 6h3M2 14h3M9 14h9" />
      <circle cx="13" cy="6" r="2" />
      <circle cx="7" cy="14" r="2" />
    </>
  ),
  picture: <path d="M2 4h16v12H2zM10 10h6v4h-6z" />,
  full: <path d="M3 7V3h4M13 3h4v4M17 13v4h-4M7 17H3v-4" />,
};

interface PlayerButtonProps {
  label: string;
  icon: ReactNode;
  onClick: () => void;
  isOn?: boolean;
  className?: string;
}

function PlayerButton({ label, icon, onClick, isOn, className = "" }: PlayerButtonProps) {
  return (
    <button
      type="button"
      className={`player-button ${className}`}
      aria-label={label}
      title={label}
      aria-pressed={isOn}
      onClick={onClick}
    >
      <PlayerIcon>{icon}</PlayerIcon>
    </button>
  );
}

const PlayerIcon = ({ children }: { children: ReactNode }) => (
  <svg
    width="24"
    height="24"
    viewBox="0 0 20 20"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.7"
    aria-hidden="true"
  >
    {children}
  </svg>
);

interface Changing {
  preferences: Preferences;
  change: (part: Partial<Preferences>) => void;
}

/** Only where there is a mouse: phones have buttons for it, and iOS ignores the page. */
function Volume({ preferences: { volume, isMuted }, change }: Changing) {
  const isSilent = isMuted || volume === 0;
  return (
    <div className="hidden items-center md:flex">
      <PlayerButton
        label={isSilent ? "Sound on" : "Sound off"}
        icon={isSilent ? ICONS.muted : ICONS.sound}
        onClick={() => change(volume === 0 ? { volume: 0.5, isMuted: false } : { isMuted: !isMuted })}
      />
      <input
        type="range"
        className="volume"
        aria-label="Volume"
        aria-valuetext={`${Math.round((isMuted ? 0 : volume) * 100)}%`}
        min={0}
        max={1}
        step={0.05}
        value={isMuted ? 0 : volume}
        onChange={(event) => change({ volume: Number(event.target.value), isMuted: false })}
      />
    </div>
  );
}

const WAY_NAMES: Record<string, string> = {
  file: "The file as it is",
  remux: "The file as it is, repackaged",
  convert: "Converted, up to 1080p",
};

interface OptionsProps extends Changing {
  playback: Playback;
  way: Way | undefined;
  choose: (way: Way) => void;
}

/** What is not needed often: speed, language, quality and what comes after. */
function Options({ playback, way, choose, preferences, change }: OptionsProps) {
  const details = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const close = (event: Event) => {
      const isInside = event.target instanceof Node && details.current?.contains(event.target);
      const isEscape = event instanceof KeyboardEvent && event.key === "Escape";
      if (!details.current?.open || (event instanceof KeyboardEvent ? !isEscape : isInside)) return;
      details.current.open = false;
      if (isEscape) details.current.querySelector("summary")?.focus();
    };
    document.addEventListener("pointerdown", close);
    document.addEventListener("keydown", close);
    return () => {
      document.removeEventListener("pointerdown", close);
      document.removeEventListener("keydown", close);
    };
  }, []);
  return (
    <details ref={details} className="relative">
      <summary className="player-button list-none" aria-label="Options" title="Options">
        <PlayerIcon>{ICONS.options}</PlayerIcon>
      </summary>
      <div className="player-options">
        <label>
          Speed
          <select value={preferences.rate} onChange={(event) => change({ rate: Number(event.target.value) })}>
            {RATES.map((rate) => (
              <option key={rate} value={rate}>
                {rate === 1 ? "Normal" : `${rate}×`}
              </option>
            ))}
          </select>
        </label>
        {playback.captions.length > 0 && (
          <label>
            Captions
            <select
              value={trackFor(playback.captions, preferences.captions)?.language ?? ""}
              onChange={(event) => change({ captions: event.target.value })}
            >
              <option value="">Off</option>
              {playback.captions.map(({ language, url }) => (
                <option key={url} value={language}>
                  {languageName(language)}
                </option>
              ))}
            </select>
          </label>
        )}
        <label>
          Quality
          <select
            value={way?.kind}
            onChange={(event) => {
              const chosen = playback.ways.find(({ kind }) => kind === event.target.value);
              if (chosen) choose(chosen);
            }}
          >
            {playback.ways.map(({ kind }) => (
              <option key={kind} value={kind}>
                {WAY_NAMES[kind]}
              </option>
            ))}
          </select>
        </label>
        <label className="cursor-pointer">
          Play the next episode by itself
          <input
            type="checkbox"
            className="tick"
            checked={preferences.playsNext}
            onChange={(event) => change({ playsNext: event.target.checked })}
          />
        </label>
      </div>
    </details>
  );
}

const SLOW_MS = 700;

function Waiting({ way }: { way: Way | undefined }) {
  const [isSlow, setSlow] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setSlow(true), SLOW_MS);
    return () => clearTimeout(timer);
  }, []);
  return (
    <p role="status" className="player-message">
      {isSlow && (way?.kind === "convert" ? "Converting for this browser" : "Loading")}
    </p>
  );
}

function Failure({ text, again }: { text: string; again: () => void }) {
  return (
    <div role="alert" className="player-message bg-[#141413]">
      <p className="max-w-[52ch]">{text}</p>
      <button type="button" className="player-choice" onClick={again}>
        Try again
      </button>
    </div>
  );
}
