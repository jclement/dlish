// The two ways to be done with a show, side by side: stop following it, or delete it with its files.

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { request } from "../api/client";
import type { DeleteScope } from "../api/gen/api";
import { keys } from "../api/queries";
import { watchKey } from "../api/watch";
import { toast, toastError } from "../ui/messages";
import { DeleteQuestion } from "./DeleteQuestion";
import { Refile } from "./Refile";

export function EndShow({
  title,
  subscription,
  scope,
  ended,
  deleted,
}: {
  title: string;
  /** Without one there is nothing to unsubscribe from. */
  subscription: number | undefined;
  scope: DeleteScope;
  /** Called after unsubscribing. */
  ended?: () => Promise<void>;
  /** Called once deleting has begun. */
  deleted: () => Promise<void>;
}) {
  const client = useQueryClient();
  const [isAsking, setAsking] = useState(false);
  const end = useMutation({
    mutationFn: () => request("DELETE", `/subscriptions/${subscription}`),
    onSuccess: async () => {
      toast(`Unsubscribed from ${title}. Its videos stay.`);
      await ended?.();
      client.removeQueries({ queryKey: keys.subscription(subscription ?? 0) });
      for (const queryKey of [keys.subscriptions, watchKey]) client.invalidateQueries({ queryKey });
    },
    onError: toastError,
  });
  return (
    <section
      aria-label="Stop or delete"
      className="mt-7 grid gap-x-5 gap-y-4 border-t border-line pt-4.5 sm:grid-cols-2"
    >
      <div className="sm:col-span-2">
        <Refile scope={{ selection: scope }} />
      </div>
      {subscription && (
        <div>
          <button type="button" className="btn" disabled={end.isPending} onClick={() => end.mutate()}>
            Unsubscribe, keep the videos
          </button>
          <p className="mt-1.5 text-[13px] text-mute">
            No new videos come. Those you have stay, and so do those in the queue.
          </p>
        </div>
      )}
      <div>
        <button type="button" className="btn" onClick={() => setAsking(true)}>
          Delete the show and its files
        </button>
        <p className="mt-1.5 text-[13px] text-mute">
          {subscription
            ? "Unsubscribes, and deletes its videos from the disk."
            : "Deletes its videos from the disk."}{" "}
          You see the list first.
        </p>
      </div>
      {isAsking && (
        <DeleteQuestion scope={scope} name={title} close={() => setAsking(false)} started={deleted} />
      )}
    </section>
  );
}
