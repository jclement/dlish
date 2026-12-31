// A pretend dlish server: the contract in docs/api.md over data in memory. It speaks web-standard
// Request and Response, so the Vite plugin serves it to a browser and unit tests call it directly.
//
// Each world is separate, and a scenario decides how it starts. Single links fail on purpose when
// they carry ?fail=<error class>, as in https://video.example/x?fail=needs_login.
import type {
  AddedShow,
  AddRequest,
  AddShowRequest,
  AskedSubtitles,
  Cookies,
  Credentials,
  DeletedItem,
  DeletePlan,
  DeletePreview,
  DeleteRequest,
  DeleteScope,
  Event,
  Hold,
  ImportChoice,
  ImportStatus,
  Item,
  Job,
  KeepPreview,
  KeepRequest,
  Library,
  Listing,
  ListingEntry,
  Lookup,
  LookupRequest,
  MovePlan,
  MoveRequest,
  MoveScope,
  NotificationChange,
  Pick,
  PickCount,
  PlannedVideo,
  PreviewRequest,
  Profile,
  Rule,
  RuleOrder,
  Settings,
  ShownVideo,
  Skip,
  Status,
  Subscription,
  SubscriptionChange,
  SubtitlesRequest,
} from "../src/api/gen/api";
import {
  channelID,
  FAILURES,
  filesOf,
  GB,
  LIBRARIES,
  mediaOf,
  NEW_LIBRARIES,
  NEW_RULES,
  PROFILES,
  RULES,
  VIDEOS,
  type Video,
} from "./data.ts";
import { DRAWINGS, type Drawing } from "./drawings.ts";
import { decide, destinationOf, type Subject } from "./routing.ts";
import { Watching } from "./watch.ts";

export const SCENARIOS = {
  "one-group": "One video group",
  "many-groups": "Twenty groups including long and right-to-left names",
  normal: "Two downloads, two videos that need someone",
  "first-run": "No account yet",
  "signed-out": "An account, but no session. The password is “password”",
  empty: "Signed in to a new install",
  "earlier-copy": "A replacement download was cancelled while the earlier copy was still on disk",
  failures: "One video for every failure class",
  full: "The disk is full",
  stale: "yt-dlp is old and six downloads failed",
  paused: "Downloads are paused",
  unmounted: "The disk of one library is missing, and the last yt-dlp update was rolled back",
  "sign-in": "One site refuses the videos of a subscription until someone signs in",
  broken: "Every request after sign-in fails",
} as const;

export type Scenario = keyof typeof SCENARIOS;

class Failure extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly extra: {
      class?: string;
      detail?: string;
      keep?: KeepPreview;
      delete?: DeletePlan;
      move?: MovePlan;
    } = {},
  ) {
    super(message);
  }
}

const notFound = (what: string) => new Failure(404, "NOT_FOUND", `That ${what} is not there any more.`);
const invalid = (message: string) => new Failure(400, "VALIDATION_ERROR", message);

/** What a lookup says for each class, beyond the classes a stored job can have. */
const LOOKUP_WORDS: Record<string, [string, string]> = {
  unsupported: ["There is no video on this page that dlish can download.", "ERROR: Unsupported URL: "],
  extractor: [
    "The site has changed in a way this version of yt-dlp does not understand.",
    "ERROR: [youtube] Unable to extract player response",
  ],
  disk_full: ["The disk is full.", "ERROR: [Errno 28] No space left on device"],
  cancelled: ["The lookup was cancelled.", ""],
};

const MINUTE = 60_000;
const HELD_UNTIL_SIGN_IN = 57;
const NO_SKIP: Skip = {
  shorts: false,
  replays: false,
  members_only: false,
  words: [],
  shorter_than_seconds: 0,
  longer_than_seconds: 0,
};

const jobPlace = (site: string) => ({ kind: "download", site, behind: false, noted: false });
const ENTRIES_SHOWN = 20;

/** A subscription without what is counted when it is asked for. */
type Show = Omit<Subscription, "latest" | "item_count" | "waiting_count" | "new_count" | "size_bytes">;

interface Found {
  subject: Subject;
  video?: Video;
}

/** Whether an answer names a video as the question did. */
const isIn = (shown: ShownVideo[], video: PlannedVideo) =>
  shown.some((one) => one.item_id === video.item_id && one.key === video.key);

const NONE_LEFT = { kept: 0, unseen: 0, listed: 0, stopped: 0, stuck: 0 };

/** Whether a video is still to be downloaded. One on disk can have a job too, for its subtitles. */
const isAwaited = ({ job, state }: Item) => Boolean(job) && state !== "have";

export class World {
  private readonly items = new Map<number, Item>();
  private readonly lookups = new Map<string, Found>();
  private readonly watching = new Watching(() =>
    [...this.items.values()].filter((item) => item.state === "have"),
  );
  private readonly listeners = new Set<(event: Event) => void>();
  private libraries: Library[];
  private rules: Rule[];
  private profiles: Profile[] = structuredClone(PROFILES);
  private cookies: Cookies[] = [];
  private notifications = { saved: false, format: "json", problems: true, videos: false };
  private settings: Settings = {
    ytdlp_channel: "nightly",
    auto_update: true,
    max_downloads: 3,
    allowed_lan: [],
  };
  private status: Status;
  private username: string | undefined = "sam";
  private signedIn = true;
  private shows: Show[] = [];
  private lastID = 100;

  constructor(
    readonly scenario: Scenario = "normal",
    private readonly now = () => Date.now(),
  ) {
    const isNew = scenario === "first-run" || scenario === "empty";
    this.libraries = structuredClone(isNew ? NEW_LIBRARIES : LIBRARIES);
    this.rules = structuredClone(isNew ? NEW_RULES : RULES);
    this.status = {
      version: "0.1.0",
      paused: scenario === "paused",
      ytdlp: { current: this.versionFrom(1), channel: "nightly", pinned: false, updating: false },
      libraries: [],
    };
    if (scenario === "first-run") this.username = undefined;
    if (scenario === "first-run" || scenario === "signed-out") this.signedIn = false;
    if (!isNew) this.fill();
    this.watching.singles = scenario === "one-group";
    this.watching.begin();
    if (scenario === "one-group" || scenario === "many-groups") this.watching.saveGroup("Weekend");
    if (scenario === "many-groups") {
      this.watching.saveGroup("مشاهدة لاحقًا");
      this.watching.saveGroup(`${"Mountain walks ".repeat(4).trimEnd()}!`);
      for (let i = 4; i <= 20; i++) this.watching.saveGroup(`Group ${i}`);
    }
    this.refreshHealth();
  }

  /** yt-dlp versions are dates. */
  private versionFrom(daysAgo: number): string {
    return new Date(this.now() - daysAgo * 1440 * MINUTE).toISOString().slice(0, 10).replaceAll("-", ".");
  }

