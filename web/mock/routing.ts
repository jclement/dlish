// A small stand-in for the server's routing and naming, close enough that the rules page, the tester
// and the preview behave as they will for real. The wording follows docs/design/03-ux.md.
import type { Decision, Destination, Library, Listing, Media, Rule, Verdict } from "../src/api/gen/api";

export interface Subject {
  media?: Media;
  listing?: Listing;
  channelID: string;
}

const KIND_TEXT: Record<string, string> = {
  video: "it is a video",
  live: "it is a live stream",
  audio: "it is audio only",
};
const SOURCE_TEXT: Record<string, string> = {
  one_off: "it is a one-off link",
  channel: "it comes from a channel",
  playlist: "it comes from a playlist",
};

function lengthText(seconds: number): string {
  const parts = [
    [Math.floor(seconds / 3600), "h"],
    [Math.floor((seconds % 3600) / 60), "min"],
    [seconds % 60, "s"],
  ] as const;
  return parts
    .filter(([amount]) => amount > 0)
    .map(([amount, unit]) => `${amount} ${unit}`)
    .join(" ");
}

function check(rule: Rule, subject: Subject): Omit<Verdict, "rule_id" | "library_id"> {
  const { media, listing } = subject;
  const {
    kinds,
    sources,
    sites,
    channels,
    playlists,
    url_contains,
    longer_than_seconds,
    shorter_than_seconds,
  } = rule.match;
  if (!media && (kinds || longer_than_seconds || shorter_than_seconds)) {
    return {
      outcome: "skipped",
      text: "Skipped. Kind and length are only checked for single videos, and a channel or playlist is filed as a whole.",
    };
  }
  const site = (media ?? listing)?.site ?? "";
  const channel = (media ?? listing)?.channel ?? "";
  const url = (media ?? listing)?.url ?? "";
  const source = listing?.source ?? "one_off";
  const playlist = listing?.source === "playlist" ? listing.title : "";
  const seconds = media?.duration_seconds ?? 0;
  const isNamed = (wanted: { id?: string; name: string }[], id: string, name: string) =>
    wanted.some((w) => (w.id ? w.id === id : w.name.toLowerCase() === name.toLowerCase()));

  const facts: [boolean, string][] = [];
  if (kinds) facts.push([kinds.includes(media?.kind ?? "video"), KIND_TEXT[media?.kind ?? ""] ?? ""]);
  if (sources) facts.push([sources.includes(source), SOURCE_TEXT[source] ?? ""]);
  if (sites) facts.push([sites.includes(site), `the site is ${site}`]);
  if (channels) facts.push([isNamed(channels, subject.channelID, channel), `the channel is ${channel}`]);
  if (playlists)
    facts.push([
      isNamed(playlists, "", playlist),
      playlist ? `the playlist is ${playlist}` : "it is not in a playlist",
    ]);
  if (url_contains)
    facts.push([
      url_contains.some((part) => url.toLowerCase().includes(part.toLowerCase())),
      `the link is ${url}`,
    ]);
  const long = seconds ? `it is ${lengthText(seconds)} long` : "the length is not known";
  if (longer_than_seconds) facts.push([seconds > longer_than_seconds, long]);
  if (shorter_than_seconds) facts.push([seconds > 0 && seconds < shorter_than_seconds, long]);

  const failed = facts.find(([ok]) => !ok);
  if (failed)
    return { outcome: "no", text: `No. ${failed[1].charAt(0).toUpperCase()}${failed[1].slice(1)}.` };
  return { outcome: "fits", text: `Fits: ${facts.map(([, text]) => text).join(" and ")}.` };
}

export function decide(rules: Rule[], subject: Subject, defaultLibrary: number): Decision {
  const decision: Decision = {
    library_id: defaultLibrary,
    overridden: false,
    text: "No rule fits, so it goes to the default library.",
    verdicts: [],
  };
  for (const rule of rules) {
    const said = decision.rule_id ? { outcome: "not_reached", text: "Not reached." } : check(rule, subject);
    if (said.outcome === "fits")
      Object.assign(decision, { rule_id: rule.id, library_id: rule.library_id, text: said.text });
    decision.verdicts.push({ rule_id: rule.id, library_id: rule.library_id, ...said });
  }
  return decision;
}

export function destinationOf(library: Library, media: Media): Destination {
  const day = (media.published_at ?? "2026-01-01").slice(0, 10);
  const year = day.slice(0, 4);
  const { title, channel, video_id: id } = media;
  const extension = media.kind === "audio" ? "opus" : "mkv";
  switch (library.layout) {
    case "show":
      return {
        root: library.path,
        folders: [`${channel} [${media.channel_id}]`, `Season ${year}`],
        file_name: `${channel} - S${year}E${day.slice(5).replace("-", "")}01 - ${title} [${id}].${extension}`,
      };
    case "music":
    case "music_video":
      return { root: library.path, folders: [channel], file_name: `${title} [${id}].${extension}` };
    case "plain":
      return { root: library.path, folders: [], file_name: `${title} [${id}].${extension}` };
    default:
      return { root: library.path, folders: [channel], file_name: `${day} - ${title} [${id}].${extension}` };
  }
}
