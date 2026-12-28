// What the two halves of Add share: one video in Add.tsx, a whole channel or playlist in AddShow.tsx.
import { Link } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef } from "react";
import type { Lookup } from "../api/gen/api";
import { useLibraries, useProfiles, useRules } from "../api/queries";
import { Field } from "../ui/parts";

export const TwoColumns = ({ children }: { children: ReactNode }) => (
  <div className="grid items-start gap-6.5 md:mt-8 md:grid-cols-2 md:gap-12">{children}</div>
);

/** Why the rules chose this library. */
export function Reason({ lookup }: { lookup: Lookup }) {
  const { data: rules = [] } = useRules();
  const { decision } = lookup;
  const number = rules.findIndex((rule) => rule.id === decision.rule_id) + 1;
  const why = decision.text.replace(/^Fits: /, "");
  const tested = lookup.media?.url ?? lookup.listing?.url;
  return (
    <p className="my-4 max-w-[60ch]">
      {number ? `Rule ${number} matched: ${why} ` : `${why} `}
      <Link to="/libraries" search={{ test: tested }}>
        See the rules
      </Link>
    </p>
  );
}

export function LibraryChoice({ value, onChange }: { value: number; onChange: (id: number) => void }) {
  const { data: libraries = [] } = useLibraries();
  return (
    <fieldset className="mt-4.5">
      <legend className="mb-2 font-[650]">Change the library</legend>
      <div className="flex flex-wrap gap-x-4.5 gap-y-1">
        {libraries.map((library) => (
          <label key={library.id} className="inline-flex min-h-11 cursor-pointer items-center gap-2.5">
            <input
              type="radio"
              name="library"
              className="tick"
              checked={library.id === value}
              onChange={() => onChange(library.id)}
            />
            {library.name}
          </label>
        ))}
      </div>
    </fieldset>
  );
}

interface QualityProps {
  libraryID: number;
  /** 0 means the library's own. */
  value: number;
  onChange: (id: number) => void;
}

export function QualityChoice({ libraryID, value, onChange }: QualityProps) {
  const { data: profiles = [] } = useProfiles();
  const { data: libraries = [] } = useLibraries();
  const chosen = value || libraries.find((library) => library.id === libraryID)?.profile_id;
  const profile = profiles.find((candidate) => candidate.id === chosen);
  const isWithoutAuto = !!profile?.sub_langs.length && !profile.auto_subs;
  return (
    <Field label="Quality" hint={isWithoutAuto && "Leaves out machine-made subtitles."}>
      {(ids) => (
        <select
          {...ids}
          className="field"
          value={value}
          onChange={(event) => onChange(Number(event.target.value))}
        >
          <QualityOptions libraryID={libraryID} />
        </select>
      )}
    </Field>
  );
}

/** Every quality, with the library's own first. */
export function QualityOptions({ libraryID }: { libraryID: number }) {
  const { data: profiles = [] } = useProfiles();
  const { data: libraries = [] } = useLibraries();
  const library = libraries.find((candidate) => candidate.id === libraryID);
  const usual = profiles.find((profile) => profile.id === library?.profile_id);
  return (
    <>
      <option value={0}>{usual ? `${usual.name} (from ${library?.name})` : "The library’s own"}</option>
      {profiles
        .filter((profile) => profile.id !== usual?.id)
        .map((profile) => (
          <option key={profile.id} value={profile.id}>
            {profile.name}
          </option>
        ))}
    </>
  );
}

interface ActionBarProps {
  label: string;
  isDisabled: boolean;
  onPress: () => void;
}

/** The one button that adds. It stays in view on a phone. */
export function ActionBar({ label, isDisabled, onPress }: ActionBarProps) {
  const button = useRef<HTMLButtonElement>(null);
  const hasFocused = useRef(false);
  // Enter accepts the preview, for someone who has just pasted and looked. Someone already changing a
  // choice keeps their place.
  useEffect(() => {
    if (isDisabled || hasFocused.current) return;
    hasFocused.current = true;
    if (!document.activeElement?.closest("fieldset")) button.current?.focus({ preventScroll: true });
  }, [isDisabled]);
  return (
    <div className="sticky bottom-[calc(60px+env(safe-area-inset-bottom))] z-[4] -mx-4 flex flex-wrap items-center gap-3 border-t border-line bg-bg px-4 py-3 md:static md:mx-0 md:border-0 md:px-0 md:pt-5">
      <button
        ref={button}
        type="button"
        className="btn btn-go min-h-13 flex-auto text-[17px] md:flex-none md:px-6.5"
        disabled={isDisabled}
        onClick={onPress}
      >
        {label}
      </button>
      <Link to="/" className="btn btn-text">
        Cancel
      </Link>
    </div>
  );
}
