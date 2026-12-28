// How far deleting many videos is, on every page, and afterwards what did not go.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { request } from "../api/client";
import type { Deleting as Progress, Status } from "../api/gen/api";
import { keys, useStatus } from "../api/queries";
import { count } from "../lib/format";
import { toastError } from "./messages";

export function Deleting() {
  const { data: status } = useStatus();
  const deleting = status?.deleting;
  const isDone = deleting?.waiting === 0;
  return (
    // The region is always there, because an added one is not read out.
    <div role="status">
      {deleting && (isDone ? <Report deleting={deleting} /> : <Going deleting={deleting} />)}
    </div>
  );
}

/** Changes something about the deleting. The answer is the new status. */
function useDeletion(method: "POST" | "DELETE", path: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => request<Status>(method, path),
    onSuccess: (status) => client.setQueryData(keys.status, status),
    onError: toastError,
  });
}

function Going({ deleting: { total, waiting, problem } }: { deleting: Progress }) {
  const stop = useDeletion("POST", "/deletions/stop");
  return (
    <div className="wrap flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-line py-2.5">
      <b>{problem ? "Deleting waits" : `Deleting ${count(total, "video")}`}</b>
      {/* Each step would be read out otherwise. */}
      <span aria-hidden="true" className="text-mute">
        {(total - waiting).toLocaleString("en")} of {total.toLocaleString("en")} done
      </span>
      <progress aria-hidden="true" className="deleting" max={total} value={total - waiting} />
      <button
        type="button"
        className="btn"
        aria-label="Stop deleting"
        disabled={stop.isPending}
        onClick={() => stop.mutate()}
      >
        Stop
      </button>
      {problem && <span className="basis-full">{problem} It goes on by itself once that is settled.</span>}
    </div>
  );
}

const titles = new Intl.ListFormat("en-GB");

/** One sentence for each reason why something is left. */
function reasons({ kept, unseen, listed, stopped, stuck, unsubscribed }: Progress): string[] {
  const said: string[] = [];
  if (stopped) said.push(`${count(stopped, "video")} stayed, because the deleting was stopped.`);
  if (stopped && unsubscribed.length)
    said.push(`The subscription to ${titles.format(unsubscribed)} has ended all the same.`);
  if (kept)
    said.push(
      `${count(kept, "video")} stayed, because someone changed or moved ${kept === 1 ? "its file" : "their files"} meanwhile.`,
    );
  if (unseen)
    said.push(
      `${count(unseen, "video")} stayed, because dlish cannot look at ${unseen === 1 ? "its" : "their"} files. Its log says why.`,
    );
  if (listed)
    said.push(
      `${count(listed, "video")} stayed, because another subscription has come to want ${listed === 1 ? "it" : "them"} meanwhile.`,
    );
  if (stuck)
    said.push(
      `The files of ${count(stuck, "video")} could not all be deleted yet. dlish tries again by itself, and its log says what is in the way.`,
    );
  return said;
}

function Report({ deleting }: { deleting: Progress }) {
  const dismiss = useDeletion("DELETE", "/deletions");
  const { total, kept, unseen, listed, stopped, stuck } = deleting;
  return (
    <div className="wrap flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line py-2.5">
      <div className="flex-1 basis-60">
        <b>Deleted {count(total - kept - unseen - listed - stopped - stuck, "video")}.</b>{" "}
        {reasons(deleting).join(" ")}
      </div>
      <button type="button" className="btn" disabled={dismiss.isPending} onClick={() => dismiss.mutate()}>
        All right
      </button>
    </div>
  );
}
