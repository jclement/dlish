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

type Offer = { key: string; group_id: number; name: string; channel: string };
type Step = { previous?: Step; removed: WatchCard[]; undo?: SortRequest; message: string; offer?: Offer };
function Deck({ initial, groups }: { initial: WatchCard[]; groups: VideoGroup[] }) {
  const client = useQueryClient();
  const [order] = useState(initial);
  const [cards, setCards] = useState(initial);
  const [first] = cards;
  const [step, setStep] = useState<Step>();
  const [adding, add] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const offer = step?.offer;
  const others = offer ? cards.filter((c) => !isShow(c) && c.channel_key === offer.key) : [];
  async function act(
    body?: SortRequest,
    { also, undo, name }: { also?: boolean; undo?: boolean; name?: string } = {},
  ) {
    if (busy) return;
    setBusy(true);
    setProblem("");
    try {
      const previous = body ? await request<SortRequest>("PUT", "/watch/sort", body) : undefined;
      if (undo && step) {
        // Keep only the cards removed at each step, in case a channel was scattered through the list.
        const remaining = new Set([...cards, ...step.removed]);
        setCards(order.filter((c) => remaining.has(c)));
        setStep(step.previous);
        return;
      }
      if (!first) return;
      const removed = also ? others : [first];
      const gone = new Set(removed);
      setStep({
        previous: step,
        removed,
        undo: previous,
        message: name
          ? `In ${name}.`
          : !body
            ? "Skipped."
            : body.archived
              ? "Archived."
              : "Marked as watched.",
        offer:
          !also && name && body?.group_id && first.channel_key && first.channel && !isShow(first)
            ? { key: first.channel_key, name, channel: first.channel, group_id: body.group_id }
            : undefined,
      });
      setCards(cards.filter((c) => !gone.has(c)));
    } catch (e) {
      setProblem((e as Error).message);
    } finally {
      setBusy(false);
      if (body) void client.invalidateQueries({ queryKey: watchKey });
    }
  }
  function choose(group_id: number, name: string) {
    add(false);
    if (first) void act({ scope: cardScope(first), group_id }, { name });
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
      if (key === "u" && step) void act(step.undo, { undo: true });
      else if (!first) return;
      else if (group && /^[1-9]$/.test(key)) choose(group.id, group.name);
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
          {cards.length} of {order.length} left
        </strong>
        {step && (
          <span>
            {step.message}{" "}
            <button
              type="button"
              className="btn btn-text"
              disabled={busy}
              onClick={() => act(step.undo, { undo: true })}
            >
              Undo
            </button>
          </span>
        )}
      </div>
      {problem && <p role="alert">{problem}</p>}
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
                onClick={() => choose(g.id, g.name)}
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
              Mark as watched
            </button>
            <button className="btn" type="button" onClick={() => act()}>
              Skip
            </button>
          </fieldset>
          {offer && others.length > 0 && (
            <button
              type="button"
              className="btn py-2 [overflow-wrap:anywhere]"
              disabled={busy}
              onClick={() =>
                act(
                  { scope: { item_ids: others.map((c) => c.item_id) }, group_id: offer.group_id },
                  { also: true, name: offer.name },
                )
              }
            >
              Also {others.length} more from {offer.channel}
            </button>
          )}

          <p className="hidden text-sm text-mute md:block">
            1–9 Group · N New group · A Archive · W Mark as watched · S or → Skip · U Undo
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
