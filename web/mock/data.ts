// Invented videos, channels and libraries. They match docs/design/mockups, so screenshots can be
// compared side by side. No real creator is named.
import type { File, Library, Media, Profile, Rule } from "../src/api/gen/api";
import type { ErrorClass, JobState, Kind } from "../src/api/gen/model";
import type { Drawing } from "./drawings.ts";

export const GB = 1e9;

export interface Video {
  key: string;
  drawing: Drawing;
  title: string;
  channel: string;
  seconds: number;
  /** Published this many days ago. */
  age: number;
  bytes: number;
  description?: string;
  kind?: Kind;
  site?: string;
}

export const VIDEOS: Video[] = [
  {
    key: "depot",
    drawing: "depot",
    title: "Full set at the Eastgate depot",
    channel: "Night Bus Sessions",
    seconds: 4328,
    age: 8,
    bytes: 6.2 * GB,
    description: "Recorded from the balcony. 14 chapters, English subtitles.",
  },
  {
    key: "soup",
    drawing: "soup",
    title: "Soup from the back of the fridge",
    channel: "Low Boil Kitchen",
    seconds: 860,
    age: 1,
    bytes: 0.4 * GB,
    description: "Whatever is left, in the order it should go in.",
  },
  {
    key: "wave",
    drawing: "otter",
    title: "Bean learns to wave",
    channel: "Otter & Bean",
    seconds: 422,
    age: 1,
    bytes: 0.2 * GB,
  },
  {
    key: "quiet",
    drawing: "kettle",
    title: "Why a kettle goes quiet before it boils",
    channel: "Kettle Physics",
    seconds: 705,
    age: 2,
    bytes: 0.3 * GB,
  },
  {
    key: "pass",
    drawing: "pass",
    title: "Over the pass before the snow",
    channel: "Gravel Almanac",
    seconds: 2331,
    age: 1,
    bytes: 1.7 * GB,
  },
  {
    key: "plane",
    drawing: "plane",
    title: "Tuning a flea-market plane",
    channel: "Marrow & Pine",
    seconds: 1336,
    age: 2,
    bytes: 0.8 * GB,
  },
  {
    key: "spare",
    drawing: "gravel",
    title: "Two days, one spare tube",
    channel: "Gravel Almanac",
    seconds: 2469,
    age: 3,
    bytes: 1.6 * GB,
  },
  {
    key: "river",
    drawing: "boat",
    title: "Who moved the river?",
    channel: "Otter & Bean",
    seconds: 408,
    age: 2,
    bytes: 0.2 * GB,
  },
  {
    key: "flours",
    drawing: "bread",
    title: "Four flours, one oven",
    channel: "Low Boil Kitchen",
    seconds: 1113,
    age: 2,
    bytes: 0.6 * GB,
  },
  {
    key: "dovetail",
    drawing: "dovetail",
    title: "Dovetails by hand, no jig",
    channel: "Marrow & Pine",
    seconds: 1804,
    age: 0,
    bytes: 1.3 * GB,
  },
  {
    key: "float",
    drawing: "boat",
    title: "The boat that would not float",
    channel: "Otter & Bean",
    seconds: 495,
    age: 0,
    bytes: 0.3 * GB,
  },
  {
    key: "harbour",
    drawing: "harbour",
    title: "Harbour, east wall, all day",
    channel: "Harbour Cam Nine",
    seconds: 0,
    age: 0,
    bytes: 0,
    kind: "live",
  },
  {
    key: "tram",
    drawing: "tram",
    title: "Last tram, whole route",
    channel: "Night Bus Sessions",
    seconds: 3120,
    age: 0,
    bytes: 2.1 * GB,
  },
  {
    key: "loaf",
    drawing: "bread",
    title: "A loaf for people with no time",
    channel: "Low Boil Kitchen",
    seconds: 640,
    age: 0,
    bytes: 0.3 * GB,
  },
  {
    key: "sneeze",
    drawing: "otter",
    title: "A very quiet sneeze",
    channel: "Otter & Bean",
    seconds: 390,
    age: 4,
    bytes: 0.2 * GB,
  },
  {
    key: "shoe",
    drawing: "boat",
    title: "Otter finds a left shoe",
    channel: "Otter & Bean",
    seconds: 461,
    age: 5,
    bytes: 0.2 * GB,
  },
  {
    key: "box",
    drawing: "dovetail",
    title: "A box with no lid",
    channel: "Marrow & Pine",
    seconds: 1502,
    age: 14,
    bytes: 0.9 * GB,
  },
  {
    key: "steam",
    drawing: "kettle",
    title: "Steam is not what you can see",
    channel: "Kettle Physics",
    seconds: 811,
    age: 6,
    bytes: 0.3 * GB,
  },
  {
    key: "reel",
    drawing: "depot",
    title: "Reel for an empty platform",
    channel: "Night Bus Sessions",
    seconds: 244,
    age: 30,
    bytes: 0.01 * GB,
    kind: "audio",
    site: "bandcamp.com",
  },
];

