// What there is to watch, as pictures: a video or a show, how long it is, and how far one is.
import { Link } from "@tanstack/react-router";
import type { CSSProperties, ReactNode } from "react";
import type { WatchCard } from "../api/gen/api";
import { clock, count } from "../lib/format";
import { Thumb } from "./parts";
import { CardMenu } from "./sorting";

/** A show stands for its episodes; anything else plays. */
export const isShow = (card: WatchCard) => Boolean(card.show_key && card.episodes);

/** Goes to a show's page, or plays a video. */
export function CardLink({
  card,
  className = "",
  children,
}: {
  card: WatchCard;
  className?: string;
  children: ReactNode;
}) {
  const look = `no-underline hover:underline ${className}`;
  if (isShow(card))
    return (
      <Link to="/watch/show" search={{ library: card.library_id, key: card.show_key }} className={look}>
        {children}
      </Link>
    );
  return (
    <Link to="/watch/$id" params={{ id: String(card.item_id) }} className={look}>
      {children}
    </Link>
  );
}

/** Pictures come in three widths, and the browser takes the smallest that is sharp. */
export function CardPicture({
  card,
  sizes,
  className = "",
}: {
  card: WatchCard;
  sizes: string;
  className?: string;
}) {
  const { position_seconds: position, duration_seconds: length } = card;
  return (
    <span className={`relative block ${className}`}>
      <Thumb src={card.thumbnail} sizes={sizes} seconds={isShow(card) ? undefined : length} />
      {isShow(card) && (
        <span className="picture-note right-0 bottom-0">{count(card.episodes ?? 0, "episode")}</span>
      )}
      {card.archived && <span className="picture-note bottom-0 left-0">Archived</span>}
      {card.watched && <span className="picture-note top-0 left-0">Watched</span>}
      {position > 0 && length > 0 && (
        <span
          className="watched-line"
          style={{ "--done": `${Math.min(100, (position / length) * 100)}%` } as CSSProperties}
        />
      )}
    </span>
  );
}

/** "Season 2026, episode 1201", for those who go by numbers. */
export const episodeName = ({ season, episode }: WatchCard) =>
  !episode ? "" : season ? `Season ${season}, episode ${episode}` : `Special ${episode}`;

function detail(card: WatchCard): string {
  if (isShow(card)) {
    const left = card.unwatched ?? 0;
    return left && left < (card.episodes ?? 0) ? `${left} not watched` : "";
  }
  const left = card.duration_seconds - card.position_seconds;
  if (card.position_seconds > 0 && left > 0) return `${Math.max(1, Math.round(left / 60))} min left`;
  return card.channel;
}

/** A picture with its title below. */
export function Card({ card, sizes }: { card: WatchCard; sizes: string }) {
  const text = detail(card);
  return (
    <div className="relative">
      <CardLink card={card} className="card block">
        <CardPicture card={card} sizes={sizes} />
        <h3 className="mt-2 line-clamp-2 pr-11">{card.title}</h3>
        {text && <p className="mt-0.5 truncate pr-11 text-[13px] text-mute">{text}</p>}
        <span className="sr-only">
          {isShow(card) && `, ${count(card.episodes ?? 0, "episode")}`}
          {!isShow(card) && card.duration_seconds > 0 && `, ${clock(card.duration_seconds)}`}
          {card.watched && ", watched"}
        </span>
      </CardLink>
      <div className="absolute right-0 top-0 mt-[56.25%]">
        <CardMenu card={card} />
      </div>
    </div>
  );
}
