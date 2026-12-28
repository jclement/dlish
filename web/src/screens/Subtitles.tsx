// Asks for the subtitles of videos that are already on disk: of one, or of all in a subscription or library.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useRef, useState } from "react";
import { request } from "../api/client";
import { applyEvent } from "../api/events";
import type { AskedSubtitles, Item, SubtitlesRequest } from "../api/gen/api";
import { keys, useLibraries, useProfiles } from "../api/queries";
import { count } from "../lib/format";
import { toast } from "../ui/messages";
import { Field, FormError, Loading, Tick } from "../ui/parts";

/** Which videos: one, or every one that a subscription or library has on disk without subtitles. */
type Of = { item: Item } | { subscription: number; library: number } | { library: number };

/** Used when the library's quality names no language. */
const USUAL_LANGUAGE = "en";

/** A button that opens the question in its place. */
export function GetSubtitles({ of }: { of: Of }) {
  const [isAsking, setAsking] = useState(false);
  const opener = useRef<HTMLButtonElement>(null);
  const close = () => {
    setAsking(false);
    // The button is back only after this change is on screen.
    setTimeout(() => opener.current?.focus());
  };
  if (isAsking) return <Question of={of} close={close} />;
  return (
    <>
      {"item" in of && <Missing item={of.item} />}
      <button ref={opener} type="button" className="btn btn-text -ml-2" onClick={() => setAsking(true)}>
        {"item" in of ? "Get subtitles" : "Get missing subtitles"}
      </button>
    </>
  );
}

/** Which languages dlish asked for and did not get. */
function Missing({ item: { no_subtitles: none, lost_subtitles: lost } }: { item: Item }) {
  return (
    <>
      {none && <p>The site had no subtitles in {none.join(", ")} when dlish last asked.</p>}
      {lost && (
        <p>Subtitles in {lost.join(", ")} did not come. Get them again to have dlish try once more.</p>
      )}
    </>
  );
}

/** Loads what the library's quality asks for, so that the form can start with it. */
function Question({ of, close }: { of: Of; close: () => void }) {
  const profiles = useProfiles();
  const libraries = useLibraries();
  if (profiles.isPending || libraries.isPending) return <Loading />;
  const id = "item" in of ? of.item.library_id : of.library;
  const library = libraries.data?.find((candidate) => candidate.id === id);
  const profile = profiles.data?.find((candidate) => candidate.id === library?.profile_id);
  return (
    <Wishes
      of={of}
      close={close}
      languages={profile?.sub_langs.join(", ") || USUAL_LANGUAGE}
      auto={profile?.auto_subs ?? false}
    />
  );
}

interface WishesProps {
  of: Of;
  close: () => void;
  languages: string;
  auto: boolean;
}

function Wishes({ of, close, ...usual }: WishesProps) {
  const [languages, setLanguages] = useState(usual.languages);
  const [auto, setAuto] = useState(usual.auto);
  const form = useRef<HTMLFormElement>(null);
  useEffect(() => form.current?.querySelector("input")?.focus(), []);
  const ask = useAsk(of, close);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    ask.mutate({ languages: languages.split(/[\s,]+/).filter(Boolean), auto });
  };
  return (
    <form
      ref={form}
      onSubmit={submit}
      aria-label="Get subtitles"
      className="grid w-full gap-3 bg-panel p-4.5"
    >
      <p>{introduction(of)}</p>
      <Field label="Languages" hint="Such as en, or en, fr for two.">
        {(ids) => (
          <input
            {...ids}
            className="field"
            required
            autoCapitalize="none"
            value={languages}
            onChange={(event) => setLanguages(event.target.value)}
          />
        )}
      </Field>
      <Tick label="Machine-made ones will do" checked={auto} onChange={setAuto} />
      <p className="text-[13px] text-mute">
        A computer wrote those by listening, so they contain mistakes. Many videos have no others.
      </p>
      <FormError error={ask.error} />
      <p className="flex flex-wrap gap-2">
        <button type="submit" className="btn btn-go" disabled={ask.isPending}>
          Get subtitles
        </button>
        <button type="button" className="btn btn-text" onClick={close}>
          Cancel
        </button>
      </p>
    </form>
  );
}

function introduction(of: Of): string {
  if (!("item" in of))
    return "dlish asks for each video here that has no subtitles, or lacks some that did not come before, one after another. The videos are not downloaded again.";
  return "dlish puts them beside the video, which is not downloaded again.";
}

/** Sends the wishes and says what came of it. */
function useAsk(of: Of, close: () => void) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (wishes: SubtitlesRequest): Promise<string> => {
      if ("item" in of) {
        const item = await request<Item>("POST", `/items/${of.item.id}/subtitles`, wishes);
        applyEvent(client, { type: "item", item });
        return "In the queue. dlish looks for the subtitles soon.";
      }
      const path = "subscription" in of ? `/subscriptions/${of.subscription}` : `/libraries/${of.library}`;
      const asked = await request<AskedSubtitles>("POST", `${path}/subtitles`, wishes);
      client.invalidateQueries({ queryKey: keys.home });
      return describeAsked(asked);
    },
    onSuccess: (said) => {
      toast(said);
      close();
    },
  });
}

/** What came of asking for many, in words. */
export function describeAsked({ queued_count: queued, known_count: known }: AskedSubtitles): string {
  const passed = known ? ` ${count(known, "video")} had none when dlish asked before.` : "";
  if (queued) return `dlish looks for subtitles for ${count(queued, "video")}.${passed}`;
  return known ? `Nothing new to ask for.${passed}` : "Nothing to ask for. No video here lacks subtitles.";
}
