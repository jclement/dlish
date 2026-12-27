// Edits one rule as the sentence it is: "If … and … then file it in …".
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { request } from "../../api/client";
import type { Lookup, Rule } from "../../api/gen/api";
import type { NamedID } from "../../api/gen/model";
import { keys, refreshDecisions, useLibraries } from "../../api/queries";
import {
  type Condition,
  conditionsOf,
  FIELDS,
  type Field,
  KINDS,
  matchOf,
  problemWith,
  SOURCES,
  settle,
} from "../../lib/rules";
import { toast } from "../../ui/messages";
import { FormError, Icon } from "../../ui/parts";

interface RuleFormProps {
  /** Absent for a new rule. */
  rule?: Rule;
  tested: Lookup | undefined;
  close: () => void;
}

const FIELD_NAMES = Object.keys(FIELDS) as Field[];
const LINE =
  "grid grid-cols-[minmax(0,1fr)_44px] items-center gap-2 md:grid-cols-[44px_220px_minmax(0,1fr)_44px]";

export function RuleForm({ rule, tested, close }: RuleFormProps) {
  const client = useQueryClient();
  const { data: libraries = [] } = useLibraries();
  const [conditions, setConditions] = useState<Condition[]>(() =>
    rule ? conditionsOf(rule.match) : [{ field: "channel", values: [] }],
  );
  const [libraryID, setLibraryID] = useState(rule?.library_id ?? 0);
  const [problem, setProblem] = useState<string>();
  const form = useRef<HTMLFormElement>(null);
  const target = libraryID || libraries.find((library) => library.is_default)?.id || 0;
  useEffect(() => form.current?.querySelector("select")?.focus(), []);

  const finish = async (text: string) => {
    await client.invalidateQueries({ queryKey: keys.rules });
    toast(text);
    close();
    await refreshDecisions(client);
  };
  const save = useMutation({
    mutationFn: (settled: Condition[]) => {
      const body = { id: rule?.id ?? 0, library_id: target, match: matchOf(settled) };
      return rule ? request<Rule>("PUT", `/rules/${rule.id}`, body) : request<Rule>("POST", "/rules", body);
    },
    onSuccess: () => finish("Saved. New downloads follow this rule."),
  });
  const remove = useMutation({
    mutationFn: () => request("DELETE", `/rules/${rule?.id}`),
    onSuccess: () => finish("Rule deleted. Files stay where they are."),
  });

  const change = (at: number, condition: Condition) => setConditions(conditions.with(at, condition));
  const unused = FIELD_NAMES.filter((field) => !conditions.some((condition) => condition.field === field));
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const settled = conditions.map(settle);
    const found = problemWith(settled);
    setConditions(settled);
    setProblem(found);
    if (!found) save.mutate(settled);
  };

  return (
    <form
      ref={form}
      onSubmit={submit}
      className="grid gap-3 border-t border-line bg-panel p-4.5"
      aria-label={rule ? "Edit rule" : "New rule"}
    >
      {conditions.map((condition, index) => (
        <div key={condition.field} className={LINE}>
          <b className="col-span-full md:col-span-1">{index ? "and" : "If"}</b>
          <select
            className="field px-2"
            aria-label="What to look at"
            value={condition.field}
            onChange={(event) => change(index, { field: event.target.value as Field, values: [] })}
          >
            {FIELD_NAMES.filter((field) => field === condition.field || unused.includes(field)).map(
              (field) => (
                <option key={field} value={field}>
                  {FIELDS[field]}
                </option>
              ),
            )}
          </select>
          <button
            type="button"
            className="btn-icon md:order-last"
            aria-label={`Remove “${FIELDS[condition.field]}”`}
            disabled={conditions.length < 2}
            onClick={() => setConditions(conditions.toSpliced(index, 1))}
          >
            <Icon name="close" />
          </button>
          <div className="col-span-full md:col-span-1">
            <Values condition={condition} tested={tested} change={(next) => change(index, next)} />
          </div>
        </div>
      ))}
      <div className={LINE}>
        <b className="col-span-full md:col-span-1">then</b>
        <span className="col-span-full md:col-span-1">file it in</span>
        <select
          className="field px-2"
          aria-label="Library"
          value={target}
          onChange={(event) => setLibraryID(Number(event.target.value))}
        >
          {libraries.map((library) => (
            <option key={library.id} value={library.id}>
              {library.name}
            </option>
          ))}
        </select>
      </div>
      <FormError error={problem ?? save.error ?? remove.error} />
      <div className="flex flex-wrap gap-2">
        <button type="submit" className="btn btn-go" disabled={save.isPending}>
          Save rule
        </button>
        <button
          type="button"
          className="btn"
          disabled={!unused.length}
          onClick={() => setConditions([...conditions, { field: unused[0] as Field, values: [] }])}
        >
          Add “and”
        </button>
        <button type="button" className="btn btn-text" onClick={close}>
          Cancel
        </button>
        {rule && (
          <button
            type="button"
            className="btn btn-text"
            disabled={remove.isPending}
            onClick={() => remove.mutate()}
          >
            Delete rule
          </button>
        )}
      </div>
    </form>
  );
}