export const PROFILES: Profile[] = [
  {
    id: 1,
    name: "Up to 1080p",
    audio_only: false,
    max_height: 1080,
    sub_langs: ["en"],
    auto_subs: false,
    sponsorblock: true,
    extra_args: [],
  },
  {
    id: 2,
    name: "Best available",
    audio_only: false,
    max_height: 0,
    sub_langs: ["en"],
    auto_subs: false,
    sponsorblock: false,
    extra_args: [],
  },
  {
    id: 3,
    name: "Audio only",
    audio_only: true,
    max_height: 0,
    sub_langs: [],
    auto_subs: false,
    sponsorblock: false,
    extra_args: [],
  },
];

function library(id: number, name: string, folder: string, rest: Partial<Library>): Library {
  return {
    id,
    name,
    path: `/media/${folder}`,
    layout: "show",
    template: "",
    profile_id: 1,
    jellyfin_path: "",
    is_default: false,
    item_count: 0,
    size_bytes: 0,
    ...rest,
  };
}

export const LIBRARIES: Library[] = [
  library(1, "Kids", "kids", { item_count: 212, size_bytes: 96 * GB }),
  library(2, "Concerts", "concerts", { profile_id: 2, item_count: 41, size_bytes: 188 * GB }),
  library(3, "Live", "live", { layout: "video", item_count: 18, size_bytes: 74 * GB }),
  library(4, "Music", "music", { layout: "music", profile_id: 3, item_count: 330, size_bytes: 11 * GB }),
  library(5, "Channels", "channels", { is_default: true, item_count: 683, size_bytes: 402 * GB }),
];

export const RULES: Rule[] = [
  {
    id: 1,
    library_id: 1,
    match: {
      channels: [
        { id: "UC-otterbean", name: "Otter & Bean" },
        { id: "UC-kettlephysics", name: "Kettle Physics" },
      ],
    },
  },
  {
    id: 2,
    library_id: 2,
    match: {
      channels: [{ id: "UC-nightbussessions", name: "Night Bus Sessions" }],
      longer_than_seconds: 2400,
    },
  },
  { id: 3, library_id: 3, match: { kinds: ["live"] } },
  { id: 4, library_id: 4, match: { sites: ["bandcamp.com"] } },
];

/** What a new install has: docs/design/02, section 3. */
export const NEW_LIBRARIES: Library[] = [
  library(1, "Shows", "shows", {}),
  library(2, "Videos", "videos", { layout: "video", is_default: true }),
  library(3, "Music", "music", { layout: "music", profile_id: 3 }),
];

export const NEW_RULES: Rule[] = [
  { id: 1, library_id: 3, match: { kinds: ["audio"] } },
  { id: 2, library_id: 1, match: { sources: ["channel", "playlist"] } },
];

