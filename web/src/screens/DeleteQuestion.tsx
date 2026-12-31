// The question before many videos or whole shows are deleted. It names every video that goes and every one that
// stays. The answer carries exactly those, and the server refuses it if anything has changed since.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { ApiError, request } from "../api/client";
import type {
  DeletePlan,
  DeleteRequest,
  DeleteScope,
  PlannedVideo,
  ShowFile,
  ShownVideo,
  Status,
} from "../api/gen/api";
import { keys } from "../api/queries";
import { watchKey } from "../api/watch";
import { bytes, count, published } from "../lib/format";
import { toast } from "../ui/messages";
import { FormError, Loading } from "../ui/parts";
import { type Selection, SelectionBar } from "../ui/selecting";
import { SortActions } from "../ui/sorting";
import { Refile } from "./Refile";

/** A press meant for what was here before must not delete anything. */
const REST_MS = 600;

/** The bar under a selection, and the question it leads to. */
export function DeleteSelected<T>({
  selection,
  scopeOf,
  nameOf,
  sort,
}: {
  sort?: { watched: boolean; archived?: boolean; insideShow?: boolean };
  selection: Selection<T>;
  scopeOf: (picked: T[]) => DeleteScope;
  nameOf: (picked: T[]) => string;
}) {
  const [asked, ask] = useState<{ scope: DeleteScope; name: string }>();
  const { picked } = selection;
  return (
    <>
      <SelectionBar
        actions={sort && <SortActions scope={scopeOf(picked)} {...sort} done={selection.stop} />}
        move={
          <Refile
            compact
            disabled={!picked.length}
            scope={{ selection: scopeOf(picked) }}
            started={selection.stop}
          />
        }
        selection={selection}
        remove={() => ask({ scope: scopeOf(picked), name: nameOf(picked) })}
      />
      {asked && <DeleteQuestion {...asked} close={() => ask(undefined)} started={selection.stop} />}
    </>
  );
}

