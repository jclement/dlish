// What a person can do about a download: the actions behind every failure's buttons.
import { type QueryClient, useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { request } from "../api/client";
import { applyEvent } from "../api/events";
import type { DeletedItem, Item, Status } from "../api/gen/api";
import { keys } from "../api/queries";
import { ACTION_TEXT, type Action, explain } from "../lib/failures";
import { bytes, timeOfDay } from "../lib/format";
import { toast, toastError } from "./messages";
import { isGettingSubtitles } from "./video";

/** Explains an item's failed or waiting job. */
export const explainItem = ({ job, media }: Item) => {
  if (
    job?.kind === "recording" &&
    job.state === "waiting" &&
    job.run_after &&
    job.error_class !== "not_live_yet" &&
    job.error_class !== "disk_full"
  ) {
    return {
      label: "Recording interrupted.",
      text: `${job.recorded_bytes ? "The recorded parts are safe. " : ""}${job.error_class === "rate_limited" ? "The site asked dlish to slow down. " : ""}Trying again at ${timeOfDay(job.run_after)}.`,
      actions: (job.error_class === "rate_limited" ? [] : ["retry"]) as Action[],
    };
  }
  return explain({
    errorClass: job?.error_class,
    error: job?.error,
    site: media.site,
    runAfter: job?.run_after,
    attempt: job?.attempt,
  });
};

async function changeJob(client: QueryClient, item: Item, change: "retry" | "cancel" | "stop" | "discard") {
  const amount = item.job?.recorded_bytes;
  const action = change === "discard" ? `cancel?discard_bytes=${amount}` : change;
  const changed = await request<Item>("POST", `/jobs/${item.job?.id}/${action}`);
  applyEvent(client, { type: "item", item: changed });
}

/** Retries or gives up on one download. */
export function useJobChange(item: Item) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (change: "retry" | "cancel" | "stop" | "discard") => changeJob(client, item, change),
    onSuccess: (_, change) => {
      if (change === "stop") return toast("Saving the recording.");
      if (change === "retry") return toast("It will try again now.");
      if (!isGettingSubtitles(item)) return toast("Skipped. Nothing was filed.");
      client.invalidateQueries({ queryKey: keys.home });
      toast("Stopped. The video stays as it is.");
    },
    onError: toastError,
  });
}

/** Deletes a filed video, and says so if something stays on the disk. */
export function useDelete(item: Item) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => request<DeletedItem>("DELETE", `/items/${item.id}`),
    onSuccess: ({ item: changed, left, problem }) => {
      applyEvent(client, { type: "item", item: changed });
      for (const queryKey of [keys.home, keys.subscriptions]) client.invalidateQueries({ queryKey });
      if (problem) toast(problem);
      else if (left.length)
        toast(`Deleted, but dlish left what it did not write or someone has changed: ${left.join(", ")}`);
      else toast(`Deleted ${item.media.title}.`);
    },
    onError: toastError,
  });
}

/** Takes a video whose files are gone off the list of what is on disk. */
export function useTakeOff(item: Item) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => request<Item>("POST", `/items/${item.id}/missing`),
    onSuccess: (changed) => {
      applyEvent(client, { type: "item", item: changed });
      for (const queryKey of [keys.home, keys.subscriptions]) client.invalidateQueries({ queryKey });
      toast(`Took ${item.media.title} off the list.`);
    },
    onError: toastError,
  });
}

/** Retries several downloads that one cause stopped. */
export function useRetryAll(items: Item[]) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => Promise.all(items.map((item) => changeJob(client, item, "retry"))),
    onSuccess: () => toast("Trying again now."),
    onError: toastError,
  });
}

/** Tries everything again that waits for someone to sign in at a site. */
export function useSiteRetry(site: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => request("POST", `/sites/${encodeURIComponent(site)}/retry`),
    onSuccess: () => toast("Trying again now."),
    onError: toastError,
    onSettled: () => {
      for (const queryKey of [keys.home, keys.subscriptions]) client.invalidateQueries({ queryKey });
    },
  });
}

// ---- Updating yt-dlp ----

const UPDATE_CHECK_MS = 1000;
const UPDATE_LIMIT_MS = 10 * 60_000;