  private fill() {
    const minutes = [30, 95, 140, 200, 260, 1500, 1560, 1600, 1700];
    VIDEOS.slice(0, minutes.length).forEach((video, index) => {
      this.put(video, "have", minutes[index] ?? 0);
    });
    if (this.scenario === "earlier-copy") {
      const earlier = this.put(this.videoNamed("float"), "have", 5);
      earlier.state = "wanted";
      this.follow("Otter & Bean", 1, {});
      return;
    }
    if (this.scenario === "failures") {
      for (const failure of FAILURES)
        this.fail(failure.video, failure.class, failure.state, failure.error, failure.detail);
      return;
    }
    if (this.scenario === "stale") {
      this.settings.auto_update = false;
      this.status.ytdlp.current = this.versionFrom(41);
      const [error, detail] = LOOKUP_WORDS.extractor as [string, string];
      for (const key of ["dovetail", "float", "tram", "sneeze", "shoe", "box"])
        this.fail(key, "extractor", "needs_user", error, detail);
      return;
    }
    if (this.scenario === "full") {
      for (const key of ["dovetail", "float"])
        this.fail(
          key,
          "disk_full",
          "needs_user",
          "The disk is full.",
          "ERROR: [Errno 28] No space left on device",
        );
      return;
    }
    if (this.scenario === "sign-in") {
      const [refusal] = FAILURES;
      for (const key of ["tram", "sneeze", "shoe"])
        this.fail(key, "needs_login", "needs_user", refusal?.error ?? "", refusal?.detail ?? "");
      this.follow("Otter & Bean", 1, { login_site: "youtube.com", members_count: 3 });
      return;
    }
    const active = this.scenario === "paused" ? "queued" : "running";
    this.start("dovetail", active, 62);
    this.start("float", active, 18);
    if (this.scenario !== "paused") this.start("harbour", "running", 1);
    else
      this.put(this.videoNamed("harbour"), "wanted", 5, {
        state: "waiting",
        kind: "recording",
        recorded_bytes: 123000000,
        error_class: "network",
        error: "The connection stopped.",
      });
    for (const key of ["steam", "sneeze", "shoe", "box"]) this.start(key, "queued");
    const isAway = this.scenario === "unmounted";
    if (isAway) this.start("tram", "queued"); // for the library that is away
    if (isAway)
      this.status.ytdlp.problem =
        "The newest version could not download a test video, so dlish went back to the one before it.";
    this.follow("Otter & Bean", 1, {
      skip: { ...NO_SKIP, shorts: true, members_only: true },
      left_out: { members: 2, skipped: 14, no_room: 0 },
    });
    this.follow("Kettle Physics", 1, { problem: "The site had a problem or could not be reached." });
    this.follow("Gravel Almanac", 5, { paused: true });
    for (const failure of FAILURES.slice(isAway ? 1 : 0, 2))
      this.fail(failure.video, failure.class, failure.state, failure.error, failure.detail);
  }

  private refreshHealth() {
    this.status.libraries = this.libraries.map((library) => ({
      library_id: library.id,
      free_bytes: (this.scenario === "full" ? 1.1 : 812) * GB,
      total_bytes: 4000 * GB,
      ...(this.scenario === "unmounted" && library.name === "Concerts"
        ? {
            problem:
              "The library's .dlish-library file is missing, so its disk may not be mounted. dlish changes nothing there until it is back.",
          }
        : {}),
    }));
  }

  // ---- Items ----

  private put(video: Video, state: string, minutesAgo: number, job?: Partial<Job>): Item {
    const id = ++this.lastID;
    const media = mediaOf(video, this.now());
    const decision = decide(this.rules, { media, channelID: media.channel_id }, this.defaultLibrary().id);
    const place = destinationOf(this.library(decision.library_id), media);
    const item: Item = {
      id,
      media,
      state,
      library_id: decision.library_id,
      route_reason: decision.text,
      added_at: new Date(this.now() - minutesAgo * MINUTE).toISOString(),
      files:
        state === "have" ? filesOf(media, [place.root, ...place.folders].join("/"), place.file_name) : [],
      ...(job
        ? {
            job: { id: id + 1000, item_id: id, state: "queued", attempt: 1, ...jobPlace(media.site), ...job },
          }
        : {}),
    };
    if (media.live_status === "is_live" && item.job?.progress) {
      item.job.kind = "recording";
      item.job.progress.stage = "recording";
      item.job.progress.elapsed_seconds = 300;
      item.job.progress.live_seconds = 900;
    }
    this.items.set(id, item);
    return item;
  }

  private videoNamed(key: string): Video {
    const video = VIDEOS.find((candidate) => candidate.key === key);
    if (!video) throw new Error(`no mock video called ${key}`);
    return video;
  }

  private start(key: string, state: string, percent?: number) {
    const video = this.videoNamed(key);
    this.put(video, "wanted", 5, {
      state,
      ...(percent === undefined ? {} : { progress: progressAt(video.bytes, percent) }),
    });
  }

  private fail(key: string, errorClass: string, state: string, error: string, detail: string) {
    const isWaiting = state === "waiting";
    this.put(this.videoNamed(key), "wanted", 20, {
      state,
      error_class: errorClass,
      error,
      detail,
      attempt: 2,
      ...(isWaiting ? { run_after: new Date(this.now() + 47 * MINUTE).toISOString() } : {}),
    });
  }

  /** Every unfinished job, oldest first. */
  private unfinished(...states: string[]): Item[] {
    return [...this.items.values()].filter((item) => item.job && states.includes(item.job.state));
  }

  private problemOf(item: Item): string | undefined {
    return this.status.libraries.find(({ library_id: id }) => id === item.library_id)?.problem;
  }

  private holds(): Hold[] {
    const holds: Hold[] = this.shows.flatMap(({ login_site: site }) =>
      site ? [{ count: HELD_UNTIL_SIGN_IN, site }] : [],
    );
    for (const { library_id: id, problem } of this.status.libraries) {
      const count = this.unfinished("queued").filter((item) => item.library_id === id).length;
      if (problem && count) holds.push({ count, library_id: id, problem });
    }
    return holds;
  }

  private home() {
    const arrived = [...this.items.values()].filter((item) => item.state === "have");
    arrived.sort((a, b) => b.added_at.localeCompare(a.added_at));
    return {
      needs_you: this.unfinished("needs_user"),
      downloading: this.unfinished("running"),
      waiting: this.unfinished("queued", "waiting"),
      queued_count: this.unfinished("queued").length,
      holds: this.holds(),
      arrived,
    };
  }