// ---- The value of one condition ----

interface ValuesProps {
  condition: Condition;
  tested: Lookup | undefined;
  change: (condition: Condition) => void;
}

function Values({ condition, tested, change: changeCondition }: ValuesProps) {
  const { field, values } = condition;
  const change = (next: NamedID[]) => changeCondition({ ...condition, values: next });
  if (field === "kind") return <Choices label="Kind" options={KINDS} values={values} change={change} />;
  if (field === "source")
    return <Choices label="Where it comes from" options={SOURCES} values={values} change={change} />;
  if (field === "longer" || field === "shorter") {
    return (
      <label className="flex items-center gap-2.5">
        <input
          type="number"
          min="1"
          step="any"
          inputMode="decimal"
          className="field max-w-30"
          aria-label="Length in minutes"
          value={values[0]?.name ?? ""}
          onChange={(event) => change(event.target.value ? [{ name: event.target.value }] : [])}
        />
        minutes
      </label>
    );
  }
  return <Names condition={condition} change={changeCondition} suggestion={suggest(field, tested)} />;
}

/** What the tested link has for a field. A channel taken from it is matched by its ID, so the rule survives a rename. */
function suggest(field: Field, tested: Lookup | undefined): NamedID | undefined {
  const { media, listing } = tested ?? {};
  if (field === "channel")
    return media?.channel
      ? { id: media.channel_id, name: media.channel }
      : listing?.channel
        ? { name: listing.channel }
        : undefined;
  if (field === "playlist") return listing?.source === "playlist" ? { name: listing.title } : undefined;
  const site = media?.site ?? listing?.site;
  return field === "site" && site ? { name: site } : undefined;
}

function Choices({
  label,
  options,
  values,
  change,
}: {
  label: string;
  options: Record<string, string>;
  values: NamedID[];
  change: (values: NamedID[]) => void;
}) {
  const chosen = values.map((value) => value.name);
  return (
    <fieldset className="flex flex-wrap gap-x-4.5">
      <legend className="sr-only">{label}</legend>
      {Object.entries(options).map(([value, text]) => (
        <label key={value} className="inline-flex min-h-11 cursor-pointer items-center gap-2.5">
          <input
            type="checkbox"
            className="tick"
            checked={chosen.includes(value)}
            onChange={(event) =>
              change(
                event.target.checked
                  ? [...values, { name: value }]
                  : values.filter((known) => known.name !== value),
              )
            }
          />
          {text}
        </label>
      ))}
    </fieldset>
  );
}

const PLACEHOLDERS: Partial<Record<Field, string>> = {
  channel: "Channel name",
  playlist: "Playlist name",
  site: "example.com",
  url: "/live/",
};

interface NamesProps {
  condition: Condition;
  suggestion: NamedID | undefined;
  change: (condition: Condition) => void;
}

/** Several names, any of which will do. Each is added with Enter, since a name may hold a comma. */
function Names({ condition, suggestion, change }: NamesProps) {
  const id = useId();
  const { field, values, typed = "" } = condition;
  const offersSuggestion =
    suggestion && !values.some((value) => value.name.toLowerCase() === suggestion.name.toLowerCase());
  return (
    <div className="grid gap-2">
      {values.length > 0 && (
        <ul className="flex flex-wrap items-center gap-2">
          {values.map((value, index) => (
            <li key={value.id ?? value.name} className="flex items-center gap-2">
              {index > 0 && "or"}
              <span className="inline-flex items-center border border-field bg-bg pl-3 font-semibold">
                {value.name || value.id}
                <button
                  type="button"
                  className="btn-icon"
                  aria-label={`Remove ${value.name || value.id}`}
                  onClick={() => change({ ...condition, values: values.toSpliced(index, 1) })}
                >
                  <Icon name="close" className="size-3.5" />
                </button>
              </span>
            </li>
          ))}
        </ul>
      )}
      <input
        className="field"
        aria-label={values.length ? "Or another" : "Value"}
        aria-describedby={id}
        placeholder={PLACEHOLDERS[field]}
        autoCapitalize="none"
        value={typed}
        onChange={(event) => change({ ...condition, typed: event.target.value })}
        onKeyDown={(event) => {
          // With nothing typed, Enter saves the rule as it does in any form.
          if (event.key !== "Enter" || !typed.trim()) return;
          event.preventDefault();
          change(settle(condition));
        }}
      />
      <div className="flex flex-wrap items-center gap-x-3 text-[13px] text-mute">
        <span id={id}>Press Enter after each one. Any of them will do.</span>
        {offersSuggestion && (
          <button
            type="button"
            className="min-h-8 underline underline-offset-3"
            onClick={() => change({ ...condition, values: [...values, suggestion] })}
          >
            Add {suggestion.name}
          </button>
        )}
      </div>
    </div>
  );
}