/** Waits for a yt-dlp update to end. Asks rather than listens, so it works while events are down. */
async function untilUpdated(client: QueryClient, status: Status): Promise<Status> {
  const deadline = Date.now() + UPDATE_LIMIT_MS;
  let latest = status;
  while (latest.ytdlp.updating) {
    if (Date.now() > deadline) throw new Error("The update is taking too long. Look at yt-dlp in Settings.");
    await new Promise((resolve) => setTimeout(resolve, UPDATE_CHECK_MS));
    latest = await request<Status>("GET", "/status");
    client.setQueryData(keys.status, latest);
  }
  return latest;
}

/** Updates yt-dlp. A refused or rolled back update is an error, so that nothing is retried after it. */
export function useYtdlpUpdate(after?: (client: QueryClient) => Promise<unknown>) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const started = await request<Status>("POST", "/ytdlp/update");
      client.setQueryData(keys.status, started);
      const { ytdlp } = await untilUpdated(client, started);
      if (ytdlp.problem) throw new Error(ytdlp.problem);
      await after?.(client);
      return ytdlp;
    },
    onError: toastError,
  });
}

/** Updates yt-dlp, then retries everything a stale version stopped. */
export function useUpdateAndRetry(items: Item[]) {
  return useYtdlpUpdate(async (client) => {
    await Promise.all(items.map((item) => changeJob(client, item, "retry")));
    toast("yt-dlp is up to date. Trying again now.");
  });
}

// ---- Buttons ----

/** The buttons for one failed or waiting download. */
export function JobActions({ item }: { item: Item }) {
  const amount = item.job?.recorded_bytes;
  const [confirm, setConfirm] = useState(0);
  const actions = explainItem(item).actions.filter(
    (action) => !amount || (action !== "skip" && action !== "dismiss"),
  );
  const change = useJobChange(item);
  const update = useUpdateAndRetry([item]);
  const isBusy = change.isPending || update.isPending;

  const button = (action: Action, look: string) => {
    if (action === "cookies") {
      return (
        <Link key={action} to="/cookies" search={{ site: item.media.site, retry: item.id }} className={look}>
          {ACTION_TEXT[action]}
        </Link>
      );
    }
    if (action === "network") {
      return (
        <Link key={action} to="/settings" hash="networks" className={look}>
          {ACTION_TEXT[action]}
        </Link>
      );
    }
    const run = {
      retry: () => change.mutate("retry"),
      update: () => update.mutate(),
      skip: () => change.mutate("cancel"),
      dismiss: () => change.mutate("cancel"),
      another: () => {},
    }[action];
    return (
      <button key={action} type="button" className={look} disabled={isBusy} onClick={run}>
        {action === "update" && update.isPending ? "Updating yt-dlp" : ACTION_TEXT[action]}
        <span className="sr-only">: {item.media.title}</span>
      </button>
    );
  };
  const canCancel =
    item.job?.kind === "recording" && !amount && !actions.includes("skip") && !actions.includes("dismiss");
  if (!actions.length && !amount && !canCancel) return null;
  return (
    <div className="flex flex-wrap gap-2">
      {item.job?.error_class &&
        actions.map((action, index) => button(action, index ? "btn btn-text" : "btn"))}
      {canCancel && (
        <button
          type="button"
          className="btn btn-text"
          disabled={isBusy}
          onClick={() => change.mutate("cancel")}
        >
          Cancel
        </button>
      )}
      {amount ? (
        <>
          <button type="button" className="btn" disabled={isBusy} onClick={() => change.mutate("stop")}>
            Keep what is recorded
          </button>
          {confirm === amount ? (
            <div>
              <p>Discard {bytes(amount)} of recorded picture and sound? You can’t undo this.</p>
              <button type="button" className="btn btn-text" disabled={isBusy} onClick={() => setConfirm(0)}>
                Go back
              </button>
              <button
                type="button"
                className="btn btn-text"
                disabled={isBusy}
                onClick={() => change.mutate("discard")}
              >
                Discard the recording
              </button>
            </div>
          ) : (
            <button
              type="button"
              className="btn btn-text"
              disabled={isBusy}
              onClick={() => setConfirm(amount)}
            >
              Discard…
            </button>
          )}
        </>
      ) : null}
    </div>
  );
}