const DAY = 86_400_000;

export const channelID = (name: string) => `UC-${name.toLowerCase().replace(/[^a-z]/g, "")}`;

export function mediaOf(video: Video, now: number): Media {
  const site = video.site ?? "youtube.com";
  return {
    extractor: site.split(".")[0] ?? site,
    video_id: `MOCK-${video.key}`,
    url: `https://www.${site}/watch?v=MOCK-${video.key}`,
    site,
    title: video.title,
    description: video.description ?? "",
    channel: video.channel,
    channel_id: channelID(video.channel),
    duration_seconds: video.seconds,
    published_at: new Date(now - video.age * DAY).toISOString(),
    kind: video.kind ?? "video",
    live_status: video.kind === "live" ? "is_live" : "not_live",
    size_bytes: video.bytes,
    thumbnail: `/api/v1/thumbnails/${video.drawing}`,
  };
}

/** One job in trouble for each failure class, with the server's sentence and yt-dlp's words. */
export const FAILURES: {
  class: ErrorClass;
  state: JobState;
  video: string;
  error: string;
  detail: string;
}[] = [
  {
    class: "needs_login",
    state: "needs_user",
    video: "tram",
    error: "The site asks for a signed-in adult account. Add cookies for this site to continue.",
    detail:
      "ERROR: [youtube] MOCK-tram: Sign in to confirm your age. This video may be inappropriate for some users.",
  },
  {
    class: "unavailable",
    state: "needs_user",
    video: "loaf",
    error: "This is no longer available.",
    detail: "ERROR: [youtube] MOCK-loaf: Video unavailable. This video has been removed by the uploader",
  },
  {
    class: "members_only",
    state: "needs_user",
    video: "box",
    error: "Only paying members of this channel can watch this.",
    detail: "ERROR: [youtube] MOCK-box: Join this channel to get access to members-only content",
  },
  {
    class: "unsupported",
    state: "needs_user",
    video: "steam",
    error: "This video is copy-protected and cannot be downloaded.",
    detail: "ERROR: [mock] MOCK-steam: This video is DRM protected",
  },
  {
    class: "blocked",
    state: "needs_user",
    video: "shoe",
    error:
      "This address is on your local network, which dlish does not allow. Add it to the allowed networks if you trust it.",
    detail: "ERROR: [generic] Unable to download webpage: HTTP Error 470: blocked by dlish",
  },
  {
    class: "unknown",
    state: "needs_user",
    video: "sneeze",
    error: "[mock] MOCK-sneeze: something nobody has seen before",
    detail: "ERROR: [mock] MOCK-sneeze: something nobody has seen before",
  },
  {
    class: "network",
    state: "waiting",
    video: "pass",
    error: "The connection to the site failed.",
    detail: "ERROR: unable to download video data: The read operation timed out",
  },
  {
    class: "rate_limited",
    state: "waiting",
    video: "plane",
    error: "The site is limiting how much dlish may download. Waiting helps.",
    detail: "ERROR: [youtube] MOCK-plane: HTTP Error 429: Too Many Requests",
  },
  {
    class: "not_live_yet",
    state: "waiting",
    video: "harbour",
    error: "This stream has not started yet.",
    detail: "ERROR: [youtube] MOCK-harbour: This live event will begin in 3 hours.",
  },
];

export function filesOf(media: Media, folder: string, name: string): File[] {
  const base = `${folder}/${name.replace(/\.[^.]+$/, "")}`;
  return [
    {
      path: `${folder}/${name}`,
      kind: media.kind === "audio" ? "audio" : "video",
      size_bytes: media.size_bytes,
    },
    { path: `${base}.nfo`, kind: "nfo", size_bytes: 1200 },
    { path: `${base}.jpg`, kind: "thumbnail", size_bytes: 88_000 },
    { path: `${base}.info.json`, kind: "info", size_bytes: 41_000 },
  ];
}