  /** Moves every download on by one step. The plugin calls this each second; tests call it by hand. */
  tick() {
    this.deleteNext();
    const move = this.moves.shift();
    if (move && this.status.moving) {
      const item = this.items.get(move.id);
      if (item) {
        item.files = filesOf(
          item.media,
          move.to.slice(0, move.to.lastIndexOf("/")),
          move.to.slice(move.to.lastIndexOf("/") + 1),
        );
        item.library_id = move.library;
        this.send({ type: "item", item });
      }
      this.status.moving.waiting--;
      this.status.moving.moved++;
      this.statusChanged();
    }
    if (this.status.paused) return;
    for (const item of this.unfinished("running")) {
      const progress = item.job?.progress;
      if (!item.job || !progress) continue;
      if (item.job.kind === "subtitles") {
        this.finishSubtitles(item);
        continue;
      }
      if (item.job.kind === "recording") {
        progress.downloaded_bytes += 3e6;
        progress.elapsed_seconds = (progress.elapsed_seconds ?? 0) + 1;
      } else if (progress.percent >= 100) this.finish(item);
      else item.job.progress = progressAt(item.media.size_bytes, Math.min(100, progress.percent + 1.5));
      this.send({ type: "item", item });
    }
    const next = this.unfinished("queued").find((item) => !this.problemOf(item));
    if (next?.job && this.unfinished("running").length < this.settings.max_downloads) {
      next.job.state = "running";
      next.job.progress = progressAt(next.media.size_bytes, 0);
      if (next.job.kind === "subtitles") next.job.progress.stage = "subtitles";
      this.send({ type: "item", item: next });
    }
  }

  private finish(item: Item) {
    const place = destinationOf(this.library(item.library_id), item.media);
    item.state = "have";
    item.files = filesOf(item.media, [place.root, ...place.folders].join("/"), place.file_name);
    delete item.job;
  }

  // ---- Subtitles ----

  /** Tests name a video here that lacks subtitles which dlish asked for. */
  setSpeechless(id: number, missing: { no_subtitles?: string[]; lost_subtitles?: string[] }) {
    const item = this.items.get(id) ?? fail(notFound("video"));
    Object.assign(item, missing);
    this.send({ type: "item", item });
  }

  private askSubtitles(item: Item, { languages }: SubtitlesRequest): Item {
    if (!languages.length) throw invalid("Choose at least one language, such as en.");
    const place = { ...jobPlace(item.media.site), kind: "subtitles" };
    item.job = { id: ++this.lastID, item_id: item.id, state: "queued", attempt: 0, ...place };
    this.send({ type: "item", item });
    return item;
  }

  private askAllSubtitles(items: Item[], wishes: SubtitlesRequest): AskedSubtitles {
    const bare = items.filter(
      (item) =>
        item.state === "have" &&
        !item.job &&
        (item.lost_subtitles || !item.files.some(({ kind }) => kind === "subtitle")),
    );
    const fresh = bare.filter((item) => !item.no_subtitles);
    for (const item of fresh) this.askSubtitles(item, wishes);
    return { queued_count: fresh.length, known_count: bare.length - fresh.length };
  }

  private finishSubtitles(item: Item) {
    delete item.job;
    delete item.lost_subtitles;
    const path = item.files[0]?.path.replace(/\.[^.]+$/, ".en.srt") ?? "";
    item.files = [...item.files, { path, kind: "subtitle", size_bytes: 24_000 }];
    this.send({ type: "item", item });
  }

  // ---- Events ----

  subscribe(listener: (event: Event) => void): () => void {
    this.listeners.add(listener);
    listener({ type: "resync" });
    return () => this.listeners.delete(listener);
  }

  get isWatched() {
    return this.listeners.size > 0;
  }

  private send(event: Event) {
    for (const listener of this.listeners) listener(structuredClone(event));
  }

  private statusChanged(): Status {
    this.refreshHealth();
    this.send({ type: "status", status: this.status });
    return this.status;
  }

  // ---- Lookups ----

  private library(id: number): Library {
    const library = this.libraries.find((candidate) => candidate.id === id);
    if (!library) throw notFound("library");
    return library;
  }

  private defaultLibrary(): Library {
    return this.libraries.find((library) => library.is_default) ?? (this.libraries[0] as Library);
  }

  private find(url: string): Found {
    let link: URL;
    try {
      link = new URL(url);
    } catch {
      throw invalid("That is not a link. Copy the whole address, starting with https.");
    }
    const fail = link.searchParams.get("fail");
    if (fail) {
      const known = FAILURES.find((failure) => failure.class === fail);
      const [message, detail] = LOOKUP_WORDS[fail] ?? (known ? [known.error, known.detail] : [fail, fail]);
      throw new Failure(422, "LOOKUP_FAILED", message, {
        class: fail,
        detail: fail === "unsupported" ? detail + url : detail,
      });
    }
    const site = link.hostname.replace(/^www\./, "");
    if (/list=|\/@|\/channel\//.test(url)) {
      return { subject: { listing: listingAt(url, site), channelID: channelID("Otter & Bean") } };
    }
    const key = link.searchParams.get("v")?.replace("MOCK-", "");
    const video = VIDEOS.find((candidate) => candidate.key === key?.replace(/-\d+$/, "")) ?? {
      ...this.videoNamed("depot"),
      key: key ?? "depot",
      site,
    };
    const media = mediaOf(video, this.now());
    if (key === "broadcast") Object.assign(media, { kind: "live", live_status: "is_live" });
    if (key === "scheduled")
      Object.assign(media, {
        kind: "live",
        live_status: "is_upcoming",
        starts_at: new Date(this.now() + 60 * MINUTE).toISOString(),
      });
    return { video, subject: { media, channelID: media.channel_id } };
  }

  private answer(id: string, found: Found, libraryID = 0): Lookup {
    const { media, listing } = found.subject;
    const decision = decide(this.rules, found.subject, this.defaultLibrary().id);
    if (libraryID)
      Object.assign(decision, {
        library_id: libraryID,
        rule_id: 0,
        overridden: true,
        text: "You chose this library.",
      });
    const existing = media && [...this.items.values()].find((item) => item.media.video_id === media.video_id);
    return {
      id,
      recording: this.unfinished("running").some((item) => item.job?.kind === "recording"),
      decision,
      ...(media ? { media, destination: destinationOf(this.library(decision.library_id), media) } : {}),
      ...(listing
        ? {
            listing: { ...this.listed(found), entries: this.listed(found).entries.slice(0, ENTRIES_SHOWN) },
            destination: this.example(found, decision.library_id),
          }
        : {}),
      ...(existing ? { existing } : {}),
    };
  }

  /** Where the first video of a listing would go. */
  private example(found: Found, libraryID: number) {
    const listing = found.subject.listing ?? fail(notFound("lookup"));
    const media = { ...mediaOf(this.videoNamed("wave"), this.now()), title: listing.entries[0]?.title ?? "" };
    if (listing.source === "playlist") media.channel = listing.title;
    return destinationOf(this.library(libraryID), media);
  }