/** Asks in a sheet over the page. `started` is called after a yes, and `close` in any case. */
export function DeleteQuestion({
  scope,
  name,
  close,
  started,
}: {
  scope: DeleteScope;
  /** What goes, such as "3 videos" or a show's title. */
  name: string;
  close: () => void;
  started: () => void | Promise<void>;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const client = useQueryClient();
  const planKey = [...keys.deletePlan, scope];
  const plan = useQuery({
    queryKey: planKey,
    queryFn: ({ signal }) => request<DeletePlan>("POST", "/delete-preview", scope, signal),
    // It is asked afresh each time, and never changes under the reader's eyes.
    gcTime: 0,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const start = useMutation({
    mutationFn: (agreed: DeleteRequest["agreed"]) =>
      request<Status>("POST", "/deletions", { scope, agreed } satisfies DeleteRequest),
    onSuccess: async (status, { goes, ticked }) => {
      client.setQueryData(keys.status, status);
      close();
      // First away from a page that is about to be gone, or it would ask for it once more.
      await started();
      for (const queryKey of [keys.home, keys.items, keys.subscriptions, watchKey])
        client.invalidateQueries({ queryKey });
      const number = goes.length + ticked.length;
      toast(number ? `Deleting ${count(number, "video")}.` : "Unsubscribed. No video was deleted.");
    },
    onError: (error) => {
      if (error instanceof ApiError && error.delete) client.setQueryData(planKey, error.delete);
    },
  });
  useEffect(() => {
    if (!dialog.current?.open) dialog.current?.showModal();
  }, []);
  return (
    <dialog
      ref={dialog}
      className="sheet"
      aria-labelledby="delete-title"
      onClose={close}
      onCancel={(event) => start.isPending && event.preventDefault()}
    >
      <div className="flex min-h-full flex-col">
        <h2 id="delete-title" className="px-4 pt-5 text-[26px] leading-[1.1] md:px-6">
          Delete {name}?
        </h2>
        {plan.data ? (
          <Answer
            // A fresh plan starts without the old ticks, and its button rests again.
            key={plan.dataUpdatedAt}
            plan={plan.data}
            error={start.error}
            isBusy={start.isPending}
            agree={start.mutate}
            refuse={() => dialog.current?.close()}
          />
        ) : (
          <div className="px-4 pb-10 md:px-6">
            {plan.isError ? <FormError error={plan.error} /> : <Loading>Looking at the files</Loading>}
            <p className="mt-4 text-right">
              <button type="button" className="btn" onClick={() => dialog.current?.close()}>
                Go back
              </button>
            </p>
          </div>
        )}
      </div>
    </dialog>
  );
}

function Answer({
  plan,
  error,
  isBusy,
  agree,
  refuse,
}: {
  plan: DeletePlan;
  error: Error | null;
  isBusy: boolean;
  agree: (agreed: DeleteRequest["agreed"]) => void;
  refuse: () => void;
}) {
  const [ticked, setTicked] = useState<ReadonlySet<number>>(new Set());
  const isReady = useRest();
  const safe = useRef<HTMLButtonElement>(null);
  useEffect(() => safe.current?.focus({ preventScroll: true }), []);
  const also = plan.choose.filter((video) => ticked.has(video.item_id));
  const number = plan.goes.length + also.length;
  const isPossible = number > 0 || plan.choose.length > 0 || plan.subscriptions.length > 0;
  const send = () =>
    agree({
      goes: asShown(plan.goes),
      ticked: asShown(also),
      stays: asShown([...plan.stays, ...plan.choose.filter((video) => !ticked.has(video.item_id))]),
    });
  return (
    <>
      <div className="grid gap-5 px-4 pt-4 pb-6 md:px-6">
        <FormError error={error} />
        <Summary plan={plan} also={also} />
        <Titles name="Videos that go" videos={plan.goes} />
        <Choices videos={plan.choose} ticked={ticked} setTicked={setTicked} />
        <Staying videos={plan.stays} />
        <Files paths={plan.left_files}>
          These files stay. dlish did not write them, or someone has changed or moved some of the video’s
          files:
        </Files>
        <ShowFiles files={plan.show_files} />
        {plan.is_unsure && (
          <p>
            Some of these videos are from before dlish noted which files it wrote itself. If a file beside
            them is your own, move it away first.
          </p>
        )}
      </div>
      {/* The safe button is where the finger just pressed Delete. The other one is on the far side. */}
      <p className="sticky bottom-0 mt-auto flex flex-wrap justify-between gap-2 border-t border-line bg-bg px-4 pt-3 pb-[calc(12px+env(safe-area-inset-bottom))] md:px-6">
        {isPossible ? (
          <button
            type="button"
            className="btn"
            disabled={isBusy || !isReady || (!number && !plan.subscriptions.length)}
            onClick={send}
          >
            {number || !plan.subscriptions.length ? `Delete ${count(number, "video")}` : "Unsubscribe"}
          </button>
        ) : (
          <span />
        )}
        <button ref={safe} type="button" className="btn btn-go" disabled={isBusy} onClick={refuse}>
          {isPossible ? "Keep everything" : "Go back"}
        </button>
      </p>
    </>
  );
}

/** Names videos for the answer, and says what was said of them. */
const asShown = (videos: PlannedVideo[]): ShownVideo[] =>
  videos.map(({ item_id, key, has_files }) => ({ item_id, key, has_files }));

/** False for a moment after something appeared. */
function useRest(): boolean {
  const [isReady, setReady] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setReady(true), REST_MS);
    return () => clearTimeout(timer);
  }, []);
  return isReady;
}

function Summary({ plan, also }: { plan: DeletePlan; also: PlannedVideo[] }) {
  const going = [...plan.goes, ...also];
  const waiting = going.filter((video) => video.is_waiting && !video.has_files).length;
  const size = going.reduce((sum, video) => sum + video.size_bytes, 0);
  return (
    <div role="status" className="grid gap-2">
      {going.length ? (
        <p>
          <b>
            This deletes {count(going.length, "video")} and frees {bytes(size)}. This cannot be undone.
          </b>{" "}
          dlish does not fetch them again unless you ask.
        </p>
      ) : (
        <p>
          <b>{plan.choose.length ? "This deletes nothing unless you tick it." : "No video would go."}</b>
        </p>
      )}
      {waiting > 0 && (
        <p>
          {waiting === going.length
            ? "None of this is downloaded yet, so it only leaves the queue."
            : `${count(waiting, "of them is", "of them are")} not downloaded yet and only ${waiting === 1 ? "leaves" : "leave"} the queue.`}
        </p>
      )}
      {plan.subscriptions.length > 0 && <p>It ends your subscription to {listed(plan.subscriptions)}.</p>}
    </div>
  );
}

/** "A", "A and B" or "A, B and C". */
const listed = (names: string[]) => new Intl.ListFormat("en-GB").format(names);

