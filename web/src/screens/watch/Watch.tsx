// What has arrived, to choose from: what was begun, what is new, and everything.
import { Link, useNavigate } from "@tanstack/react-router";
import { useEffect, useRef } from "react";
import type { DeleteScope, WatchCard } from "../../api/gen/api";
import { useLibraries } from "../../api/queries";
import { type CardSearch, useWatchCards, useWatchFront } from "../../api/watch";
import { count } from "../../lib/format";
import { Card, CardLink, CardPicture, isShow } from "../../ui/cards";
import { Field, LoadError, Loading, Tick, useTitle } from "../../ui/parts";
import { Selectable, SelectButton, useSelection } from "../../ui/selecting";
import { DeleteSelected } from "../DeleteQuestion";
import { Results, SearchBox } from "./Search";

export const SORTS: [string, string][] = [
  ["", "Newest first"],
  ["title", "Title"],
  ["longest", "Longest first"],
];

const GRID_SIZES = "(min-width: 1000px) 290px, (min-width: 761px) 30vw, 46vw";
const STRIP_SIZES = "280px";

export function Watch({ words, search }: { words: string; search: CardSearch }) {
  useTitle(words ? `“${words}”` : "Watch");
  return (
    <div className="wrap pt-5 md:pt-7">
      <h1 className="sr-only">Watch</h1>
      <SearchBox words={words} />
      {words ? <Results words={words} /> : <Front search={search} />}
    </div>
  );
}

function Front({ search }: { search: CardSearch }) {
  const front = useWatchFront();
  const [last, ...started] = front.data?.started ?? [];
  const newest = front.data?.newest ?? [];
  if (front.isPending) return <Loading />;
  if (front.isError) return <LoadError error={front.error} retry={front.refetch} />;
  return (
    <>
      {!newest.length && (
        <p className="max-w-[60ch]">
          Nothing has arrived yet. <Link to="/">Paste a link on Home</Link>, and once it is downloaded you can
          watch it here.
        </p>
      )}
      {last && <GoOn card={last} others={started} />}
      {newest.length > 0 && <Strip title="New" cards={newest} />}
      {newest.length > 0 && <Everything search={search} />}
    </>
  );
}

