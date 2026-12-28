// A preview stays still while someone reads it. The server compares the
// token with a fresh plan on confirmation, including every sidecar.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { ApiError, request } from "../api/client";
import type { MovePlan, MoveScope, Status } from "../api/gen/api";
import { keys, useLibraries, useStatus } from "../api/queries";
import { count } from "../lib/format";
import { toastError } from "../ui/messages";
import { FormError, Loading } from "../ui/parts";

export function Refile({
  scope,
  compact = false,
  disabled = false,
  started,
}: {
  scope: MoveScope;
  compact?: boolean;
  disabled?: boolean;
  started?: () => void;
}) {
  const [asked, ask] = useState<MoveScope>();
  return (
    <>
      <button type="button" className="btn" disabled={disabled} onClick={() => ask(scope)}>
        {compact ? "Move" : "Move videos"}
      </button>
      {asked && <Question initial={asked} close={() => ask(undefined)} started={started} />}
    </>
  );
}

function Question({
  initial,
  close,
  started,
}: {
  initial: MoveScope;
  close: () => void;
  started: (() => void) | undefined;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [mode, choose] = useState("names");
  const [target, setTarget] = useState(0);
  const libraries = useLibraries();
  const client = useQueryClient();
  const scope = { ...initial, target: mode === "another" ? target : 0, rules: mode === "rules" };
  const key = ["move-preview", mode, scope];
  const preview = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => request<MovePlan>("POST", "/move-preview", scope, signal),
    gcTime: 0,
    staleTime: Infinity,
    enabled: mode !== "another" || target !== 0,
  });
  const start = useMutation({
    mutationFn: (token: string) => request<Status>("POST", "/moves", { scope, token }),
    onSuccess: (status) => {
      client.setQueryData(keys.status, status);
      close();
      started?.();
    },
    onError: (error) => {
      if (error instanceof ApiError && error.move) {
        client.setQueryData(key, error.move);
        dialog.current?.scrollTo?.(0, 0);
      }
    },
  });
  useEffect(() => {
    if (!dialog.current?.open) dialog.current?.showModal();
  }, []);
  return (
    <dialog
      ref={dialog}
      className="sheet"
      aria-labelledby="move-title"
      onCancel={(event) => start.isPending && event.preventDefault()}
      onClose={close}
    >
      <div className="grid gap-4 p-4 md:p-6">
        <h2 id="move-title">Move videos</h2>
        <p>Other players, including Jellyfin, may forget what you watched. Your place in dlish stays.</p>
        <p>Stop finishes videos already in progress. Completed moves stay in place.</p>
        <label className="grid min-w-0 gap-1">
          Move action
          <select
            className="field w-full min-w-0"
            disabled={start.isPending}
            value={mode}
            onChange={(event) => {
              choose(event.target.value);
              start.reset();
            }}
          >
            <option value="names">Move to the current names</option>
            <option value="another">Move to another library</option>
            <option value="rules">Use current rules</option>
          </select>
        </label>
        {mode === "rules" && (
          <p>
            Videos from a show use its saved library, even if you downloaded once or unsubscribed. Individual
            links follow the first matching rule or go to the default library.
          </p>
        )}
        {mode === "another" && (
          <>
            <label className="grid min-w-0 gap-1">
              Target library
              <select
                className="field w-full min-w-0"
                value={target}
                disabled={start.isPending}
                onChange={(event) => {
                  setTarget(Number(event.target.value));
                  start.reset();
                }}
              >
                <option value={0}>Choose a library</option>
                {libraries.data
                  ?.filter((l) => l.id !== initial.library_id)
                  .map((l) => (
                    <option key={l.id} value={l.id}>
                      {l.name}
                    </option>
                  ))}
              </select>
            </label>
            <FormError error={libraries.error} />
          </>
        )}
        <FormError error={start.error ?? preview.error} />
        {preview.isFetching && <Loading>Checking the files</Loading>}
        {preview.data && <Paths plan={preview.data} />}
      </div>
      <div className="sticky bottom-0 flex flex-wrap justify-end gap-2 border-t border-line bg-bg p-4">
        <button type="button" className="btn" disabled={start.isPending} onClick={close}>
          Go back
        </button>
        {preview.data && (
          <Confirm
            key={preview.dataUpdatedAt}
            plan={preview.data}
            busy={start.isPending}
            agree={start.mutate}
          />
        )}
      </div>
    </dialog>
  );
}

