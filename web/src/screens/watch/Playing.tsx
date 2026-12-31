// The page of one video: the player, and below it what the video is, its chapters and what comes next.

import { Link, useNavigate } from "@tanstack/react-router";
import { useRef } from "react";
import type { Playback } from "../../api/gen/api";
import { usePlayback } from "../../api/watch";
import { clock, published } from "../../lib/format";
import { Player } from "../../player/Player";
import { Card, episodeName } from "../../ui/cards";
import { LoadError, Loading, Tape, useTitle } from "../../ui/parts";
import { cardScope, SortActions } from "../../ui/sorting";
import { Description, WatchedButton } from "./Show";

export function Playing({ id, at }: { id: number; at?: number }) {
  const playback = usePlayback(id);
  const navigate = useNavigate();
  const seek = useRef<(time: number) => void>(undefined);
  useTitle(playback.data?.video.title ?? "Watch");

  if (playback.isPending)
    return (
      <div className="wrap">
        <Loading />
      </div>
    );
  if (playback.isError)
    return (
      <div className="wrap">
        <LoadError error={playback.error} retry={playback.refetch} />
      </div>
    );
  const { data } = playback;
  return (
    <>
      <div className="bg-[#000]">
        <Player
          playback={data}
          start={at ?? data.video.position_seconds}
          seekRef={seek}
          onNext={(next) => navigate({ to: "/watch/$id", params: { id: String(next) }, replace: true })}
        />
      </div>
      <div className="wrap grid gap-x-10 gap-y-7 pt-5 md:grid-cols-[1fr_300px] md:pt-6">
        <About playback={data} />
        <aside className="grid content-start gap-7">
          {data.next && (
            <section aria-labelledby="next">
              <h2 id="next" className="mb-2">
                Next
              </h2>
              <Card card={data.next} sizes="(min-width: 761px) 300px, 100vw" />
            </section>
          )}
          {data.chapters.length > 1 && (
            <Chapters
              chapters={data.chapters}
              onSeek={(time) => {
                seek.current?.(time);
                window.scrollTo({ top: 0, behavior: "smooth" });
              }}
            />
          )}
        </aside>
      </div>
    </>
  );
}

function About({ playback: { video, show_title: show, description } }: { playback: Playback }) {
  return (
    <div className="grid content-start gap-3.5">
      <h1 className="text-[26px] md:text-[30px]">{video.title}</h1>
      <p className="flex flex-wrap items-center gap-x-3.5 gap-y-1.5 text-mute">
        {show && video.show_key ? (
          <Link
            to="/watch/show"
            search={{ library: video.library_id, key: video.show_key }}
            className="font-bold text-ink"
          >
            {show}
          </Link>
        ) : (
          video.channel && <b className="text-ink">{video.channel}</b>
        )}
        <span>{video.published_at ? published(video.published_at) : episodeName(video)}</span>
        <Tape id={video.library_id} />
      </p>
      <div className="flex flex-wrap gap-2">
        <WatchedButton card={video} isWide />
        <SortActions
          scope={cardScope(video)}
          archived={video.archived}
          insideShow={video.show_archived}
          group={video.group_id}
        />
        <Link to="." search={(old) => ({ ...old, item: video.item_id })} resetScroll={false} className="btn">
          File and source
        </Link>
      </div>
      {description && <Description text={description} />}
    </div>
  );
}

function Chapters({ chapters, onSeek }: { chapters: Playback["chapters"]; onSeek: (time: number) => void }) {
  return (
    <section aria-labelledby="chapters">
      <h2 id="chapters" className="mb-1">
        Chapters
      </h2>
      <ol>
        {chapters.map(({ start_seconds: start, title }, index) => (
          <li key={start} className="border-t border-line">
            <button
              type="button"
              className="grid min-h-11 w-full grid-cols-[62px_1fr] items-center py-1.5 text-left hover:underline"
              onClick={() => onSeek(start)}
            >
              <span className="text-mute">{clock(start)}</span>
              <span>{title || `Chapter ${index + 1}`}</span>
            </button>
          </li>
        ))}
      </ol>
    </section>
  );
}
