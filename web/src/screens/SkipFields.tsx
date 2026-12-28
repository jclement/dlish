// The fields for what a subscription leaves out. Adding a show and editing a subscription share them.
import type { SkipDraft } from "../lib/keeping";

interface SkipFieldsProps {
  value: SkipDraft;
  change: (part: Partial<SkipDraft>) => void;
}

const KINDS = {
  shorts: "Shorts",
  replays: "Replays of live streams",
  members: "Members-only videos",
} as const;

export function SkipFields({ value, change }: SkipFieldsProps) {
  return (
    <fieldset>
      <legend className="float-left mb-1 w-full font-[650]">Skip</legend>
      <div className="clear-both flex flex-wrap gap-x-5">
        {(Object.keys(KINDS) as (keyof typeof KINDS)[]).map((kind) => (
          <label key={kind} className="inline-flex min-h-11 cursor-pointer items-center gap-2.5">
            <input
              type="checkbox"
              className="tick"
              checked={value[kind]}
              onChange={(event) => change({ [kind]: event.target.checked })}
            />
            {KINDS[kind]}
          </label>
        ))}
      </div>
      <label className="mt-2 block">
        Titles with these words, separated by commas
        <input
          className="field mt-1"
          value={value.words}
          onChange={(event) => change({ words: event.target.value })}
        />
      </label>
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-3">
        <Minutes label="Shorter than" value={value.shorter} onChange={(shorter) => change({ shorter })} />
        <Minutes label="Longer than" value={value.longer} onChange={(longer) => change({ longer })} />
      </div>
    </fieldset>
  );
}

function Minutes({
  label,
  value,
  onChange,
}: {
  label: string;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <label className="flex items-center gap-2.5">
      {label}
      <input
        type="number"
        min="0"
        step="any"
        inputMode="decimal"
        className="field w-24"
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
      minutes
    </label>
  );
}
