// What a subscription keeps and skips: a sentence, and a form behind it. A limit that deletes videos
// says how many first, and what is saved is exactly the limit that was counted.
import { useMutation } from "@tanstack/react-query";
import { type FormEvent, useEffect, useRef, useState } from "react";
import { ApiError, request } from "../api/client";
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

/** Limits, and what they would delete. */
interface Counted {
  limits: KeepRequest;
  comes: KeepPreview;
}

const isSame = (a: KeepRequest, b: KeepRequest) =>
  a.keep_last === b.keep_last && a.keep_days === b.keep_days && a.delete_unwatched === b.delete_unwatched;

const whole = (text: string) => Math.max(0, Math.floor(Number(text) || 0));

function KeepingForm({ subscription, save, close }: KeepingProps & { close: () => void }) {
  const [skip, setSkip] = useState(() => draftOf(subscription.skip));
  const [last, setLast] = useState(subscription.keep_last ? String(subscription.keep_last) : "");
  const [days, setDays] = useState(subscription.keep_days ? String(subscription.keep_days) : "");
  const [takesUnwatched, setTakesUnwatched] = useState(subscription.delete_unwatched);
  const [counted, setCounted] = useState<Counted>();
  const form = useRef<HTMLFormElement>(null);
  const limits: KeepRequest = {
    keep_last: whole(last),
    keep_days: whole(days),
    delete_unwatched: takesUnwatched,
  };
  // An answer can come after someone went on typing, so what counts is what the form says by then.
  const current = useRef(limits);
  current.current = limits;
  const doomed = counted && isSame(counted.limits, limits) ? counted : undefined;
  useEffect(() => form.current?.querySelector("input")?.focus(), []);

  const submit = useMutation({
    mutationFn: async (agreed?: Counted) => {
      const wanted = agreed?.limits ?? limits;
      let comes = agreed?.comes;
      if (!comes && (wanted.keep_last > 0 || wanted.keep_days > 0)) {
        comes = await request<KeepPreview>("POST", `/subscriptions/${subscription.id}/keep-preview`, wanted);
        if (comes.count) return setCounted({ limits: wanted, comes });
        if (!isSame(wanted, current.current)) return;
      }
      try {
        await save({ keep: { ...wanted, agreed: comes?.item_ids ?? [] }, skip: skipOf(skip) });
      } catch (error) {
        // The number has changed since it was told, so tell the new one.
        if (error instanceof ApiError && error.keep) setCounted({ limits: wanted, comes: error.keep });
        throw error;
      }
      toast("Saved.");
      close();
    },
  });
  return (
    <form
      ref={form}
      aria-label="What it keeps"
      className="mt-3 grid gap-4 bg-panel p-4.5"
      onSubmit={(event: FormEvent) => {
        event.preventDefault();
        submit.mutate(undefined);
      }}
    >
      <SkipFields value={skip} change={(part) => setSkip((old) => ({ ...old, ...part }))} />
      <fieldset>
        <legend className="float-left mb-1 w-full font-[650]">Keep</legend>
        <div className="clear-both flex flex-wrap gap-x-6 gap-y-3">
          <Limit label="Only the newest" unit="videos" value={last} onChange={setLast} />
          <Limit label="Each for" unit="days" value={days} onChange={setDays} />
        </div>
        <Tick
          label="Also delete videos that nobody has watched"
          checked={takesUnwatched}
          onChange={setTakesUnwatched}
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
          doomed={doomed.comes}
          isBusy={submit.isPending}
          agree={() => submit.mutate(doomed)}
          refuse={() => {
            setCounted(undefined);
            submit.reset();
          }}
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
