import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useEffect, useState } from "react";
import { request, requestPage } from "../../api/client";
import type { SortRequest, VideoGroup, WatchCard } from "../../api/gen/api";
import { watchKey } from "../../api/watch";
import { clock, count } from "../../lib/format";
import { CardPicture, isShow } from "../../ui/cards";
import { LoadError, Loading, useTitle } from "../../ui/parts";
import { cardScope, GroupSheet, useGroups } from "../../ui/sorting";

// Take a snapshot before sorting. Removing a card shifts every later page.
async function unsorted(library?: number) {
  const cards: WatchCard[] = [];
  for (let page = 1; ; page++) {
    const { data, meta } = await requestPage<WatchCard[]>(
      `/watch/cards?group=none&channels=true&page=${page}${library ? `&library=${library}` : ""}`,
    );
    cards.push(...data);
    if (!data.length || page * meta.per_page >= meta.total) return cards;
  }
}

export function SortPage({ library }: { library?: number }) {
  useTitle("Sort videos");
  const queue = useQuery({ queryKey: ["sorting", library], queryFn: () => unsorted(library), gcTime: 0 });
  const groups = useGroups(library);
  return (
    <div className="wrap max-w-2xl py-5">
      <div className="mb-4 flex items-center justify-between">
        <h1>Sort videos</h1>
        <Link className="btn btn-text" to="/watch" search={{ library }}>
          Back to Watch
        </Link>
      </div>
      {queue.isError ? (
        <LoadError error={queue.error} retry={queue.refetch} />
      ) : groups.isError ? (
        <LoadError error={groups.error} retry={groups.refetch} />
      ) : queue.data && groups.data ? (
        <Deck key={library} initial={queue.data} groups={groups.data.groups} />
      ) : (
        <Loading />
      )}
    </div>
  );
}

type Offer = { others: WatchCard[]; group_id: number; channel: string };
type Step = { cards: WatchCard[]; undo?: SortRequest; message: string; offer?: Offer };
function Deck({ initial, groups }: { initial: WatchCard[]; groups: VideoGroup[] }) {
  const client = useQueryClient();
  const [total] = useState(initial.length);
  const [cards, setCards] = useState(initial);
  const [first] = cards;
  const [step, setStep] = useState<Step>();
  const [adding, add] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const offer = step?.offer;
  async function act(body?: SortRequest, also = false, undo = false) {
    if (busy) return;
    setBusy(true);
    setProblem("");
    try {
      const previous = body ? await request<SortRequest>("PUT", "/watch/sort", body) : undefined;
      if (undo && step) {
        setCards(step.cards);
        setStep(undefined);
        return;
      }
      if (!first) return;
      const next = also ? cards.filter((c) => !offer?.others.includes(c)) : cards.slice(1);
      const others =
        body?.group_id && first.channel_key && first.channel && !isShow(first) && !also
          ? next.filter((c) => !isShow(c) && c.channel_key === first.channel_key)
          : [];
      setStep({
        cards,
        undo: previous,
        message: also
          ? "Grouped the other videos."
          : !body
            ? "Skipped."
            : body.archived
              ? "Archived."
              : body.watched
                ? "Marked as watched."
                : "Grouped.",
        offer:
          others.length && body?.group_id
            ? { others, channel: first.channel, group_id: body.group_id }
            : undefined,
      });
      setCards(next);
    } catch (e) {
      setProblem((e as Error).message);
    } finally {
      setBusy(false);
      if (body) void client.invalidateQueries({ queryKey: watchKey });
    }
  }
  function choose(group_id: number) {
    add(false);
    if (first) void act({ scope: cardScope(first), group_id });
  }
  function mark(part: SortRequest) {
    if (first) void act({ scope: cardScope(first), ...part });
  }
  useEffect(() => {
    function keydown(e: KeyboardEvent) {
      if (
        e.metaKey ||
        e.ctrlKey ||
        e.altKey ||
        e.repeat ||
        adding ||
        busy ||
        document.querySelector("dialog[open]") ||
        (e.target instanceof HTMLElement && e.target.closest("input,textarea,select,[contenteditable]"))
      )
        return;
      const key = e.key.toLowerCase();
      const group = groups[Number(key) - 1];
      if (key === "u" && step) void act(step.undo, false, true);
      else if (!first) return;
      else if (group && /^[1-9]$/.test(key)) choose(group.id);
      else if (key === "n") add(true);
      else if (key === "a") mark({ archived: true });
      else if (key === "w") mark({ watched: true });
      else if (key === "s" || key === "arrowright") void act();
      else return;
      e.preventDefault();
    }
    window.addEventListener("keydown", keydown);
    return () => window.removeEventListener("keydown", keydown);
  });
  return (
    <div className="grid min-w-0 gap-3">
      <div className="flex min-h-11 flex-wrap items-center justify-between gap-2" role="status">
        <strong>
          {cards.length} of {total} left
        </strong>
        {step && (
          <span>
            {step.message}{" "}
            <button
              type="button"
              className="btn btn-text"
              disabled={busy}
              onClick={() => act(step.undo, false, true)}
            >
              Undo
            </button>
          </span>
        )}
      </div>
      {problem && <p role="alert">{problem}</p>}
      {offer && (
        <button
          type="button"
          className="btn py-2 [overflow-wrap:anywhere]"
          disabled={busy}
          onClick={() =>
            act({ scope: { item_ids: offer.others.map((c) => c.item_id) }, group_id: offer.group_id }, true)
          }
        >
          Also {offer.others.length} more from {offer.channel}
        </button>
      )}
      {first ? (
        <>
          <CardPicture card={first} sizes="640px" />
          <div aria-live="polite">
            <h2>{first.title}</h2>
            <p className="text-mute">
              {first.channel}{" "}
              {first.episodes
                ? count(first.episodes, "episode")
                : first.duration_seconds > 0
                  ? clock(first.duration_seconds)
                  : ""}
            </p>
          </div>
          <fieldset disabled={busy} className="grid min-w-0 grid-cols-2 gap-2 sm:grid-cols-3">
            {groups.map((g, i) => (
              <button
                type="button"
                className="btn min-w-0 py-2 [overflow-wrap:anywhere]"
                key={g.id}
                onClick={() => choose(g.id)}
              >
                {i < 9 && <kbd className="text-sm text-mute">{i + 1}</kbd>}
                <bdi>{g.name}</bdi>
              </button>
            ))}
            <button className="btn" type="button" onClick={() => add(true)}>
              New group
            </button>
            <button className="btn" type="button" onClick={() => mark({ archived: true })}>
              Archive
            </button>
            <button className="btn" type="button" onClick={() => mark({ watched: true })}>
              Watched
            </button>
            <button className="btn" type="button" onClick={() => act()}>
              Skip
            </button>
          </fieldset>
          <p className="hidden text-sm text-mute md:block">
            1–9 Group · N New group · A Archive · W Watched · S or → Skip · U Undo
          </p>
          {adding && <GroupSheet create choose={choose} close={() => add(false)} />}
        </>
      ) : (
        <p>
          You’ve reached the end of this list. <Link to="/watch">Back to Watch</Link>
        </p>
      )}
    </div>
  );
}
