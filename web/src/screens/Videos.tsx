// Everything dlish knows, searched and filtered. The queue and the history are both views of this.
import { useNavigate } from "@tanstack/react-router";
import { useEffect, useState } from "react";
import type { Item } from "../api/gen/api";
import { type ItemSearch, useItems, useLibraries } from "../api/queries";
import { bytes, count } from "../lib/format";
import { explainItem } from "../ui/jobs";
import { Field, LoadError, Loading, useTitle } from "../ui/parts";
import { Selectable, SelectButton, useSelection } from "../ui/selecting";
import { EarlierCopy, hasEarlierCopy, percentOf, VideoRow } from "../ui/video";
import { DeleteSelected } from "./DeleteQuestion";
import { ImportVideos } from "./Import";

const STATES: [string, string][] = [
  ["", "Everything"],
  ["have", "Arrived"],
  ["wanted", "In the queue"],
  ["missing", "Gone from disk"],
  ["deleted", "Deleted"],
  ["ignored", "Skipped"],
];

const TYPING_MS = 250;

export function Videos({ search }: { search: ItemSearch }) {
  const navigate = useNavigate();
  const { data: libraries = [] } = useLibraries();
  const found = useItems(search);
  const [words, setWords] = useState(search.q ?? "");
  useTitle("Everything");

  const change = (part: ItemSearch, replace = false) =>
    navigate({
      to: "/videos",
      search: (old) => ({ ...old, page: undefined, ...part }),
      replace,
      resetScroll: !replace,
    });

  // Searching while typing, but not for every letter, and without a history entry for each.
  useEffect(() => {
    if (words === (search.q ?? "")) return;
    const timer = setTimeout(() => change({ q: words || undefined }, true), TYPING_MS);
    return () => clearTimeout(timer);
  });

  const { total = 0, page = 1, per_page: perPage = 1 } = found.data?.meta ?? {};
  const selection = useSelection(found.data?.data.filter(canGo) ?? [], ({ id }) => id);
  const pages = Math.max(1, Math.ceil(total / perPage));
  return (
    <div className="wrap pt-7">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h1>Everything</h1>
        <ImportVideos />
      </div>
      <div className="my-5 grid gap-4 md:grid-cols-[2fr_1fr_1fr]">
        <Field label="Search titles and channels">
          {(ids) => (
            <input
              {...ids}
              type="search"
              className="field"
              value={words}
              onChange={(event) => setWords(event.target.value)}
            />
          )}
        </Field>
        <Field label="Show">
          {(ids) => (
            <select
              {...ids}
              className="field"
              value={search.state ?? ""}
              onChange={(event) => change({ state: event.target.value || undefined })}
            >
              {STATES.map(([state, name]) => (
                <option key={state} value={state}>
                  {name}
                </option>
              ))}
            </select>
          )}
        </Field>
        <Field label="Library">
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
      </div>
      {found.isPending ? (
        <Loading />
      ) : found.isError ? (
        <LoadError error={found.error} retry={found.refetch} />
      ) : (
        <>
          <h2 className="sr-only">Videos</h2>
          <div className="flex items-center justify-between gap-4 border-t border-line py-3">
            <p role="status" className="text-mute">
              {total ? count(total, "video") : "Nothing matches. Try fewer words, or show everything."}
            </p>
            <SelectButton selection={selection} />
          </div>
          <ul className="grid gap-x-7 gap-y-4 md:grid-cols-2">
            {found.data.data.map((item) => (
              <li key={item.id}>
                <Selectable
                  selection={selection}
                  one={canGo(item) ? item : undefined}
                  name={item.media.title}
                >
                  <VideoRow
                    item={item}
                    isGrey={isProblem(item) || hasEarlierCopy(item)}
                    percent={item.job ? percentOf(item) : undefined}
                  >
                    <StateLine item={item} />
                  </VideoRow>
                </Selectable>
              </li>
            ))}
          </ul>
          <DeleteSelected
            selection={selection}
            scopeOf={(picked) => ({ item_ids: picked.map(({ id }) => id) })}
            nameOf={(picked) => count(picked.length, "video")}
          />
          {pages > 1 && (
            <nav aria-label="Pages" className="mt-6 flex items-center gap-4 border-t border-line pt-4">
              <button
                type="button"
                className="btn"
                disabled={page <= 1}
                onClick={() => change({ page: page - 1 })}
              >
                Newer
              </button>
              <span>
                Page {page} of {pages}
              </span>
              <button
                type="button"
                className="btn"
                disabled={page >= pages}
                onClick={() => change({ page: page + 1 })}
              >
                Older
              </button>
            </nav>
          )}
        </>
      )}
    </div>
  );
}

/** Whether there is anything to delete: files, a note of files that are gone, or a place in the queue. */
const canGo = (item: Item) =>
  item.state === "have" || item.state === "missing" || Boolean(item.job) || hasEarlierCopy(item);

const isProblem = ({ state, job }: Item) =>
  job?.state === "needs_user" || state === "missing" || state === "deleted" || state === "ignored";

/** One line on where an item stands, for a list that mixes them all. */
export function StateLine({ item }: { item: Item }) {
  const { job, state } = item;
  if (job?.error_class)
    return <p className={job.state === "needs_user" ? "problem" : ""}>{explainItem(item).label}</p>;
  const percent = percentOf(item);
  if (job?.state === "running")
    return <p>{percent === undefined ? "Downloading" : `Downloading, ${percent}%`}</p>;
  if (job) return <p className="text-mute">{percent ? `In the queue, ${percent}% done` : "In the queue"}</p>;
  if (hasEarlierCopy(item)) return <EarlierCopy item={item} />;
  if (state === "missing") return <p className="problem">Gone from disk</p>;
  if (state === "deleted") return <p className="text-mute">Deleted</p>;
  if (state === "ignored") return <p className="text-mute">Skipped</p>;
  return (
    <p className="text-[13px] text-mute">
      {bytes(item.files.reduce((sum, file) => sum + file.size_bytes, 0))}
    </p>
  );
}
