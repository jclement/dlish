// Captions, drawn by the browser itself, so that they also work in full screen and picture in picture.
// The server sends them as text without any markup.
import { type RefObject, useEffect } from "react";
import type { Playback } from "../api/gen/api";

/** "English" for "en". Some sites use tags that no browser knows. */
export function languageName(tag: string): string {
  if (tag === "und") return "Unknown language";
  try {
    return new Intl.DisplayNames(["en"], { type: "language" }).of(tag) ?? tag;
  } catch {
    return tag;
  }
}

type Tracks = Playback["captions"];
const base = (tag: string) => tag.toLowerCase().split("-")[0];

/** The track for a language, or one for a variant of it, such as "en-GB" for "en". */
export const trackFor = (tracks: Tracks, language: string) =>
  tracks.find((track) => track.language === language) ??
  tracks.find((track) => language !== "" && base(track.language) === base(language));

/** The language someone most likely means who has never chosen one: their browser's. */
export function likelyLanguage(tracks: Tracks): string {
  for (const language of [...navigator.languages, "en"]) {
    const track = trackFor(tracks, language);
    if (track) return track.language;
  }
  return tracks[0]?.language ?? "";
}

/** Browsers write captions in letters of about a twentieth of the picture. styles.css sets the least. */
const LINE_SHARE = 0.058;
const LEAST_LINE_PX = 18;

/** Where a caption goes, in lines from the bottom, to stay clear of the controls. */
export function raisedLine(text: string, pictureHeight: number, controlsHeight: number): number {
  const lineHeight = Math.max(LEAST_LINE_PX, pictureHeight * LINE_SHARE);
  return -Math.ceil(controlsHeight / lineHeight) - text.split("\n").length;
}

/** Returns the tracks for inside the video element, and shows the one in this language. */
export function useCaptions(
  video: RefObject<HTMLVideoElement | null>,
  playback: Playback,
  language: string,
  isRaised: boolean,
) {
  const { captions } = playback;
  const chosen = trackFor(captions, language)?.url;

  useEffect(() => {
    const tracks = [...(video.current?.querySelectorAll("track") ?? [])];
    const controls = video.current?.parentElement?.querySelector<HTMLElement>(".player-controls");
    const raise = ({ track }: HTMLTrackElement) => {
      const height = video.current?.clientHeight ?? 0;
      // Above the controls is only shade, which a caption may lie on.
      const shade = controls ? Number.parseFloat(getComputedStyle(controls).paddingTop) || 0 : 0;
      for (const cue of track.activeCues ?? [])
        if (cue instanceof VTTCue)
          cue.line = isRaised ? raisedLine(cue.text, height, (controls?.offsetHeight ?? 0) - shade) : "auto";
    };
    const stops = tracks.map((element) => {
      const isChosen = element.dataset.url === chosen;
      element.track.mode = isChosen ? "showing" : "disabled";
      const onCue = () => raise(element);
      if (isChosen) raise(element);
      element.track.addEventListener("cuechange", onCue);
      return () => element.track.removeEventListener("cuechange", onCue);
    });
    return () => {
      for (const stop of stops) stop();
    };
  }, [video, chosen, isRaised]);

  return captions.map(({ language: tag, url }) => (
    <track key={url} data-url={url} kind="subtitles" srcLang={tag} label={languageName(tag)} src={url} />
  ));
}