  private add(request: AddRequest): Item {
    const found = this.lookups.get(request.lookup_id);
    if (!found) throw notFound("lookup");
    const { media } = found.subject;
    if (!media || !found.video) throw invalid("Downloading lists is coming next.");
    const { existing, decision } = this.answer("", found, request.library_id);
    if (existing?.job?.behind) {
      existing.job.behind = false;
      this.send({ type: "item", item: existing });
      return existing;
    }
    if (existing?.is_doomed) {
      this.doomed = this.doomed.filter((item) => item !== existing);
      delete existing.is_doomed;
      if (this.status.deleting) {
        this.status.deleting.total--;
        this.status.deleting.waiting--;
      }
      this.endDeletion();
      this.send({ type: "item", item: existing });
      return existing;
    }
    if (existing && (existing.state === "have" || existing.job || !request.again))
      throw new Failure(409, "CONFLICT", "You already have this video.");
    const item = this.put(found.video, "wanted", 0, {
      state: this.status.paused ? "queued" : "running",
      progress: progressAt(media.size_bytes, 0),
    });
    item.media = media;
    if (request.record && item.job?.progress) {
      item.job.kind = "recording";
      item.job.progress = { ...progressAt(0, 0), stage: "recording", elapsed_seconds: 30 };
    }
    item.library_id = decision.library_id;
    item.route_reason = decision.text;
    if (existing) this.items.delete(existing.id);
    this.send({ type: "item", item });
    return item;
  }

  // ---- Shows ----

  private follow(title: string, libraryID: number, rest: Partial<Show>): Show {
    const show: Show = {
      id: ++this.lastID,
      title,
      source: "channel",
      site: "youtube.com",
      url: `https://www.youtube.com/channel/${channelID(title)}`,
      library_id: libraryID,
      profile_id: 0,
      paused: false,
      checking: false,
      checked_at: new Date(this.now() - 20 * MINUTE).toISOString(),
      every_hours: 1,
      members_count: 0,
      left_out: { members: 0, skipped: 0, no_room: 0 },
      skip: NO_SKIP,
      keep_last: 0,
      keep_days: 0,
      delete_unwatched: false,
      unclear_count: 0,
      ...rest,
    };
    this.shows.push(show);
    return show;
  }

  private subscription(show: Show, latest: number): Subscription {
    const items = [...this.items.values()]
      .filter(
        (item) =>
          item.media.channel === show.title ||
          (item.media.channel === "Otter & Bean" && show.title === "River stories"),
      )
      .reverse();
    const have = items.filter((item) => item.state === "have");
    return {
      ...show,
      watch: this.watching.placeOf(have[0]),
      latest: items.slice(0, latest),
      item_count: have.length,
      waiting_count: items.filter((item) => item.job).length,
      new_count: have.filter((item) => Date.parse(item.added_at) > this.now() - 1440 * MINUTE).length,
      size_bytes: have.reduce((sum, item) => sum + item.media.size_bytes, 0),
    };
  }

  private known(entry: ListingEntry): ListingEntry {
    const item = [...this.items.values()].find((candidate) => candidate.media.url === entry.url);
    if (!item) return entry;
    return { ...entry, known: item.state === "have" ? "have" : item.job ? "queued" : "removed" };
  }

  private listed(found: Found): Listing {
    const listing = found.subject.listing ?? fail(invalid("This is one video, not a list."));
    const subscription = this.shows.find((show) => show.title === listing.title);
    return {
      ...listing,
      entries: listing.entries.map((entry) => this.known(entry)),
      ...(subscription ? { subscription_id: subscription.id } : {}),
    };
  }

  private picked(
    listing: Listing,
    pick: Pick,
    skip = NO_SKIP,
  ): { wanted: ListingEntry[]; counts: PickCount } {
    const chosen = {
      all: listing.entries,
      newest: listing.entries.slice(0, pick.newest),
      since: pick.since ? listing.entries.slice(0, 8) : [],
      chosen: listing.entries.filter((entry) => pick.entries?.includes(entry.index)),
      none: [],
    }[pick.what];
    if (!chosen) throw invalid("Choose which videos to download.");
    const isSkipped = ({ title, duration_seconds: length }: ListingEntry) =>
      skip.words.some((word) => title.toLowerCase().includes(word.toLowerCase())) ||
      length < skip.shorter_than_seconds ||
      (skip.longer_than_seconds > 0 && length > skip.longer_than_seconds);
    const kept = chosen.filter((entry) => !isSkipped(entry));
    const those = (known?: string) => kept.filter((entry) => entry.known === known);
    const wanted = kept.filter(({ known }) => !known || (known === "removed" && pick.again));
    return {
      wanted,
      counts: {
        new: wanted.length,
        is_limit: pick.what === "since",
        have: those("have").length,
        queued: those("queued").length,
        removed: pick.again ? 0 : those("removed").length,
        skipped: chosen.length - kept.length,
      },
    };
  }

  private addShow(request: AddShowRequest): AddedShow {
    const found = this.lookups.get(request.lookup_id) ?? fail(notFound("lookup"));
    const listing = this.listed(found);
    const { decision } = this.answer("", found, request.library_id);
    const { wanted, counts } = this.picked(listing, request.pick, request.skip);
    for (const entry of wanted) {
      for (const [id, old] of this.items) if (old.media.url === entry.url) this.items.delete(id);
      const key = new URL(entry.url).searchParams.get("v")?.replace("MOCK-", "") ?? "";
      const item = this.put(
        { ...this.videoNamed(key.replace(/-\d+$/, "")), key, title: entry.title },
        "wanted",
        0,
        { state: "queued", behind: true },
      );
      item.library_id = decision.library_id;
    }
    const show = request.subscribe
      ? this.follow(listing.title, decision.library_id, {
          source: listing.source,
          url: listing.url,
          profile_id: request.profile_id ?? 0,
          skip: request.skip ?? NO_SKIP,
          checked_at: new Date(this.now()).toISOString(),
          every_hours: listing.source === "channel" ? 1 : 6,
        })
      : undefined;
    this.send({ type: "resync" });
    return { counts, ...(show ? { subscription_id: show.id } : {}) };
  }

  private async changeShow(method: string, id: number, request: Request) {
    const show =
      this.shows.find((candidate) => candidate.id === id) ??
      fail(new Failure(404, "NOT_FOUND", "You are not subscribed to this any more."));
    if (method === "DELETE") {
      this.shows = this.shows.filter((other) => other !== show);
      this.send({ type: "subscriptions" });
      return { data: null };
    }
    if (request.url.endsWith("/keep-preview"))
      return { data: this.keepPreview(show, (await request.json()) as KeepRequest) };
    if (method === "PUT") {
      const { keep, agreed = [], ...change } = (await request.json()) as SubscriptionChange;
      const next = { ...show, ...change, ...keep };
      if (keep || (show.paused && !next.paused)) {
        const comes = this.keepPreview(show, next);
        if (comes.videos.some((video) => !agreed.includes(video.item_id)))
          throw new Failure(409, "CONFLICT", "This would delete videos that you have not agreed to.", {
            keep: comes,
          });
        if (!next.paused) for (const item of this.beyond(show, next)) this.bury(item);
      }
      Object.assign(show, next, { unclear_count: this.keepPreview(show, next).unclear_count });
    }
    if (method === "POST") {
      show.checked_at = new Date(this.now()).toISOString();
      delete show.problem;
    }
    if (method !== "GET") this.send({ type: "subscriptions" });
    return { data: this.subscription(show, 20) };
  }