function Paths({ plan }: { plan: MovePlan }) {
  const blocked = plan.videos.filter((v) => v.why).length;
  return (
    <>
      <p role="status">
        <b>{plan.videos.length - blocked} to move</b> · {plan.stay} already in place · {blocked} cannot move
      </p>
      {plan.videos.some((v) => v.removes && !v.why) && (
        <p>For moves between libraries, we compare each copy byte for byte before we remove the originals.</p>
      )}
      <ul className="min-w-0 divide-y divide-line">
        {plan.videos.map((video) => (
          <li key={video.id} className="grid min-w-0 gap-1 py-3 [overflow-wrap:anywhere]">
            <strong>{video.title}</strong>
            <code className="text-sm text-mute">
              <span className="sr-only">From </span>
              {video.from}
            </code>
            {video.why ? (
              <span className="problem">{video.why}</span>
            ) : (
              <code className="text-sm">
                <span aria-hidden="true">→ </span>
                <span className="sr-only">To </span>
                {video.to}
              </code>
            )}
            {!video.why && !!video.files?.length && (
              <details>
                <summary>All file changes ({video.files.length})</summary>
                <ul>
                  {video.files.map((file) => (
                    <li className="py-1 text-sm" key={file}>
                      {file}
                    </li>
                  ))}
                </ul>
              </details>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

function Confirm({ plan, busy, agree }: { plan: MovePlan; busy: boolean; agree: (token: string) => void }) {
  const [ready, setReady] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setReady(true), 600);
    return () => clearTimeout(timer);
  }, []);
  const n = plan.videos.filter((v) => v.to).length;
  return n ? (
    <button type="button" className="btn btn-go" disabled={busy || !ready} onClick={() => agree(plan.token)}>
      Move
    </button>
  ) : null;
}

export function Moving() {
  const client = useQueryClient();
  const moving = useStatus().data?.moving;
  const action = useMutation({
    mutationFn: (action: "give-up" | "retry" | "stop" | "dismiss") =>
      action === "dismiss"
        ? request<Status>("DELETE", "/moves")
        : request<Status>("POST", `/moves/${action}`),
    onSuccess: (status) => client.setQueryData(keys.status, status),
    onError: toastError,
  });
  return (
    <div role="status">
      {moving && (
        <div className="wrap flex flex-wrap items-center gap-3 border-b border-line py-3">
          {moving.waiting ? (
            <>
              <b>Moving videos</b>
              <span>
                {moving.total - moving.waiting - (moving.deferred ?? 0)} of {moving.total} done
              </span>
              <progress
                aria-label="Videos processed"
                className="deleting"
                max={moving.total}
                value={moving.total - moving.waiting - (moving.deferred ?? 0)}
              />
            </>
          ) : (
            <b>
              Moved {moving.moved} of {count(moving.total, "video")}.
            </b>
          )}
          {!!moving.deferred && (
            <>
              <span>{count(moving.deferred, "move")} on hold.</span>
              <button
                type="button"
                className="btn"
                disabled={action.isPending}
                onClick={() => action.mutate("retry")}
              >
                Retry paused moves
              </button>
              <button
                type="button"
                className="btn"
                disabled={action.isPending}
                onClick={() => action.mutate("give-up")}
              >
                Stop trying all paused moves
              </button>
              <p className="basis-full">
                We undo unfinished moves when we can. If a disk is away during a copy between libraries, dlish
                leaves whole or partial copies alone. After a switch, the new video stays. A rename within one
                library may need to wait for its disk.
              </p>
            </>
          )}
          {(!!moving.waiting || !moving.deferred) && (
            <button
              type="button"
              className="btn"
              disabled={action.isPending}
              onClick={() => action.mutate(moving.waiting ? "stop" : "dismiss")}
            >
              {moving.waiting ? "Stop moving" : "Dismiss move report"}
            </button>
          )}
          {moving.problem && <p className="basis-full">Waiting. {moving.problem}</p>}
          {moving.problems.length > 0 && (
            <details className="basis-full [overflow-wrap:anywhere]">
              <summary>Move problems ({moving.problems.length})</summary>
              <ul>
                {moving.problems.map((problem) => (
                  <li className="whitespace-pre-wrap" key={problem}>
                    {problem}
                  </li>
                ))}
              </ul>
            </details>
          )}
        </div>
      )}
    </div>
  );
}
