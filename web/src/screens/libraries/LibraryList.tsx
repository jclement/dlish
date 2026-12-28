// The libraries, each opening into its own form.

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";
import { request } from "../../api/client";
import type { Library } from "../../api/gen/api";
import type { Layout } from "../../api/gen/model";
import { keys, refreshDecisions, useLibraries, useProfiles, useStatus } from "../../api/queries";
import { bytes, count } from "../../lib/format";
import { toast } from "../../ui/messages";
import { Field, FormError, Icon, LoadError, Loading, Tape } from "../../ui/parts";
import { Refile } from "../Refile";
import { GetSubtitles } from "../Subtitles";

const LAYOUTS: Record<Layout, [choice: string, summary: string]> = {
  show: ["A show: channel, then year", "By channel and year"],
  video: ["Videos: a folder for each channel", "By channel"],
  music_video: ["Music videos: a folder for each artist", "By artist"],
  music: ["Music: artist, then album", "By artist and album"],
  plain: ["Plain: everything in one folder", "All in one folder"],
};

const TOKENS =
  "{channel} {channel_id} {playlist} {playlist_id} {title} {id} {site} {date} {year} {episode} {artist} {album} {track}";

const EMPTY: Library = {
  id: 0,
  name: "",
  path: "/media/",
  layout: "show",
  template: "",
  profile_id: 0,
  jellyfin_path: "",
  is_default: false,
  item_count: 0,
  size_bytes: 0,
};

/** A row that opens into a form. Shared with the quality profiles. */
export function Fold({ summary, children }: { summary: ReactNode; children: ReactNode }) {
  return (
    <details className="group border-t border-line last:border-b">
      <summary className="grid min-h-15 list-none grid-cols-[1fr_auto_20px] items-center gap-x-3 gap-y-1 py-3 hover:bg-panel md:grid-cols-[130px_190px_1fr_auto_20px] md:gap-4.5 [&::-webkit-details-marker]:hidden">
        {summary}
        <Icon
          name="open"
          className="col-start-3 row-start-1 transition-transform group-open:rotate-180 md:col-start-5"
        />
      </summary>
      <div className="pt-1.5 pb-6">{children}</div>
    </details>
  );
}

/** A heading with the button that adds one more below it. */
export function ListHeading({ title, add, isAdding }: { title: string; add: () => void; isAdding: boolean }) {
  return (
    <div className="mb-3 flex items-center">
      <h2>{title}</h2>
      <button type="button" className="btn ml-auto" disabled={isAdding} onClick={add}>
        Add a {title === "Libraries" ? "library" : "quality"}
      </button>
    </div>
  );
}

export function LibraryList() {
  const libraries = useLibraries();
  const [isAdding, setAdding] = useState(false);
  return (
    <section className="mt-13">
      <ListHeading title="Libraries" isAdding={isAdding} add={() => setAdding(true)} />
      {isAdding && (
        <div className="border-t border-line bg-panel p-4.5">
          <LibraryForm library={EMPTY} close={() => setAdding(false)} />
        </div>
      )}
      {libraries.isPending ? (
        <Loading />
      ) : libraries.isError ? (
        <LoadError error={libraries.error} retry={libraries.refetch} />
      ) : (
        <div>
          {libraries.data.map((library) => (
            <Fold key={library.id} summary={<Summary library={library} />}>
              <LibraryForm key={JSON.stringify(library)} library={library} />
              <div className="mt-3">
                <GetSubtitles of={{ library: library.id }} />
                <div className="mt-3">
                  <Refile scope={{ library_id: library.id }} />
                </div>
              </div>
            </Fold>
          ))}
        </div>
      )}
    </section>
  );
}

function Summary({ library }: { library: Library }) {
  const { data: profiles = [] } = useProfiles();
  const problem = useStatus().data?.libraries.find((health) => health.library_id === library.id)?.problem;
  const quality = profiles.find((profile) => profile.id === library.profile_id)?.name;
  const about = [LAYOUTS[library.layout]?.[1], quality, library.is_default && "Takes everything no rule fits"]
    .filter(Boolean)
    .join(". ");
  return (
    <>
      <span>
        <Tape id={library.id} plain />
      </span>
      <code className="col-span-full row-start-2 md:col-span-1 md:col-start-2 md:row-start-1">
        {library.path}
      </code>
      <span className="col-span-full row-start-3 md:col-span-1 md:col-start-3 md:row-start-1">
        {about}.{problem && <span className="problem problem-mark mt-1 block">{problem}</span>}
      </span>
      <span className="col-start-2 row-start-1 text-mute md:col-start-4">
        {count(library.item_count, "video")}, {bytes(library.size_bytes)}
      </span>
    </>
  );
}

