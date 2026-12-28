// The watching half of the pretend server: what is on disk as cards and shows, how far each was
// watched, and a playable clip. A channel with two videos or more counts as a show.
import type {
  Item,
  Playback,
  ProgressReport,
  ShowPlace,
  WatchCard,
  WatchedMark,
  WatchFound,
  WatchFront,
  WatchShow,
} from "../src/api/gen/api";

/** The one clip every invented video plays: plugin.ts serves it. A test pattern of 40 seconds. */
export const CLIP_SECONDS = 40;
const PER_PAGE = 48;
const FRONT = 12;

interface Mark {
  position: number;
  watched: boolean;
  at: number;
}

const showKey = (item: Item) => `youtube:channel:${item.media.channel_id}`;

export class Watching {
  private readonly marks = new Map<number, Mark>();
  private clock = 0;

  constructor(private readonly items: () => Item[]) {}

  /** Starts with something begun and something finished, so that both can be seen. */
  begin() {
    const [first, second, third, fourth] = this.items();
    if (first) this.mark(first.id, { position: 1500 });
    if (second) this.mark(second.id, { position: 400 });
    if (fourth) this.mark(fourth.id, { position: 200 });
    if (third) this.mark(third.id, { position: 0, watched: true });
  }

  private mark(id: number, part: Partial<Mark>) {
    const old = this.marks.get(id) ?? { position: 0, watched: false };
    this.marks.set(id, { ...old, ...part, at: ++this.clock });
  }

  isWatched = (item: Item) => this.marks.get(item.id)?.watched ?? false;

  forget(item: Item) {
    this.marks.delete(item.id);
  }

  /** Every video on disk of a show. */
  ofShow({ library_id: library, key }: ShowPlace): Item[] {
    return this.items().filter((item) => showKey(item) === key && item.library_id === library);
  }

  private episodesOf(item: Item): Item[] {
    return this.items()
      .filter((other) => showKey(other) === showKey(item) && other.library_id === item.library_id)
      .sort((a, b) => (a.media.published_at ?? "").localeCompare(b.media.published_at ?? ""));
  }

  private card(item: Item): WatchCard {
    const episodes = this.episodesOf(item);
    const mark = this.marks.get(item.id);
    return {
      item_id: item.id,
      library_id: item.library_id,
      title: item.media.title,
      channel: item.media.channel,
      ...(episodes.length > 1
        ? { show_key: showKey(item), season: 2026, episode: episodes.indexOf(item) + 1 }
        : {}),
      duration_seconds: item.media.duration_seconds,
      published_at: item.media.published_at,
      arrived_at: item.added_at,
      position_seconds: mark?.position ?? 0,
      watched: mark?.watched ?? false,
      thumbnail: item.media.thumbnail ?? "",
    };
  }

  private newest() {
    return this.items().sort((a, b) => b.added_at.localeCompare(a.added_at));
  }

  front(): WatchFront {
    const started = [...this.marks]
      .filter(([, mark]) => mark.position > 0)
      .sort(([, a], [, b]) => b.at - a.at)
      .flatMap(([id]) => this.items().find((item) => item.id === id) ?? []);
    return {
      started: started.slice(0, FRONT).map((item) => this.card(item)),
      newest: this.newest()
        .slice(0, FRONT)
        .map((item) => this.card(item)),
    };
  }

  cards(query: URLSearchParams) {
    const seen = new Set<string>();
    const cards: WatchCard[] = [];
    for (const item of this.newest()) {
      if (Number(query.get("library")) && item.library_id !== Number(query.get("library"))) continue;
      const episodes = this.episodesOf(item).map((episode) => this.card(episode));
      const card = this.card(item);
      if (episodes.length < 2) cards.push(card);
      else if (!seen.has(showKey(item))) {
        seen.add(showKey(item));
        const unwatched = episodes.filter((episode) => !episode.watched).length;
        const seconds = episodes.reduce((sum, episode) => sum + episode.duration_seconds, 0);
        cards.push({
          ...card,
          title: item.media.channel,
          episodes: episodes.length,
          unwatched,
          watched: unwatched === 0,
          position_seconds: 0,
          duration_seconds: seconds,
        });
      }
    }
    const found = cards.filter((card) => query.get("unwatched") !== "true" || !card.watched);
    if (query.get("sort") === "title") found.sort((a, b) => a.title.localeCompare(b.title));
    if (query.get("sort") === "longest") found.sort((a, b) => b.duration_seconds - a.duration_seconds);
    const page = Number(query.get("page") ?? 1);
    return {
      data: found.slice((page - 1) * PER_PAGE, page * PER_PAGE),
      meta: { total: found.length, page, per_page: PER_PAGE },
    };
  }