  /** Its videos beyond the newest few. Ages do not matter here. */
  private beyond(show: Show, { keep_last: last, delete_unwatched: all }: KeepRequest): Item[] {
    const have = this.have(show).filter((i) => !this.watching.archived(i));
    return last && !this.isUnordered
      ? have.slice(last).filter((item) => all || this.watching.isWatched(item))
      : [];
  }

  private have(show: Show): Item[] {
    return this.subscription(show, Number.POSITIVE_INFINITY).latest.filter((item) => item.state === "have");
  }

  /** Tests say here that nothing tells which videos are the newest. */
  isUnordered = false;

  private keepPreview(show: Show, change: KeepRequest): KeepPreview {
    const wanted = { ...show, ...change };
    const items = this.beyond(show, wanted);
    const have = this.have(show).length;
    return {
      size_bytes: items.reduce((sum, item) => sum + item.media.size_bytes, 0),
      videos: items.map(({ id, media }) => ({
        item_id: id,
        title: media.title,
        published_at: media.published_at,
      })),
      unclear_count: this.isUnordered && wanted.keep_last && have > wanted.keep_last ? have : 0,
    };
  }

  private bury(item: Item) {
    item.state = "deleted";
    item.files = [];
    this.watching.forget(item);
    this.send({ type: "item", item });
  }

  /** Tests put files here that someone changed or moved, by their path. */
  readonly changed = new Set<string>();
  readonly moved = new Set<string>();
  /** Tests say here that files cannot be deleted. */
  isStuck = false;

  private deletePreview(id: number): DeletePreview {
    const files = (this.items.get(id) ?? fail(notFound("video"))).files;
    const isThere = files.filter((file) => !this.moved.has(file.path));
    return {
      goes: isThere.filter((file) => !this.changed.has(file.path)),
      stays: isThere.filter((file) => this.changed.has(file.path)),
      missing: files.filter((file) => this.moved.has(file.path)),
      is_unsure: false,
    };
  }

  private takeOff(id: number): Item {
    const { goes, stays } = this.deletePreview(id);
    const item = this.items.get(id) ?? fail(notFound("video"));
    if (goes.length + stays.length)
      throw new Failure(409, "CONFLICT", "Some of this video's files are there after all, so it stays.");
    item.state = "missing";
    this.watching.forget(item);
    this.send({ type: "item", item });
    return item;
  }

  private remove(id: number): DeletedItem {
    const item = this.items.get(id) ?? fail(notFound("video"));
    const problem = this.problemOf(item);
    if (problem) throw new Failure(409, "CONFLICT", `${problem} Nothing was deleted.`);
    const { files } = item;
    this.bury(item);
    if (!this.isStuck) return { item, left: [] };
    item.files = files;
    return { item, left: [], problem: "Permission denied. dlish tries again by itself." };
  }

  // ---- Deleting many ----

  /** Tests put videos here that someone added by their own link. */
  readonly pasted = new Set<number>();
  /** What someone agreed to and is not gone yet. */
  private doomed: Item[] = [];

  private subscriptionAt(item: Item | undefined): Show | undefined {
    return this.shows.find((show) => show.title === item?.media.channel);
  }

  /** What a request covers, and the subscriptions that end. */
  private covered({ item_ids: ids = [], subscription_ids: whole = [], shows: places = [] }: DeleteScope) {
    const placed = places.flatMap((place) => this.watching.ofShow(place));
    const ending = this.shows.filter(
      (show) => whole.includes(show.id) || placed.some((item) => this.subscriptionAt(item) === show),
    );
    const items = new Set([
      ...ids.flatMap((id) => this.items.get(id) ?? []),
      ...placed,
      ...ending.flatMap((show) => this.subscription(show, Number.POSITIVE_INFINITY).latest),
    ]);
    return {
      ending,
      picked: ids,
      items: [...items].filter(
        (item) =>
          item.job ||
          item.state === "have" ||
          item.state === "missing" ||
          (item.state === "wanted" && item.files.length > 0),
      ),
    };
  }

  importChoice?: ImportChoice;
  private imported?: ImportStatus;
  private moves: Array<{ id: number; to: string; library: number }> = [];
  private movePlan(scope: MoveScope) {
    const items = scope.selection
      ? this.covered(scope.selection).items
      : [...this.items.values()].filter((i) => i.library_id === scope.library_id);
    const plan: MovePlan = { videos: [], stay: 0, token: "" };
    const work: typeof this.moves = [];
    for (const item of items) {
      if (item.state !== "have") continue;
      const media = item.media;
      const library =
        scope.target ||
        (scope.rules
          ? decide(this.rules, { media, channelID: media.channel_id }, this.defaultLibrary().id).library_id
          : item.library_id);
      const dest = destinationOf(this.library(library), media);
      const to = [dest.root, ...dest.folders, dest.file_name].join("/");
      const from = item.files[0]?.path ?? "";
      if (to === from) {
        plan.stay++;
        continue;
      }
      const why = item.job || item.is_doomed ? "This video is busy." : "";
      const files = [`${from} → ${to}`];
      if (scope.selection?.subscription_ids?.length)
        files.push(`Move poster.jpg and tvshow.nfo to ${dest.root}`);
      plan.videos.push({
        id: item.id,
        title: media.title,
        from,
        to: why ? "" : to,
        why,
        files,
        removes: library !== item.library_id,
      });
      if (!why) work.push({ id: item.id, to, library });
    }
    plan.token = JSON.stringify(plan);
    return { plan, work };
  }

  private deletePlan(scope: DeleteScope): DeletePlan {
    const { items, ending, picked } = this.covered(scope);
    if (!items.length && !ending.length)
      throw new Failure(409, "CONFLICT", "There is nothing to delete here any more.");
    const problem = items.map((item) => this.problemOf(item)).find(Boolean);
    if (problem) throw new Failure(409, "CONFLICT", `${problem} Nothing was deleted.`);
    const plan: DeletePlan = {
      size_bytes: 0,
      goes: [],
      choose: [],
      stays: [],
      left_files: [],
      show_files: ending.length
        ? ["tvshow.nfo", "poster.jpg"].map((name) => ({
            path: `/media/${ending[0]?.title}/${name}`,
            goes: true,
          }))
        : [],
      subscriptions: ending.map((show) => show.title),
      is_unsure: false,
    };
    for (const item of items) {
      const video: PlannedVideo = {
        item_id: item.id,
        key: `${item.media.extractor} ${item.media.video_id}`,
        has_files: !isAwaited(item) && item.files.length > 0,
        title: item.media.title,
        published_at: item.media.published_at,
        size_bytes: isAwaited(item) ? 0 : item.media.size_bytes,
        is_waiting: isAwaited(item),
        wanted_by: this.shows
          .filter((show) => !ending.includes(show) && show !== this.subscriptionAt(item))
          .filter((show) => this.subscription(show, Number.POSITIVE_INFINITY).latest.includes(item))
          .map((show) => show.title),
        archived: this.watching.archived(item),
        is_asked: this.pasted.has(item.id) && !picked.includes(item.id),
      };
      const [file] = item.files;
      if (file && this.changed.has(file.path)) plan.stays.push({ ...video, why: "changed" });
      else if (file && this.moved.has(file.path)) plan.stays.push({ ...video, why: "missing" });
      else if (video.archived || video.wanted_by.length || video.is_asked) plan.choose.push(video);
      else plan.goes.push(video);
    }
    plan.size_bytes = plan.goes.reduce((sum, video) => sum + video.size_bytes, 0);
    return plan;
  }

