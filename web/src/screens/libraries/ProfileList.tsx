// Quality profiles: how good a picture to fetch, and what to fetch with it.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { request } from "../../api/client";
import type { Profile } from "../../api/gen/api";
import { keys, useLibraries, useProfiles } from "../../api/queries";
import { toast } from "../../ui/messages";
import { Field, FormError, LoadError, Loading, Tape, Tick } from "../../ui/parts";
import { Fold, ListHeading } from "./LibraryList";

const EMPTY: Profile = {
  id: 0,
  name: "",
  audio_only: false,
  max_height: 1080,
  sub_langs: ["en"],
  auto_subs: false,
  sponsorblock: false,
  extra_args: [],
};

const HEIGHTS = [
  [0, "Best available"],
  [2160, "Up to 4K"],
  [1440, "Up to 1440p"],
  [1080, "Up to 1080p"],
  [720, "Up to 720p"],
  [480, "Up to 480p"],
] as const;

const splitWords = (text: string) => text.split(/[\s,]+/).filter(Boolean);

function describe(profile: Profile): string {
  const height =
    HEIGHTS.find(([pixels]) => pixels === profile.max_height)?.[1] ?? `Up to ${profile.max_height}p`;
  return [
    profile.audio_only ? "Sound only, in its original format" : height,
    profile.sub_langs.length && `Subtitles: ${profile.sub_langs.join(", ")}`,
    profile.sponsorblock && "Sponsors marked as chapters",
  ]
    .filter(Boolean)
    .join(". ");
}

export function ProfileList() {
  const profiles = useProfiles();
  const { data: libraries = [] } = useLibraries();
  const [isAdding, setAdding] = useState(false);
  return (
    <section className="mt-13">
      <ListHeading title="Quality" isAdding={isAdding} add={() => setAdding(true)} />
      {isAdding && (
        <div className="border-t border-line bg-panel p-4.5">
          <ProfileForm profile={EMPTY} close={() => setAdding(false)} />
        </div>
      )}
      {profiles.isPending ? (
        <Loading />
      ) : profiles.isError ? (
        <LoadError error={profiles.error} retry={profiles.refetch} />
      ) : (
        <div>
          {profiles.data.map((profile) => {
            const users = libraries.filter((library) => library.profile_id === profile.id);
            return (
              <Fold
                key={profile.id}
                summary={
                  <>
                    <b className="md:col-span-1">{profile.name}</b>
                    <span className="col-span-full row-start-2 text-mute md:col-span-2 md:col-start-2 md:row-start-1">
                      {describe(profile)}.
                    </span>
                    <span className="col-span-full row-start-3 flex flex-wrap gap-2 md:col-span-1 md:col-start-4 md:row-start-1">
                      {users.length ? (
                        users.map((library) => <Tape key={library.id} id={library.id} plain />)
                      ) : (
                        <span className="text-mute">Not used</span>
                      )}
                    </span>
                  </>
                }
              >
                <ProfileForm key={JSON.stringify(profile)} profile={profile} />
              </Fold>
            );
          })}
        </div>
      )}
    </section>
  );
}

function ProfileForm({ profile, close }: { profile: Profile; close?: () => void }) {
  const client = useQueryClient();
  const [draft, setDraft] = useState(profile);
  const [languages, setLanguages] = useState(profile.sub_langs.join(", "));
  const [options, setOptions] = useState(profile.extra_args.join("\n"));
  const change = (part: Partial<Profile>) => setDraft((old) => ({ ...old, ...part }));
  const isNew = profile.id === 0;

  const run = useMutation({
    mutationFn: ({ act }: { act: () => Promise<unknown>; done: string }) => act(),
    onSuccess: async (_, { done }) => {
      await client.invalidateQueries({ queryKey: keys.profiles });
      toast(done);
      close?.();
    },
  });
  const save = (event: FormEvent) => {
    event.preventDefault();
    const lines = options
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean);
    const body: Profile = { ...draft, sub_langs: splitWords(languages), extra_args: lines };
    run.mutate({
      act: () =>
        isNew ? request("POST", "/profiles", body) : request("PUT", `/profiles/${profile.id}`, body),
      done: isNew ? `${draft.name} added.` : "Saved. New downloads use it.",
    });
  };
  return (
    <form
      onSubmit={save}
      aria-label={isNew ? "New quality" : profile.name}
      className="grid gap-x-6 gap-y-4 md:grid-cols-2"
    >
      <Field label="Name">
        {(ids) => (
          <input
            {...ids}
            className="field"
            required
            value={draft.name}
            onChange={(event) => change({ name: event.target.value })}
          />
        )}
      </Field>
      <Field label="Picture">
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={draft.audio_only ? "audio" : draft.max_height}
            onChange={({ target }) =>
              change(
                target.value === "audio"
                  ? { audio_only: true, max_height: 0 }
                  : { audio_only: false, max_height: Number(target.value) },
              )
            }
          >
            {!HEIGHTS.some(([pixels]) => pixels === draft.max_height) && (
              <option value={draft.max_height}>Up to {draft.max_height}p</option>
            )}
            {HEIGHTS.map(([pixels, name]) => (
              <option key={pixels} value={pixels}>
                {name}
              </option>
            ))}
            <option value="audio">Audio only</option>
          </select>
        )}
      </Field>
      <Field
        label="Subtitle languages"
        hint="Codes such as en, fr or pt-BR, separated by commas. Leave it empty for none."
      >
        {(ids) => (
          <input
            {...ids}
            className="field"
            autoCapitalize="none"
            value={languages}
            onChange={(event) => setLanguages(event.target.value)}
          />
        )}
      </Field>
      <div>
        <Tick
          label="Also fetch machine-made subtitles"
          checked={draft.auto_subs}
          onChange={(auto_subs) => change({ auto_subs })}
        />
        <Tick
          label="Mark sponsors as chapters. Nothing is cut out"
          checked={draft.sponsorblock}
          onChange={(sponsorblock) => change({ sponsorblock })}
        />
      </div>
      <details className="md:col-span-2">
        <summary className="inline-flex min-h-11 items-center underline underline-offset-3">Advanced</summary>
        <Field
          label="Extra yt-dlp options"
          className="pt-2"
          hint="One on each line, such as --limit-rate=5M. dlish accepts a short list of safe ones."
        >
          {(ids) => (
            <textarea
              {...ids}
              className="field font-mono"
              rows={3}
              spellCheck={false}
              value={options}
              onChange={(event) => setOptions(event.target.value)}
            />
          )}
        </Field>
      </details>
      <div className="grid gap-3 md:col-span-2">
        <FormError error={run.error} />
        <div className="flex flex-wrap gap-2">
          <button type="submit" className="btn btn-go" disabled={run.isPending}>
            {isNew ? "Add quality" : "Save quality"}
          </button>
          {close && (
            <button type="button" className="btn btn-text" onClick={close}>
              Cancel
            </button>
          )}
          {!isNew && (
            <button
              type="button"
              className="btn btn-text"
              disabled={run.isPending}
              onClick={() =>
                run.mutate({
                  act: () => request("DELETE", `/profiles/${profile.id}`),
                  done: `${profile.name} deleted.`,
                })
              }
            >
              Delete
            </button>
          )}
        </div>
      </div>
    </form>
  );
}