function LibraryForm({ library, close }: { library: Library; close?: () => void }) {
  const client = useQueryClient();
  const { data: profiles = [] } = useProfiles();
  const [draft, setDraft] = useState(library);
  const change = (part: Partial<Library>) => setDraft((old) => ({ ...old, ...part }));
  const isNew = library.id === 0;

  const run = useMutation({
    mutationFn: ({ act }: { act: () => Promise<unknown>; done: string }) => act(),
    onSuccess: async (_, { done }) => {
      await Promise.all(
        [keys.libraries, keys.status].map((queryKey) => client.invalidateQueries({ queryKey })),
      );
      toast(done);
      close?.();
      await refreshDecisions(client);
    },
  });
  const body = { ...draft, profile_id: draft.profile_id || profiles[0]?.id || 0 };
  const save = (event: FormEvent) => {
    event.preventDefault();
    run.mutate({
      act: () =>
        isNew ? request("POST", "/libraries", body) : request("PUT", `/libraries/${library.id}`, body),
      done: isNew ? `${draft.name} added.` : "Saved. Files you already have stay where they are.",
    });
  };
  return (
    <form
      onSubmit={save}
      aria-label={isNew ? "New library" : library.name}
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
      <Field label="Folder">
        {(ids) => (
          <input
            {...ids}
            className="field font-mono"
            required
            autoCapitalize="none"
            value={draft.path}
            onChange={(event) => change({ path: event.target.value })}
          />
        )}
      </Field>
      <Field label="File it like">
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={draft.layout}
            onChange={(event) => change({ layout: event.target.value as Layout })}
          >
            {Object.entries(LAYOUTS).map(([layout, [name]]) => (
              <option key={layout} value={layout}>
                {name}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Field label="Quality">
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={body.profile_id}
            onChange={(event) => change({ profile_id: Number(event.target.value) })}
          >
            {profiles.map((profile) => (
              <option key={profile.id} value={profile.id}>
                {profile.name}
              </option>
            ))}
          </select>
        )}
      </Field>
      <div className="md:col-span-2">
        <b className="mb-1.5 block font-[650]">Beside each file</b>
        Jellyfin details (.nfo), thumbnail, subtitles, original metadata (.info.json)
      </div>
      <details className="md:col-span-2">
        <summary className="inline-flex min-h-11 items-center underline underline-offset-3">Advanced</summary>
        <div className="grid gap-x-6 gap-y-4 pt-2 md:grid-cols-2">
          <Field
            label="Name files like this"
            hint={
              <>
                Leave it empty for the usual names. Use <code>/</code> for folders, and <code>{TOKENS}</code>.
              </>
            }
          >
            {(ids) => (
              <input
                {...ids}
                className="field font-mono"
                value={draft.template}
                onChange={(event) => change({ template: event.target.value })}
              />
            )}
          </Field>
          <Field
            label="Jellyfin sees this folder as"
            hint="Only if Jellyfin has the same folder under another path."
          >
            {(ids) => (
              <input
                {...ids}
                className="field font-mono"
                value={draft.jellyfin_path}
                onChange={(event) => change({ jellyfin_path: event.target.value })}
              />
            )}
          </Field>
        </div>
      </details>
      <div className="grid gap-3 md:col-span-2">
        <FormError error={run.error} />
        <div className="flex flex-wrap gap-2">
          <button type="submit" className="btn btn-go" disabled={run.isPending}>
            {isNew ? "Add library" : "Save library"}
          </button>
          {close && (
            <button type="button" className="btn btn-text" onClick={close}>
              Cancel
            </button>
          )}
          {!isNew && !library.is_default && (
            <>
              <button
                type="button"
                className="btn"
                disabled={run.isPending}
                onClick={() =>
                  run.mutate({
                    act: () => request("POST", `/libraries/${library.id}/default`),
                    done: `${library.name} now takes everything no rule fits.`,
                  })
                }
              >
                Use for everything else
              </button>
              <button
                type="button"
                className="btn btn-text"
                disabled={run.isPending}
                onClick={() =>
                  run.mutate({
                    act: () => request("DELETE", `/libraries/${library.id}`),
                    done: `${library.name} removed. Its files stay on disk.`,
                  })
                }
              >
                Remove library (keeps the files)
              </button>
            </>
          )}
        </div>
      </div>
    </form>
  );
}