  private startDeletion({ scope, agreed }: DeleteRequest): Status {
    const plan = this.deletePlan(scope);
    const stays = [...plan.stays, ...plan.choose].filter((video) => !isIn(agreed.ticked, video));
    if (
      plan.goes.some((video) => !isIn(agreed.goes, video)) ||
      stays.some((video) => !isIn(agreed.stays, video))
    )
      throw new Failure(409, "CONFLICT", "Something has changed since you were asked. Nothing was deleted.", {
        delete: plan,
      });
    const { items, ending } = this.covered(scope);
    this.shows = this.shows.filter((show) => !ending.includes(show));
    const chosen = items.filter((item) =>
      [...agreed.goes, ...agreed.ticked].some((one) => one.item_id === item.id),
    );
    this.doomed = chosen.filter((item) => !isAwaited(item));
    for (const item of this.doomed) item.is_doomed = true;
    for (const item of chosen) {
      if (isAwaited(item)) this.bury(item);
      delete item.job;
    }
    this.status.deleting = this.doomed.length
      ? {
          total: chosen.length,
          waiting: this.doomed.length,
          unsubscribed: ending.map((show) => show.title),
          ...NONE_LEFT,
        }
      : undefined;
    this.send({ type: "resync" });
    return this.statusChanged();
  }

  /** Tests can report progress without waiting for a tick. */
  reportMove(moving: Status["moving"]) {
    this.status.moving = moving;
    this.statusChanged();
  }

  reportDeletion(deleting: Status["deleting"]) {
    this.status.deleting = deleting;
    this.statusChanged();
  }

  /** Deletes one that someone agreed to. */
  private deleteNext() {
    const item = this.doomed.shift();
    const { deleting } = this.status;
    if (!item || !deleting) return;
    deleting.waiting--;
    delete item.is_doomed;
    if (item.files.some((file) => this.changed.has(file.path))) deleting.kept++;
    else this.bury(item);
    this.endDeletion();
  }

  /** Drops a report that has nothing to explain. */
  private endDeletion() {
    const { deleting } = this.status;
    if (deleting && !deleting.waiting && !deleting.kept && !deleting.stopped) delete this.status.deleting;
    this.statusChanged();
  }

  private stopDeletion(): Status {
    const { deleting } = this.status;
    if (deleting) {
      deleting.stopped += deleting.waiting;
      deleting.waiting = 0;
    }
    for (const item of this.doomed) delete item.is_doomed;
    this.doomed = [];
    this.send({ type: "resync" });
    return this.statusChanged();
  }

  // ---- HTTP ----

  /** Answers one API request. */
  async handle(request: Request): Promise<Response> {
    const url = new URL(request.url);
    try {
      const data = await this.route(
        request.method,
        url.pathname.replace("/api/v1", ""),
        url.searchParams,
        request,
      );
      if (data instanceof Response) return data;
      return Response.json(data ?? { data: null });
    } catch (error) {
      if (!(error instanceof Failure)) throw error;
      return Response.json(
        { error: { code: error.code, message: error.message, ...error.extra } },
        { status: error.status },
      );
    }
  }