  /** Finds words in titles and channels, and in one line that every invented video says. */
  search(typed: string): WatchFound {
    const words = typed.toLowerCase().trim();
    const has = (text: string) => words !== "" && text.toLowerCase().includes(words);
    const { data: cards } = this.cards(new URLSearchParams());
    const said = "and that is how the kettle learned to sing";
    const at = said.indexOf(words);
    const text = [
      { text: said.slice(0, at) },
      { text: said.slice(at, at + words.length), is_match: true },
      { text: said.slice(at + words.length) },
    ].filter((part) => part.text);
    const videos = this.newest().filter((item) => has(item.media.title) || has(said));
    return {
      shows: cards.filter((card) => card.episodes && has(card.title)),
      videos: videos.slice(0, 8).map((item) => ({
        video: this.card(item),
        moments: has(said) ? [{ kind: "subtitle", start_seconds: 21.4, text }] : [],
      })),
      more: videos.length > 8,
      unread: 0,
      unreadable: 0,
    };
  }

  show(query: URLSearchParams): WatchShow | undefined {
    const first = this.items().find(
      (item) => showKey(item) === query.get("key") && item.library_id === Number(query.get("library")),
    );
    if (!first) return undefined;
    const episodes = this.episodesOf(first).map((item) => this.card(item));
    const next =
      episodes.find((card) => card.position_seconds > 0) ??
      episodes.find((card) => !card.watched) ??
      episodes[0];
    return {
      library_id: first.library_id,
      key: showKey(first),
      title: first.media.channel,
      description: `Everything from ${first.media.channel}, in the order it came out.`,
      episodes,
      next_id: next?.item_id ?? 0,
    };
  }

  /** Where to watch the show an item belongs to, if it belongs to one. */
  placeOf(item: Item | undefined): ShowPlace | undefined {
    if (!item || this.episodesOf(item).length < 2) return undefined;
    return { library_id: item.library_id, key: showKey(item) };
  }

  playback(item: Item): Playback {
    const episodes = this.episodesOf(item);
    const next = episodes[episodes.indexOf(item) + 1];
    const base = `/api/v1/items/${item.id}`;
    const video = this.card(item);
    return {
      video: {
        ...video,
        duration_seconds: CLIP_SECONDS,
        position_seconds: Math.min(video.position_seconds, 12),
      },
      ...(episodes.length > 1 ? { show_title: item.media.channel } : {}),
      description: item.media.description,
      is_audio: false,
      width: 320,
      height: 180,
      ways: [{ kind: "file", type: 'video/webm; codecs="vp09.00.11.08, opus"', url: `${base}/file` }],
      captions: [{ language: "en", url: `${base}/captions/video.en.srt` }],
      chapters: [
        { start_seconds: 0, title: "Doors" },
        { start_seconds: 10, title: "The first song" },
        { start_seconds: 25, title: "The last song" },
      ],
      ...(next ? { next: this.card(next) } : {}),
    };
  }

  captions(): Response {
    const cues = Array.from(
      { length: 8 },
      (_, i) =>
        `00:${String(i * 5).padStart(2, "0")}.000 --> 00:${String(i * 5 + 4).padStart(2, "0")}.000\nLine ${i + 1}\n`,
    );
    return new Response(`WEBVTT\n\n${cues.join("\n")}`, { headers: { "Content-Type": "text/vtt" } });
  }

  report(id: number, { position_seconds: position, duration_seconds: duration }: ProgressReport) {
    const watched = duration > 0 && position >= duration * 0.9;
    this.mark(id, { position: watched || position < 10 ? 0 : position, ...(watched ? { watched } : {}) });
    return { watched };
  }

  setWatched({ item_ids: ids, watched }: WatchedMark) {
    for (const id of ids) this.mark(id, { position: 0, watched });
  }
}