/** What was being watched last, large, because it is what most visits are for. */
function GoOn({ card, others }: { card: WatchCard; others: WatchCard[] }) {
  const left = Math.max(1, Math.round((card.duration_seconds - card.position_seconds) / 60));
  return (
    <section aria-labelledby="go-on" className="mb-9">
      <h2 id="go-on" className="mb-3">
        Continue watching
      </h2>
      <CardLink card={card} className="grid gap-3 md:grid-cols-[2fr_1fr] md:items-end md:gap-6">
        <CardPicture card={card} sizes="(min-width: 761px) 66vw, 100vw" className="-mx-4 md:mx-0" />
        <span className="block md:pb-1">
          <strong className="block text-[26px] leading-[1.08] font-bold font-stretch-[88%] md:text-[34px]">
            {card.title}
          </strong>
          <span className="mt-2 block text-mute">
            {card.channel && `${card.channel}, `}
            {left} min left
          </span>
          <span className="btn btn-go mt-4">Go on watching</span>
        </span>
      </CardLink>
      {others.length > 0 && (
        <ul className="strip mt-5">
          {others.map((other) => (
            <li key={other.item_id}>
              <Card card={other} sizes={STRIP_SIZES} />
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function Strip({ title, cards }: { title: string; cards: WatchCard[] }) {
  return (
    <section aria-label={title} className="mb-9">
      <h2 className="mb-2">{title}</h2>
      <ul className="strip">
        {cards.map((card) => (
          <li key={card.item_id}>
            <Card card={card} sizes={STRIP_SIZES} />
          </li>
        ))}
      </ul>
    </section>
  );
}

const cardKey = (card: WatchCard) =>
  isShow(card) ? `${card.library_id} ${card.show_key}` : String(card.item_id);

const scopeOf = (cards: WatchCard[]): DeleteScope => ({
  item_ids: cards.filter((card) => !isShow(card)).map((card) => card.item_id),
  shows: cards.filter(isShow).map((card) => ({ library_id: card.library_id, key: card.show_key ?? "" })),
});

/** "2 shows and 1 video", or the title of a single show. */
function nameOf(cards: WatchCard[]): string {
  const shows = cards.filter(isShow);
  if (shows.length === 1 && cards.length === 1) return shows[0]?.title ?? "";
  const videos = cards.length - shows.length;
  return [shows.length && count(shows.length, "show"), videos && count(videos, "video")]
    .filter(Boolean)
    .join(" and ");
}

function Everything({ search }: { search: CardSearch }) {
  const found = useWatchCards(search);
  const cards = found.data?.pages.flatMap((page) => page.data) ?? [];
  const total = found.data?.pages[0]?.meta.total ?? 0;
  const selection = useSelection(cards, cardKey);
  return (
    <section aria-labelledby="everything">
      <div className="mb-4 flex flex-wrap items-end gap-x-5 gap-y-3 border-t-2 border-ink pt-4">
        <div className="mr-auto">
          <h2 id="everything">Everything</h2>
          <p role="status" className="text-[13px] text-mute">
            {found.data && (total ? count(total, "show or video", "shows and videos") : "")}
          </p>
        </div>
        <Filters search={search} />
        <SelectButton selection={selection} />
      </div>
      {found.isPending ? (
        <Loading />
      ) : found.isError ? (
        <LoadError error={found.error} retry={found.refetch} />
      ) : total === 0 ? (
        <p className="py-6">
          {search.unwatched ? "You have watched everything here." : "This library has nothing to watch yet."}
        </p>
      ) : (
        <ul className="grid grid-cols-2 gap-x-3 gap-y-5 md:grid-cols-3 md:gap-x-5 md:gap-y-7 lg:grid-cols-4">
          {cards.map((card) => (
            <li key={card.item_id}>
              <Selectable selection={selection} one={card} name={card.title}>
                <Card card={card} sizes={GRID_SIZES} />
              </Selectable>
            </li>
          ))}
        </ul>
      )}
      {found.hasNextPage && <More isLoading={found.isFetchingNextPage} load={found.fetchNextPage} />}
      <DeleteSelected selection={selection} scopeOf={scopeOf} nameOf={nameOf} />
    </section>
  );
}

function Filters({ search }: { search: CardSearch }) {
  const navigate = useNavigate();
  const { data: libraries = [] } = useLibraries();
  const change = (part: CardSearch) =>
    navigate({ to: "/watch", search: { ...search, ...part }, replace: true, resetScroll: false });
  return (
    <>
      <Tick
        label="Not watched yet"
        checked={search.unwatched ?? false}
        onChange={(isOn) => change({ unwatched: isOn || undefined })}
      />
      <Field label="Library" className="w-[calc(50%-10px)] md:w-44">
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={search.library ?? 0}
            onChange={(event) => change({ library: Number(event.target.value) || undefined })}
          >
            <option value={0}>All libraries</option>
            {libraries.map((library) => (
              <option key={library.id} value={library.id}>
                {library.name}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Field label="Order" className="w-[calc(50%-10px)] md:w-40">
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={search.sort ?? ""}
            onChange={(event) => change({ sort: event.target.value || undefined })}
          >
            {SORTS.map(([sort, name]) => (
              <option key={sort} value={sort}>
                {name}
              </option>
            ))}
          </select>
        )}
      </Field>
    </>
  );
}

/** Loads the next page before one gets there. The button is for when that did not happen. */
function More({ isLoading, load }: { isLoading: boolean; load: () => void }) {
  const button = useRef<HTMLButtonElement>(null);
  const latest = useRef(load);
  latest.current = load;
  useEffect(() => {
    if (isLoading || !button.current || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(([entry]) => entry?.isIntersecting && latest.current(), {
      rootMargin: "1200px",
    });
    observer.observe(button.current);
    return () => observer.disconnect();
  }, [isLoading]);
  return (
    <p className="mt-7 text-center">
      <button ref={button} type="button" className="btn" disabled={isLoading} onClick={load}>
        {isLoading ? "Loading" : "Show more"}
      </button>
    </p>
  );
}
