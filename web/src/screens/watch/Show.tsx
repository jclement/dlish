// One show: its artwork, what to play next, and every episode on disk.
import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import type { WatchCard, WatchShow } from "../../api/gen/api";
import { useShow, useWatchedMark } from "../../api/watch";
import { count, published } from "../../lib/format";
import { CardLink, CardPicture, episodeName } from "../../ui/cards";
import { useLeaveWhenGone } from "../../ui/gone";
import { Icon, LoadError, Loading, Tape, useTitle } from "../../ui/parts";
import { Selectable, SelectButton, useSelection } from "../../ui/selecting";
import { DeleteSelected } from "../DeleteQuestion";
import { EndShow } from "../EndShow";

export function ShowPage({ library, showKey }: { library: number; showKey: string }) {
  const show = useShow(library, showKey);
  const navigate = useNavigate();
  const isGone = useLeaveWhenGone(show, () => navigate({ to: "/watch", replace: true }));
  useTitle(show.data?.title ?? "Show");
  if (show.isPending)
    return (
      <div className="wrap">
        <Loading />
      </div>
    );
  if (show.isError && !(isGone && show.data))
    return (
      <div className="wrap">
        <LoadError error={show.error} retry={show.refetch} />
      </div>
    );
  return (
    <div className="wrap">
      <Head show={show.data} />
      <Episodes show={show.data} />
      <EndShow
        title={show.data.title}
        subscription={show.data.subscription_id}
        scope={{ shows: [{ library_id: library, key: showKey }] }}
        deleted={() => navigate({ to: "/watch" })}
      />
    </div>
  );
}

function Head({ show }: { show: WatchShow }) {
  const next = show.episodes.find((episode) => episode.item_id === show.next_id) ?? show.episodes[0];
  const unwatched = show.episodes.filter((episode) => !episode.watched).length;
  const picture = show.fanart ?? next?.thumbnail;
  return (
    <header className="mb-8 grid gap-5 md:mt-7 md:grid-cols-[3fr_2fr] md:gap-7">
      {picture && (
        <img
          src={`${picture}${picture.includes("?") ? "&" : "?"}width=1280`}
          alt=""
          className="-mx-4 aspect-video w-[calc(100%+32px)] max-w-none bg-panel object-cover md:mx-0 md:w-full"
        />
      )}
      <div className="flex flex-col items-start gap-3.5">
        <h1>{show.title}</h1>
        <p className="flex flex-wrap items-center gap-x-3.5 gap-y-1.5 text-mute">
          <span>{count(show.episodes.length, "episode")}</span>
          <span>{unwatched ? `${unwatched} not watched` : "All watched"}</span>
          <Tape id={show.library_id} />
        </p>
        {next && (
          <Link to="/watch/$id" params={{ id: String(next.item_id) }} className="btn btn-go max-w-full py-2">
            <span className="line-clamp-2">
              {next.position_seconds > 0 ? "Go on with" : "Play"} “{next.title}”
            </span>
          </Link>
        )}
        {show.description && <Description text={show.description} />}
      </div>
    </header>
  );
}

const LONG_TEXT = 280;

/** Text from a site, shown as text. */
export function Description({ text }: { text: string }) {
  const [isOpen, setOpen] = useState(false);
  const isLong = text.length > LONG_TEXT || text.split("\n").length > 5;
  return (
    <div className="max-w-[72ch]">
      <p className={`break-words whitespace-pre-line ${isLong && !isOpen ? "line-clamp-5" : ""}`}>{text}</p>
      {isLong && (
        <button type="button" className="min-h-11 font-semibold underline" onClick={() => setOpen(!isOpen)}>
          {isOpen ? "Show less" : "Show all of it"}
        </button>
      )}
    </div>
  );
}

function Episodes({ show }: { show: WatchShow }) {
  // Season 0 holds the specials. They come last, as when choosing what to play.
  const seasons = [...new Set(show.episodes.map(({ season = 0 }) => season))].sort(
    (a, b) => Number(!a) - Number(!b) || a - b,
  );
  const next = show.episodes.find((episode) => episode.item_id === show.next_id);
  const [chosen, choose] = useState(next ? (next.season ?? 0) : seasons[0]);
  const season = seasons.includes(chosen ?? -1) ? chosen : seasons[0];
  const episodes = show.episodes.filter((episode) => (episode.season ?? 0) === season);
  const mark = useWatchedMark();
  const selection = useSelection(episodes, ({ item_id: id }) => id);
  const isAllWatched = episodes.every((episode) => episode.watched);
  return (
    <section aria-labelledby="episodes">
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2 border-t-2 border-ink py-3">
        <h2 id="episodes" className="mr-auto">
          Episodes
        </h2>
        {seasons.length > 1 && (
          <select
            aria-label="Season"
            className="field w-auto"
            value={season}
            onChange={(event) => choose(Number(event.target.value))}
          >
            {seasons.map((number) => (
              <option key={number} value={number}>
                {number ? `Season ${number}` : "Specials"}
              </option>
            ))}
          </select>
        )}
        <button
          type="button"
          className="btn"
          disabled={mark.isPending}
          onClick={() =>
            mark.mutate({ item_ids: episodes.map(({ item_id }) => item_id), watched: !isAllWatched })
          }
        >
          {isAllWatched ? "Mark all as not watched" : "Mark all as watched"}
        </button>
        <SelectButton selection={selection} />
      </div>
      <ul>
        {episodes.map((episode) => (
          <li key={episode.item_id} className="border-t border-line">
            <Selectable selection={selection} one={episode} name={episode.title}>
              <Episode episode={episode} />
            </Selectable>
          </li>
        ))}
      </ul>
      <DeleteSelected
        selection={selection}
        scopeOf={(picked) => ({ item_ids: picked.map(({ item_id: id }) => id) })}
        nameOf={(picked) => count(picked.length, "video")}
      />
    </section>
  );
}

function Episode({ episode }: { episode: WatchCard }) {
  return (
    <div className="card grid grid-cols-[1fr_44px] items-center gap-2 py-3 [contain-intrinsic-size:auto_106px]">
      <CardLink
        card={episode}
        className="grid grid-cols-[132px_1fr] items-center gap-3 md:grid-cols-[176px_1fr] md:gap-5"
      >
        <CardPicture card={episode} sizes="176px" />
        <div>
          <h3>{episode.title}</h3>
          <p className="mt-1 text-[13px] text-mute">
            {episode.published_at ? published(episode.published_at) : episodeName(episode)}
          </p>
        </div>
      </CardLink>
      <WatchedButton card={episode} />
    </div>
  );
}

/** A tick to press. It says what pressing it does, as well as what is true. */
export function WatchedButton({ card, isWide = false }: { card: WatchCard; isWide?: boolean }) {
  const mark = useWatchedMark();
  const label = card.watched ? "Mark as not watched" : "Mark as watched";
  return (
    <button
      type="button"
      className={
        isWide ? "btn" : `btn-icon border border-field ${card.watched ? "bg-ink text-bg" : "text-mute"}`
      }
      aria-label={isWide ? undefined : `${label}: ${card.title}`}
      title={label}
      disabled={mark.isPending}
      onClick={() => mark.mutate({ item_ids: [card.item_id], watched: !card.watched })}
    >
      {isWide ? label : <Icon name="tick" />}
    </button>
  );
}
