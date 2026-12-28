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

function Going({ deleting: { total, waiting, problem } }: { deleting: Progress }) {
  return (
    <div className="wrap flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-line py-2.5">
      <b>{problem ? "Deleting waits" : `Deleting ${count(total, "video")}`}</b>
      {/* Each step would be read out otherwise. */}
      <span aria-hidden="true" className="text-mute">
        {(total - waiting).toLocaleString("en")} of {total.toLocaleString("en")} done
      </span>
      <progress aria-hidden="true" className="deleting" max={total} value={total - waiting} />
      {problem && <span className="basis-full">{problem} It goes on by itself once that is settled.</span>}
    </div>
  );
}

function Report({ deleting: { total, kept, stuck } }: { deleting: Progress }) {
  const client = useQueryClient();
  const dismiss = useMutation({
    mutationFn: () => request<Status>("DELETE", "/deletions"),
    onSuccess: (status) => client.setQueryData(keys.status, status),
    onError: toastError,
  });
  return (
    <div className="wrap flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line py-2.5">
      <div className="flex-1 basis-60">
        <b>Deleted {count(total - kept - stuck, "video")}.</b>
        {kept > 0 && (
          <>
            {" "}
            {count(kept, "video")} stayed, because someone changed or moved{" "}
            {kept === 1 ? "its file" : "their files"} meanwhile.
          </>
        )}
        {stuck > 0 && (
          <>
            {" "}
            The files of {count(stuck, "video")} could not all be deleted yet. dlish tries again by itself,
            and its log says what is in the way.
          </>
        )}
      </div>
      <button type="button" className="btn" disabled={dismiss.isPending} onClick={() => dismiss.mutate()}>
        All right
      </button>
    </div>
  );
}