const about = (video: PlannedVideo) =>
  [
    video.published_at && published(video.published_at),
    video.is_waiting &&
      (video.has_files ? "Waits to be downloaded again. Its old files go" : "Not downloaded yet"),
    video.has_files && bytes(video.size_bytes),
  ]
    .filter(Boolean)
    .join(", ");

const ROW =
  "border-t border-line py-2 wrap-anywhere [contain-intrinsic-size:auto_58px] [content-visibility:auto]";

/** A list that scrolls by itself, so that hundreds of titles do not push the buttons away. */
function Scrolling({ name, children }: { name: string; children: ReactNode }) {
  return (
    // biome-ignore lint/a11y/noNoninteractiveTabindex: without it the keyboard cannot scroll the list.
    <section aria-label={name} tabIndex={0} className="max-h-[40vh] overflow-y-auto border-b border-line">
      <ul>{children}</ul>
    </section>
  );
}

function Titles({ name, videos }: { name: string; videos: PlannedVideo[] }) {
  if (!videos.length) return null;
  return (
    <Scrolling name={name}>
      {videos.map((video) => (
        <li key={video.item_id} className={ROW}>
          {video.title}
          <span className="block text-[13px] text-mute">{about(video)}</span>
        </li>
      ))}
    </Scrolling>
  );
}

function Choices({
  videos,
  ticked,
  setTicked,
}: {
  videos: PlannedVideo[];
  ticked: ReadonlySet<number>;
  setTicked: (ticked: ReadonlySet<number>) => void;
}) {
  if (!videos.length) return null;
  const isAll = ticked.size === videos.length;
  const toggle = (id: number) => {
    const next = new Set(ticked);
    if (!next.delete(id)) next.add(id);
    setTicked(next);
  };
  return (
    <div>
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h3>
          {videos.length === 1
            ? "1 video stays unless you tick it"
            : `${videos.length.toLocaleString("en")} videos stay unless you tick them`}
        </h3>
        <button
          type="button"
          className="btn"
          onClick={() => setTicked(new Set(isAll ? [] : videos.map((video) => video.item_id)))}
        >
          {isAll ? "Tick none" : "Tick all"}
        </button>
      </div>
      <Scrolling name="Videos to choose">
        {videos.map((video) => (
          <li key={video.item_id} className={ROW}>
            <label className="flex min-h-11 cursor-pointer items-center gap-3">
              <input
                type="checkbox"
                className="tick"
                checked={ticked.has(video.item_id)}
                onChange={() => toggle(video.item_id)}
              />
              <span>
                {video.title}
                <span className="block text-[13px] text-mute">
                  {video.archived && <b>Archived </b>}
                  {video.wanted_by.length > 0
                    ? `Also wanted by ${listed(video.wanted_by)}`
                    : video.is_asked
                      ? "Someone added it by its own link"
                      : null}
                </span>
              </span>
            </label>
          </li>
        ))}
      </Scrolling>
    </div>
  );
}

const STAYS: Record<string, string> = {
  changed: "Its file is not as dlish left it: someone changed or replaced it",
  missing: "Its file is not where dlish put it",
  unseen: "dlish cannot look at its files. They may be in a folder it may not read",
  filing: "It is being put into the library, or that stopped half way",
};

function Staying({ videos }: { videos: PlannedVideo[] }) {
  if (!videos.length) return null;
  return (
    <div>
      <h3 className="mb-2">{count(videos.length, "video stays", "videos stay")}</h3>
      <Scrolling name="Videos that stay">
        {videos.map((video) => (
          <li key={video.item_id} className={ROW}>
            {video.title}
            <span className="block text-[13px] text-mute">{STAYS[video.why ?? ""]}</span>
          </li>
        ))}
      </Scrolling>
    </div>
  );
}

function Files({ paths, children }: { paths: string[]; children: ReactNode }) {
  if (!paths.length) return null;
  return (
    <div>
      <p>{children}</p>
      <ul className="mt-1 grid gap-1">
        {paths.map((path) => (
          <li key={path}>
            <code>{path}</code>
          </li>
        ))}
      </ul>
    </div>
  );
}

function ShowFiles({ files }: { files: ShowFile[] }) {
  const paths = (goes: boolean) => files.filter((file) => file.goes === goes).map((file) => file.path);
  return (
    <>
      <Files paths={paths(true)}>These go as well, but only if no video of their show is left:</Files>
      <Files paths={paths(false)}>
        These files of the show stay. dlish did not write them, does not know who did, cannot look at them, or
        someone has changed them:
      </Files>
    </>
  );
}
