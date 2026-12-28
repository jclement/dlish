// What a subscription keeps and skips: a sentence, and a form behind it. A limit that deletes videos
// says how many first.
import { useMutation } from "@tanstack/react-query";
import { type FormEvent, useEffect, useRef, useState } from "react";
import { request } from "../api/client";
import type { KeepPreview, KeepRequest, Subscription, SubscriptionChange } from "../api/gen/api";
import { bytes, count } from "../lib/format";
import { describeKeeping, draftOf, skipOf } from "../lib/keeping";
import { toast } from "../ui/messages";
import { FormError, Tick } from "../ui/parts";
import { SkipFields } from "./SkipFields";

interface KeepingProps {
  subscription: Subscription;
  save: (part: Partial<SubscriptionChange>) => Promise<unknown>;
}

export function Keeping({ subscription, save }: KeepingProps) {
  const [isOpen, setOpen] = useState(false);
  const opener = useRef<HTMLButtonElement>(null);
  const close = () => {
    setOpen(false);
    // The button is back only after this change is on screen.
    setTimeout(() => opener.current?.focus());
  };
  if (isOpen) return <KeepingForm subscription={subscription} save={save} close={close} />;
  return (
    <p className="mt-2 flex flex-wrap items-center gap-x-2.5">
      <span>{describeKeeping(subscription)}</span>
      <button ref={opener} type="button" className="btn btn-text" onClick={() => setOpen(true)}>
        Change what it keeps
      </button>
    </p>
  );
}

const whole = (text: string) => Math.max(0, Math.floor(Number(text) || 0));

function KeepingForm({ subscription, save, close }: KeepingProps & { close: () => void }) {
  const [skip, setSkip] = useState(() => draftOf(subscription.skip));
  const [last, setLast] = useState(subscription.keep_last ? String(subscription.keep_last) : "");
  const [days, setDays] = useState(subscription.keep_days ? String(subscription.keep_days) : "");
  const [takesUnwatched, setTakesUnwatched] = useState(subscription.delete_unwatched);
  const [doomed, setDoomed] = useState<KeepPreview>();
  const form = useRef<HTMLFormElement>(null);
  const limits: KeepRequest = {
    keep_last: whole(last),
    keep_days: whole(days),
    delete_unwatched: takesUnwatched,
  };
  useEffect(() => form.current?.querySelector("input")?.focus(), []);

  const submit = useMutation({
    mutationFn: async (isSure: boolean) => {
      const isLimited = limits.keep_last > 0 || limits.keep_days > 0;
      if (isLimited && !isSure) {
        const found = await request<KeepPreview>(
          "POST",
          `/subscriptions/${subscription.id}/keep-preview`,
          limits,
        );
        if (found.count) return setDoomed(found);
      }
      await save({ ...limits, skip: skipOf(skip) });
      toast("Saved.");
      close();
    },
  });
  // What was counted is about the old limits once they change.
  const limit =
    <T,>(set: (value: T) => void) =>
    (value: T) => {
      set(value);
      setDoomed(undefined);
    };
  return (
    <form
      ref={form}
      aria-label="What it keeps"
      className="mt-3 grid gap-4 bg-panel p-4.5"
      onSubmit={(event: FormEvent) => {
        event.preventDefault();
        submit.mutate(false);
      }}
    >
      <SkipFields value={skip} change={(part) => setSkip((old) => ({ ...old, ...part }))} />
      <fieldset>
        <legend className="float-left mb-1 w-full font-[650]">Keep</legend>
        <div className="clear-both flex flex-wrap gap-x-6 gap-y-3">
          <Limit label="Only the newest" unit="videos" value={last} onChange={limit(setLast)} />
          <Limit label="Each for" unit="days" value={days} onChange={limit(setDays)} />
        </div>
        <Tick
          label="Also delete videos that nobody has watched"
          checked={takesUnwatched}
          onChange={limit(setTakesUnwatched)}
        />
        <p className="mt-2 text-[13px] text-mute">
          Leave a number empty to keep everything. Without the tick, a video stays until it was watched in
          dlish: watching it in Jellyfin does not count. Only videos this subscription downloaded are deleted,
          never one that you or another subscription asked for.
        </p>
      </fieldset>
      <FormError error={submit.error} />
      {doomed ? (
        <Confirm
          doomed={doomed}
          isBusy={submit.isPending}
          agree={() => submit.mutate(true)}
          refuse={() => setDoomed(undefined)}
        />
      ) : (
        <div className="flex flex-wrap gap-2">
          <button type="submit" className="btn btn-go" disabled={submit.isPending}>
            Save
          </button>
          <button type="button" className="btn btn-text" onClick={close}>
            Cancel
          </button>
        </div>
      )}
    </form>
  );
}

function Limit({
  label,
  unit,
  value,
  onChange,
}: {
  label: string;
  unit: string;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <label className="flex items-center gap-2.5">
      {label}
      <input
        type="number"
        min="1"
        inputMode="numeric"
        className="field w-24"
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      {unit}
    </label>
  );
}

function Confirm({
  doomed,
  isBusy,
  agree,
  refuse,
}: {
  doomed: KeepPreview;
  isBusy: boolean;
  agree: () => void;
  refuse: () => void;
}) {
  const safe = useRef<HTMLButtonElement>(null);
  useEffect(() => safe.current?.focus(), []);
  const videos = count(doomed.count, "video");
  return (
    <div role="alert">
      <p>
        <b>
          This deletes {videos}, {bytes(doomed.size_bytes)}.
        </b>{" "}
        More follow by themselves as new ones arrive. dlish does not fetch them again unless you ask.
      </p>
      <p className="mt-3 flex flex-wrap gap-2">
        <button type="button" className="btn" disabled={isBusy} onClick={agree}>
          Delete {videos} and save
        </button>
        <button ref={safe} type="button" className="btn btn-text" onClick={refuse}>
          Go back
        </button>
      </p>
    </div>
  );
}