  private async route(
    method: string,
    path: string,
    query: URLSearchParams,
    request: Request,
  ): Promise<unknown> {
    const body = async <T>() => (await request.json()) as T;
    const call = `${method} ${path.replace(/\/[\w-]*\d[\w-]*/g, "/#")}`;
    const segment = path.split("/")[2] ?? "";
    const id = Number(segment);

    switch (call) {
      case "GET /health":
        return { data: { status: "ok", version: this.status.version } };
      case "GET /session":
        return this.session();
      case "POST /setup":
      case "POST /session":
        return this.signIn(path === "/setup", await body());
      case "DELETE /session":
        this.signedIn = false;
        return { data: null };
    }
    if (method === "GET" && path.startsWith("/thumbnails/")) return thumbnail(segment as Drawing);
    if (!this.signedIn) throw new Failure(401, "UNAUTHORIZED", "Sign in again.");
    if (this.scenario === "broken")
      throw new Failure(500, "INTERNAL_ERROR", "dlish could not read its database.");

    switch (call) {
      case "GET /status":
        return { data: this.status };
      case "GET /home":
        return { data: this.home() };
      case "GET /items":
        return this.search(query);
      case "POST /items":
        return { data: this.add(await body()) };
      case "GET /items/#":
        return { data: this.items.get(id) ?? fail(notFound("video")) };
      case "GET /items/#/delete-preview":
        return { data: this.deletePreview(id) };
      case "POST /items/#/missing":
        return { data: this.takeOff(id) };
      case "POST /items/#/subtitles":
        return { data: this.askSubtitles(this.items.get(id) ?? fail(notFound("video")), await body()) };
      case "POST /subscriptions/#/subtitles": {
        const show = this.shows.find((candidate) => candidate.id === id) ?? fail(notFound("subscription"));
        return { data: this.askAllSubtitles(this.have(show), await body()) };
      }
      case "POST /libraries/#/subtitles":
        return {
          data: this.askAllSubtitles(
            [...this.items.values()].filter((item) => item.library_id === id),
            await body(),
          ),
        };
      case "DELETE /items/#":
        return { data: this.remove(id) };
      case "POST /jobs/#/stop": {
        const item =
          this.unfinished("running", "waiting", "queued", "needs_user").find(
            (it) => it.job?.id === id && it.job.kind === "recording",
          ) ?? fail(notFound("recording"));
        this.finish(item);
        item.media.live_status = "was_live";
        this.send({ type: "item", item });
        return { data: item };
      }
      case "POST /jobs/#/retry":
      case "POST /jobs/#/cancel":
        return { data: this.changeJob(id, path.endsWith("retry")) };
      case "POST /queue/pause":
      case "POST /queue/resume":
        return { data: this.pause(path.endsWith("pause")) };
      case "POST /lookup": {
        const wanted = await body<LookupRequest>();
        const found = this.find(wanted.url);
        const lookupID = `lk${++this.lastID}`;
        this.lookups.set(lookupID, found);
        return { data: this.answer(lookupID, found, wanted.library_id) };
      }
      case "POST /lookup/#/preview": {
        const found = this.lookups.get(segment) ?? fail(notFound("lookup"));
        const { library_id: wanted, pick, skip } = await body<PreviewRequest>();
        const answer = this.answer(segment, found, wanted);
        return {
          data: {
            ...answer,
            ...(pick ? { picked: this.picked(this.listed(found), pick, skip).counts } : {}),
          },
        };
      }
      case "GET /groups":
        return { data: this.watching.counts(query.get("library")) };
      case "POST /groups":
      case "PUT /groups/#":
        return { data: this.watching.saveGroup((await body<{ name: string }>()).name, id) };
      case "PUT /groups/order":
        this.watching.order((await body<{ ids: number[] }>()).ids);
        return { data: this.watching.counts(null) };
      case "DELETE /groups/#":
        this.watching.remove(id);
        return { data: {} };
      case "PUT /watch/sort":
        return { data: this.watching.sort(await body()) ?? fail(notFound("video, show or group")) };
      case "GET /watch":
        return { data: this.watching.front() };
      case "GET /watch/search":
        return { data: this.watching.search(query.get("q") ?? "") };
      case "GET /watch/cards":
        return this.watching.cards(query);
      case "PUT /watch/watched":
        return { data: this.watching.setWatched(await body()) };
      case "GET /shows": {
        const show = this.watching.show(query) ?? fail(notFound("show"));
        const subscription = this.shows.find(({ title }) => title === show.title);
        return { data: { ...show, ...(subscription ? { subscription_id: subscription.id } : {}) } };
      }
      case "POST /imports": {
        this.importChoice = undefined;
        const first = {
          title: "Evening ferry",
          path: "Trips/Evening ferry.mp4",
          source: ".info.json",
          site: "youtube",
          video_id: "ferry",
          problem: "",
          replaces: [],
          saved: false,
          sidecars: ["Evening ferry.info.json", "Evening ferry.en.srt"],
        };
        this.imported = {
          id: "1",
          phase: "ready",
          count: 4,
          total: 0,
          problem: "",
          entries: [
            first,
            {
              ...first,
              title: "Harbour",
              path: "Harbour.mkv",
              source: "dlish NFO",
              video_id: "port",
              sidecars: ["Harbour.nfo"],
              replaces: ["Old Harbour.mkv", "Old Harbour.nfo"],
            },
            { ...first, path: "Another copy.mp4", problem: "Already known.", sidecars: [] },
            {
              ...first,
              title: "island",
              path: "archive.txt",
              source: "archive.txt",
              video_id: "island",
              sidecars: [],
            },
          ],
        };
        return { data: this.imported };
      }
      case "GET /imports/#":
        return { data: this.imported };
      case "DELETE /imports/#":
        return { data: {} };
      case "POST /imports/#": {
        const choice = await body<ImportChoice>();
        this.importChoice = choice;
        if (this.imported) {
          this.imported.phase = "done";
          for (const [i, entry] of this.imported.entries.entries()) entry.saved = choice.rows.includes(i);
        }
        return { data: {} };
      }
      case "POST /move-preview":
        return { data: this.movePlan(await body()).plan };
      case "POST /moves": {
        const { scope, token } = await body<MoveRequest>();
        const { plan, work } = this.movePlan(scope);
        if (plan.token !== token)
          throw new Failure(409, "CONFLICT", "The list changed. Nothing moved.", { move: plan });
        this.moves = work;
        this.status.moving = { total: work.length, waiting: work.length, moved: 0, problems: [] };
        return { data: this.statusChanged() };
      }
      case "POST /moves/give-up":
        if (this.status.moving) this.status.moving.deferred = 0;
        return { data: this.statusChanged() };
      case "POST /moves/retry":
        if (this.status.moving) {
          this.status.moving.waiting += this.status.moving.deferred ?? 0;
          this.status.moving.deferred = 0;
          this.status.moving.problems = [];
        }
        return { data: this.status };
      case "POST /moves/stop":
        this.moves = [];
        if (this.status.moving) this.status.moving.waiting = 0;
        return { data: this.statusChanged() };
      case "DELETE /moves":
        delete this.status.moving;
        return { data: this.statusChanged() };
      case "POST /delete-preview":
        return { data: this.deletePlan(await body()) };
      case "POST /deletions":
        return { data: this.startDeletion(await body()) };
      case "POST /deletions/stop":
        return { data: this.stopDeletion() };
      case "DELETE /deletions":
        delete this.status.deleting;
        return { data: this.statusChanged() };
      case "GET /items/#/playback": {
        const item = this.items.get(id);
        if (item?.state !== "have")
          throw new Failure(404, "NOT_FOUND", "This video is not on disk, so it cannot be played.");
        return { data: this.watching.playback(item) };
      }
      case "PUT /items/#/progress":
        return { data: this.watching.report(id, await body()) };
      case "GET /lookup/#/entries": {
        const found = this.lookups.get(segment) ?? fail(notFound("lookup"));
        const { entries } = this.listed(found);
        const page = Number(query.get("page") ?? 1);
        return {
          data: entries.slice((page - 1) * ENTRIES_SHOWN, page * ENTRIES_SHOWN),
          meta: { total: entries.length, page, per_page: ENTRIES_SHOWN },
        };
      }
      case "POST /shows":
        return { data: this.addShow(await body()) };
      case "GET /subscriptions":
        return { data: this.shows.map((show) => this.subscription(show, 2)) };
      case "GET /subscriptions/#":
      case "PUT /subscriptions/#":
      case "DELETE /subscriptions/#":
      case "POST /subscriptions/#/check":
      case "POST /subscriptions/#/keep-preview":
        return this.changeShow(method, id, request);
      case "GET /cookies":
        return { data: this.cookies };
      case "POST /ytdlp/update":
      case "POST /ytdlp/rollback":
        return { data: this.changeYtdlp(path.endsWith("update")) };
      case "GET /notifications":
        return { data: this.notifications };
      case "PUT /notifications": {
        const { format, problems, videos } = await body<NotificationChange>();
        this.notifications = { saved: true, format, problems, videos };
        return { data: this.notifications };
      }
      case "DELETE /notifications":
        this.notifications = { saved: false, format: "json", problems: true, videos: false };
        return { data: this.notifications };
      case "POST /notifications/test":
        return { data: "The webhook accepted the message (HTTP 204)." };
      case "GET /settings":
        return { data: this.settings };
      case "PUT /settings":
        this.settings = await body();
        return { data: this.settings };
      case "PUT /rules/order":
        return { data: this.orderRules(await body()) };
      case "POST /libraries/#/default":
        for (const library of this.libraries) library.is_default = library.id === id;
        return { data: this.libraries };
    }
    if (/^\/items\/\d+\/captions\//.test(path)) return this.watching.captions();
    if (path.startsWith("/cookies/"))
      return this.changeCookies(method, decodeURIComponent(segment), await request.text());
    if (method === "POST" && path.startsWith("/sites/")) {
      this.retrySite(decodeURIComponent(segment));
      return { data: null };
    }
    return this.crud(method, path.split("/")[1] ?? "", id, request);
  }

  private session() {
    return {
      data: {
        setup_needed: !this.username,
        signed_in: this.signedIn,
        ...(this.signedIn ? { username: this.username } : {}),
      },
    };
  }

  private signIn(isSetup: boolean, { username, password }: Credentials) {
    if (isSetup) {
      if (this.username) throw new Failure(409, "CONFLICT", "An account already exists. Sign in instead.");
      if (!username.trim() || !password) throw invalid("Choose a name and a password.");
      this.username = username;
    } else if (username !== this.username || password !== "password") {
      throw new Failure(401, "UNAUTHORIZED", "That name and password do not match.");
    }
    this.signedIn = true;
    return this.session();
  }

  private search(query: URLSearchParams) {
    const perPage = 12;
    const page = Number(query.get("page") ?? 1);
    const words = (query.get("q") ?? "").toLowerCase();
    const found = [...this.items.values()]
      .reverse()
      .filter(
        (item) =>
          `${item.media.title} ${item.media.channel}`.toLowerCase().includes(words) &&
          (!query.get("state") || item.state === query.get("state")) &&
          (!Number(query.get("library")) || item.library_id === Number(query.get("library"))),
      );
    return {
      data: found.slice((page - 1) * perPage, page * perPage),
      meta: { total: found.length, page, per_page: perPage },
    };
  }

  private changeJob(jobID: number, isRetry: boolean): Item {
    const item =
      [...this.items.values()].find((candidate) => candidate.job?.id === jobID) ?? fail(notFound("download"));
    if (isRetry) {
      const kind = item.job?.kind ?? "download";
      item.job = {
        id: jobID,
        item_id: item.id,
        state: "queued",
        attempt: 1,
        ...jobPlace(item.media.site),
        kind,
      };
    } else {
      if (item.job?.kind !== "subtitles") item.state = "ignored";
      delete item.job;
    }
    this.send({ type: "item", item });
    return item;
  }

  private pause(paused: boolean): Status {
    this.status.paused = paused;
    for (const item of this.unfinished(paused ? "running" : "queued")) {
      if (item.job?.progress) item.job.state = paused ? "queued" : "running";
      this.send({ type: "item", item });
    }
    return this.statusChanged();
  }

  private changeYtdlp(isUpdate: boolean): Status {
    this.status.ytdlp = { ...this.status.ytdlp, updating: isUpdate, problem: undefined };
    if (!isUpdate) {
      this.status.ytdlp.current = this.versionFrom(12);
      return this.statusChanged();
    }
    const updating = structuredClone(this.statusChanged());
    setTimeout(() => {
      this.status.ytdlp = { ...this.status.ytdlp, updating: false, current: this.versionFrom(0) };
      this.statusChanged();
    }, 400);
    return updating;
  }

  private orderRules({ ids }: RuleOrder): Rule[] {
    const ordered = ids.map((id) => this.rules.find((rule) => rule.id === id));
    if (ordered.length !== this.rules.length || ordered.includes(undefined)) {
      throw new Failure(409, "CONFLICT", "The rules changed somewhere else. Here is the current list.");
    }
    this.rules = ordered as Rule[];
    return this.rules;
  }

  private changeCookies(method: string, site: string, text: string) {
    this.cookies = this.cookies.filter((cookie) => cookie.site !== site);
    if (method === "DELETE") return { data: null };
    if (!text.includes("\t"))
      throw invalid("That is not a cookies.txt file. Export it in the Netscape format.");
    const saved: Cookies = { site, last_ok_at: undefined };
    this.cookies.push(saved);
    this.retrySite(site, "members_only");
    return { data: saved };
  }

  /** Tries what wants a sign-in at a site again, and lets the shows go on that wait for one. */
  private retrySite(site: string, ...alsoClasses: string[]) {
    const classes = ["needs_login", ...alsoClasses];
    for (const { job } of this.items.values())
      if (job?.site === site && classes.includes(job.error_class ?? "")) this.changeJob(job.id, true);
    for (const show of this.shows) if (show.login_site === site) delete show.login_site;
    this.send({ type: "subscriptions" });
  }

  private async crud(method: string, kind: string, id: number, request: Request) {
    const lists = { libraries: this.libraries, rules: this.rules, profiles: this.profiles } as Record<
      string,
      { id: number }[]
    >;
    const list = lists[kind] ?? fail(notFound("page"));
    if (method === "GET") return { data: kind === "rules" ? this.markUnreachable() : list };
    const at = list.findIndex((entry) => entry.id === id);
    if (method === "DELETE") {
      if (kind === "libraries" && this.rules.some((rule) => rule.library_id === id)) {
        throw new Failure(
          409,
          "CONFLICT",
          "A rule still files videos here. Change or delete that rule first.",
        );
      }
      list.splice(at, 1);
      return { data: null };
    }
    const entry = (await request.json()) as { id: number; name?: string; path?: string };
    if (kind !== "rules" && !entry.name?.trim()) throw invalid("Give it a name.");
    if (kind === "libraries" && !entry.path?.startsWith("/"))
      throw invalid("The folder must be a full path, such as /media/videos.");
    if (method === "POST") {
      list.push({ ...entry, id: ++this.lastID });
      this.statusChanged();
      return { data: list.at(-1) };
    }
    list[at] = { ...entry, id };
    return { data: list[at] };
  }

  /** The simplest case only: the same conditions as an earlier rule. */
  private markUnreachable(): Rule[] {
    const seen = new Map<string, number>();
    return this.rules.map(({ unreachable_because: _, ...rule }, index) => {
      const key = JSON.stringify(rule.match);
      const earlier = seen.get(key);
      if (!earlier) seen.set(key, index + 1);
      return earlier
        ? {
            ...rule,
            unreachable_because: `Never reached. Rule ${earlier} already takes everything this one would.`,
          }
        : rule;
    });
  }
}

function fail(failure: Failure): never {
  throw failure;
}

function progressAt(total: number, percent: number) {
  const speed = 8.4e6;
  return {
    stage: percent >= 100 ? "file" : "download",
    downloaded_bytes: total ? (total * percent) / 100 : 4.1 * GB,
    total_bytes: total,
    percent,
    bytes_per_second: speed,
    eta_seconds: total ? Math.round((total * (1 - percent / 100)) / speed) : 0,
  };
}

/** A list, or an empty one if the link has "list=EMPTY". */
function listingAt(url: string, site: string): Listing {
  const isPlaylist = url.includes("list=");
  const episodes = VIDEOS.filter((video) => video.channel === "Otter & Bean");
  const entries = Array.from({ length: url.includes("EMPTY") ? 0 : 26 }, (_, index) => {
    const video = episodes[index % episodes.length] as Video;
    const again = Math.floor(index / episodes.length);
    return {
      index,
      title: again ? `${video.title} (part ${again + 1})` : video.title,
      url: mediaOf({ ...video, key: again ? `${video.key}-${again + 1}` : video.key }, 0).url,
      duration_seconds: video.seconds,
    };
  });
  return {
    url,
    site,
    entries,
    count: entries.length,
    title: isPlaylist ? "River stories" : "Otter & Bean",
    channel: "Otter & Bean",
    source: isPlaylist ? "playlist" : "channel",
    thumbnail: "/api/v1/thumbnails/otter",
  };
}

function thumbnail(name: Drawing): Response {
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="1280" height="720" viewBox="0 0 320 180">${DRAWINGS[name] ?? ""}</svg>`;
  return new Response(svg, { headers: { "Content-Type": "image/svg+xml", "Cache-Control": "max-age=3600" } });
}
