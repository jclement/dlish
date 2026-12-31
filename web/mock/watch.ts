// The watching half of the pretend server: what is on disk as cards and shows, how far each was
// watched, and a playable clip. A channel with two videos or more counts as a show.
import type {
  Item,
  Playback,
  ProgressReport,
  ShowPlace,
  SortRequest,
  SortState,
  VideoGroup,
  VideoGroups,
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
  private shelves = new Map<string, { group_id: number; archived_at: number }>();
  private groups: VideoGroup[] = [];
  private sequence = 0;
  private showID(item: Item) {
    return `${item.library_id}:${showKey(item)}`;
  }
  archived(item: Item) {
    return Boolean(
      this.shelves.get(String(item.id))?.archived_at || this.shelves.get(this.showID(item))?.archived_at,
    );
  }
  saveGroup(name: string, id?: number) {
    const old = this.groups.find((g) => g.id === id);
    if (old) {
      old.name = name;
      return old;
    }
    const g = { id: ++this.sequence, name, count: 0, unwatched: 0 };
    this.groups.push(g);
    return g;
  }
  order(ids: number[]) {
    this.groups.sort((a, b) => ids.indexOf(a.id) - ids.indexOf(b.id));
  }
  remove(id: number) {
    this.groups = this.groups.filter((g) => g.id !== id);
    for (const s of this.shelves.values()) if (s.group_id === id) s.group_id = 0;
  }
  counts(library: string | null): VideoGroups {
    const tally = (id: number, name: string) => {
      const query = new URLSearchParams({
        library: library ?? "",
        ...(id === -1 ? { archived: "true" } : { group: String(id || "none") }),
      });
      const { data, meta } = this.cards(query);
      return {
        id,
        name,
        count: meta.total,
        unwatched: data.reduce(
          (n, c) =>
            id > 0 &&
            !c.episodes &&
            c.show_key &&
            this.shelves.get(`${c.library_id}:${c.show_key}`)?.group_id === id
              ? n
              : n + (c.unwatched ?? Number(!c.watched)),
          0,
        ),
      };
    };
    return {
      groups: this.groups.map((g) => tally(g.id, g.name)),
      archive: tally(-1, ""),
      ungrouped: tally(0, ""),
    };
  }
  sort(req: SortRequest): SortRequest | undefined {
    const changes: SortState[] = [...(req.restore ?? [])];
    const ids = new Set(req.scope?.item_ids);
    const mark = {
      group_id: req.group_id,
      archived_at: req.archived === undefined ? undefined : req.archived ? ++this.clock : 0,
    };
    for (const show of req.scope?.shows ?? []) {
      if (!this.ofShow(show).length) return;
      if (req.group_id !== undefined || req.archived !== undefined) changes.push({ ...show, ...mark });
      if (req.watched !== undefined) for (const episode of this.ofShow(show)) ids.add(episode.id);
    }
    for (const id of ids)
      changes.push({
        item_id: id,
        ...(req.scope?.item_ids?.includes(id) ? mark : {}),
        ...(req.watched === undefined
          ? {}
          : { updated_at: ++this.clock, watched_at: req.watched ? this.clock : 0 }),
      });
    if (
      changes.some(
        (c) =>
          (c.group_id && !this.groups.some((g) => g.id === c.group_id)) ||
          (c.item_id && !this.items().some((i) => i.id === c.item_id)),
      )
    )
      return;
    const restore: SortState[] = [];
    for (const c of changes) {
      const key = c.item_id ? String(c.item_id) : `${c.library_id}:${c.key}`;
      const shelf = this.shelves.get(key) ?? { group_id: 0, archived_at: 0 };
      const old: SortState = { item_id: c.item_id, library_id: c.library_id, key: c.key };
      if (c.group_id !== undefined) {
        old.group_id = shelf.group_id;
        shelf.group_id = c.group_id;
      }
      if (c.archived_at !== undefined) {
        old.archived_at = shelf.archived_at;
        shelf.archived_at = c.archived_at;
      }
      this.shelves.set(key, shelf);
      if (c.item_id && c.updated_at !== undefined) {
        const was = this.marks.get(c.item_id);
        old.updated_at = was?.at ?? 0;
        old.position_ms = (was?.position ?? 0) * 1000;
        old.watched_at = was?.watched ? was.at : 0;
        if (c.updated_at)
          this.marks.set(c.item_id, {
            at: c.updated_at,
            watched: !!c.watched_at,
            position: (c.position_ms ?? 0) / 1000,
          });
        else this.marks.delete(c.item_id);
      }
      restore.push(old);
    }
    return { restore };
  }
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

  singles = false;
  private episodesOf(item: Item): Item[] {
    if (this.singles && item.media.channel === "Low Boil Kitchen") return [item];
    return this.items()
      .filter((other) => showKey(other) === showKey(item) && other.library_id === item.library_id)
      .sort((a, b) => (a.media.published_at ?? "").localeCompare(b.media.published_at ?? ""));
  }

  private card(item: Item): WatchCard {
    const episodes = this.episodesOf(item);
    const mark = this.marks.get(item.id);
    return {
      item_id: item.id,
      channel_key: showKey(item),
      group_id: this.shelves.get(String(item.id))?.group_id,
      archived: this.archived(item),
      show_archived: !!this.shelves.get(this.showID(item))?.archived_at,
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
      started: started
        .filter((i) => !this.archived(i))
        .slice(0, FRONT)
        .map((item) => this.card(item)),
      newest: this.newest()
        .filter((i) => !this.archived(i))
        .slice(0, FRONT)
        .map((item) => this.card(item)),
    };
  }

  cards(query: URLSearchParams) {
    const seen = new Set<string>();
    const cards: WatchCard[] = [];
    for (const item of this.newest()) {
      if (Number(query.get("library")) && item.library_id !== Number(query.get("library"))) continue;
      const card = this.card(item);
      if (!!card.archived !== (query.get("archived") === "true")) continue;
      const group = query.get("group");
      const show = this.showID(item);
      const episodes = this.episodesOf(item)
        .filter((i) => this.archived(i) === !!card.show_archived)
        .map((i) => this.card(i));
      if (
        !card.show_key ||
        (card.archived && !card.show_archived) ||
        (Number(group) > 0 && card.group_id === Number(group))
      )
        cards.push(card);
      if (card.show_key && card.archived === card.show_archived && !seen.has(show)) {
        seen.add(show);
        const unwatched = episodes.filter((episode) => !episode.watched).length;
        const seconds = episodes.reduce((sum, episode) => sum + episode.duration_seconds, 0);
        cards.push({
          ...card,
          group_id: this.shelves.get(show)?.group_id,
          title: item.media.channel,
          episodes: episodes.length,
          unwatched,
          watched: unwatched === 0,
          position_seconds: 0,
          duration_seconds: seconds,
        });
      }
    }
    const found = cards.filter((card) => {
      const group = query.get("group");
      if (group && (card.group_id ?? 0) !== (group === "none" ? 0 : Number(group))) return false;
      return query.get("watched") === "yes"
        ? card.watched
        : query.get("watched") === "no" || query.get("unwatched") === "true"
          ? !card.watched
          : true;
    });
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
    const cards = [
      ...this.cards(new URLSearchParams()).data,
      ...this.cards(new URLSearchParams({ archived: "true" })).data,
    ];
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
    const active = episodes.filter((e) => !e.archived);
    const next =
      active.find((card) => card.position_seconds > 0) ?? active.find((card) => !card.watched) ?? active[0];
    return {
      library_id: first.library_id,
      archived: !!this.shelves.get(this.showID(first))?.archived_at,
      group_id: this.shelves.get(this.showID(first))?.group_id,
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
    const next = episodes.slice(episodes.indexOf(item) + 1).find((i) => !this.archived(i));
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
