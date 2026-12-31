// Searching what is on disk, down to the words that are said. A line that was found opens the video there.
import { Link, useNavigate } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import type { FoundVideo, Moment, TextPart } from "../../api/gen/api";
import { useSearch } from "../../api/watch";
import { clock, count } from "../../lib/format";
import { SEARCH_BOX } from "../../lib/keys";
import { Card, CardLink, CardPicture } from "../../ui/cards";
import { LoadError, Loading } from "../../ui/parts";
import { CardMenu } from "../../ui/sorting";

/** Long enough to skip the letters of a word, short enough not to notice. */
const TYPING_MS = 180;

export function SearchBox({ words }: { words: string }) {
  const navigate = useNavigate();
  const [typed, setTyped] = useState(words);
  const sent = useRef(words);
  // The address may change by itself, with the back button or a link to Watch.
  useEffect(() => {
    if (words !== sent.current) setTyped(words);
    sent.current = words;
  }, [words]);
  useEffect(() => {
    const wanted = typed.trim();
    if (wanted === sent.current) return;
    const timer = setTimeout(() => {
      sent.current = wanted;
      navigate({ to: "/watch", search: (old) => ({ ...old, q: wanted || undefined }), replace: true });
    }, TYPING_MS);
    return () => clearTimeout(timer);
  }, [typed, navigate]);
  return (
    <search className="mb-6 block">
      <label htmlFor={SEARCH_BOX} className="sr-only">
        Search titles, channels and what is said
      </label>
      <input
        id={SEARCH_BOX}
        type="search"
        className="field w-full md:max-w-[560px]"
        placeholder="Search titles, channels and what is said"
        aria-keyshortcuts="/"
        autoComplete="off"
        enterKeyHint="search"
        maxLength={100}
        value={typed}
        onChange={(event) => setTyped(event.target.value)}
      />
    </search>
  );
}

const sentence = (text: string) => text.charAt(0).toUpperCase() + text.slice(1);

export function Results({ words }: { words: string }) {
  const found = useSearch(words);
  if (found.isPending) return <Loading />;
  if (found.isError) return <LoadError error={found.error} retry={found.refetch} />;
  const { shows, videos, more, unread, unreadable } = found.data;
  // What was found for other words stays in sight until the answer comes, and must not pass for it.
  const isOld = found.isPlaceholderData;
  if (isOld && !shows.length && !videos.length) return <Loading />;
  const total = [
    shows.length > 0 && count(shows.length, "show"),
    videos.length > 0 && (more ? `the best ${videos.length} videos` : count(videos.length, "video")),
  ].filter(Boolean);
  return (
    <>
      <p role="status" className="mb-4 text-mute">
        {isOld
          ? `Searching for “${words}”.`
          : total.length
            ? `${sentence(total.join(" and "))}.`
            : `Nothing on disk has “${words}”.`}
        {!isOld && more && " Another word narrows it down."}
        {!isOld && unread > 0 && ` Chapters and subtitles of ${count(unread, "video")} are still to be read.`}
        {!isOld &&
          unreadable > 0 &&
          ` Chapters or subtitles of ${count(unreadable, "video")} could not be read.`}
      </p>
      <div aria-busy={isOld} className={isOld ? "opacity-50" : ""}>
        {shows.length > 0 && (
          <ul aria-label="Shows" className="strip mb-7">
            {shows.map((show) => (
              <li key={show.item_id}>
                <Card card={show} sizes="280px" />
              </li>
            ))}
          </ul>
        )}
        <ol aria-label="Videos">
          {videos.map((video) => (
            <Result key={video.video.item_id} found={video} />
          ))}
        </ol>
      </div>
    </>
  );
}

function Result({ found: { video, moments } }: { found: FoundVideo }) {
  return (
    <li className="grid grid-cols-[132px_1fr] items-start gap-x-3 border-t border-line py-3 md:grid-cols-[220px_1fr] md:gap-x-5">
      <CardLink card={video}>
        <CardPicture card={video} sizes="(min-width: 761px) 220px, 132px" />
        <span className="sr-only">{video.title}</span>
      </CardLink>
      <div className="min-w-0">
        <div className="float-right">
          <CardMenu card={video} />
        </div>
        <h2 className="text-[17px] md:text-[19px]">
          <CardLink card={video}>{video.title}</CardLink>
        </h2>
        <p className="truncate text-[13px] text-mute">{video.channel}</p>
        {moments.length > 0 && (
          <ul className="mt-1.5">
            {moments.map((moment) => (
              // Subtitles in two languages may both have a line at this time. The server never sends the same one twice.
              <li
                key={`${moment.kind} ${moment.start_seconds} ${moment.text.map(({ text }) => text).join("")}`}
              >
                <MomentLine id={video.item_id} moment={moment} />
              </li>
            ))}
          </ul>
        )}
      </div>
    </li>
  );
}

function MomentLine({ id, moment: { kind, start_seconds: start, text } }: { id: number; moment: Moment }) {
  if (kind === "description")
    return (
      <p className="py-1 text-mute">
        <Marked text={text} />
      </p>
    );
  return (
    <Link
      to="/watch/$id"
      params={{ id: String(id) }}
      search={{ t: Math.floor(start) }}
      className="grid min-h-11 grid-cols-[auto_1fr] items-center gap-x-3 py-1 no-underline hover:underline md:min-h-9"
    >
      <span className="text-mute">{clock(start)}</span>
      <span>
        {kind === "chapter" && <b>Chapter: </b>}
        <Marked text={text} />
      </span>
    </Link>
  );
}

/** Text with the found words marked. It comes in parts, never as HTML. */
const Marked = ({ text }: { text: TextPart[] }) =>
  text.map((part, index) =>
    // biome-ignore lint/suspicious/noArrayIndexKey: the parts of a line never move.
    part.is_match ? <mark key={index}>{part.text}</mark> : <span key={index}>{part.text}</span>,
  );
