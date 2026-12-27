// Rules as sentences, and the draft a person edits. The server decides what matches; nothing here
// evaluates a rule.
import type { Match, Rule } from "../api/gen/api";
import type { Kind, NamedID, Source } from "../api/gen/model";

// ---- The conditions a rule can have ----

export type Field = "channel" | "playlist" | "site" | "url" | "kind" | "source" | "longer" | "shorter";

/** In the order they are offered. The words complete "If …". */
export const FIELDS: Record<Field, string> = {
  channel: "the channel is",
  playlist: "the playlist is",
  site: "the site is",
  url: "the link contains",
  kind: "it is",
  source: "it comes from",
  longer: "it is longer than",
  shorter: "it is shorter than",
};

export const KINDS: Record<Kind, string> = { video: "a video", live: "a live stream", audio: "audio only" };
export const SOURCES: Record<Source, string> = {
  one_off: "a single link",
  channel: "a channel",
  playlist: "a playlist",
};

/** One line of the rule editor. Values are names, codes, or minutes, depending on the field. */
export interface Condition {
  field: Field;
  values: NamedID[];
  /** A name typed but not yet added with Enter. Saving takes it too. */
  typed?: string;
}

/** Adds what is still being typed to the values, unless it is there already. */
export function settle({ typed = "", ...condition }: Condition): Condition {
  const name = typed.trim();
  const isKnown = condition.values.some((value) => value.name.toLowerCase() === name.toLowerCase());
  return name && !isKnown ? { ...condition, values: [...condition.values, { name }] } : condition;
}

const named = (values: readonly string[] | undefined): NamedID[] => (values ?? []).map((name) => ({ name }));
const minutes = (seconds: number | undefined): NamedID[] => (seconds ? [{ name: String(seconds / 60) }] : []);

/** Splits a match into its lines, in the order the server reports on them. */
export function conditionsOf(match: Match): Condition[] {
  const all: Condition[] = [
    { field: "kind", values: named(match.kinds) },
    { field: "source", values: named(match.sources) },
    { field: "site", values: named(match.sites) },
    { field: "channel", values: match.channels ?? [] },
    { field: "playlist", values: match.playlists ?? [] },
    { field: "url", values: named(match.url_contains) },
    { field: "longer", values: minutes(match.longer_than_seconds) },
    { field: "shorter", values: minutes(match.shorter_than_seconds) },
  ];
  return all.filter((condition) => condition.values.length > 0);
}

/** Puts the lines back together. Lines without a value are left out. */
export function matchOf(conditions: Condition[]): Match {
  const match: Match = {};
  for (const { field, values } of conditions) {
    if (!values.length) continue;
    const names = values.map((value) => value.name);
    const seconds = Math.round(Number(names[0]) * 60);
    if (field === "channel") match.channels = values;
    if (field === "playlist") match.playlists = values;
    if (field === "site") match.sites = names;
    if (field === "url") match.url_contains = names;
    if (field === "kind") match.kinds = names as Kind[];
    if (field === "source") match.sources = names as Source[];
    if (field === "longer") match.longer_than_seconds = seconds;
    if (field === "shorter") match.shorter_than_seconds = seconds;
  }
  return match;
}

/** What still stops a draft from being saved, or undefined. The server checks the rest. */
export function problemWith(conditions: Condition[]): string | undefined {
  if (!conditions.length) return "Add at least one condition.";
  const empty = conditions.find((condition) => !condition.values.length);
  if (empty) return `Fill in “${FIELDS[empty.field]}”, or remove it.`;
  const isLength = ({ field }: Condition) => field === "longer" || field === "shorter";
  const wrong = conditions.some(
    (condition) => isLength(condition) && !(Number(condition.values[0]?.name) > 0),
  );
  return wrong ? "Write the length in minutes, such as 40." : undefined;
}

// ---- Sentences ----

export interface Phrase {
  words: string;
  values: string[];
}

function wordsFor(field: Field, value: string): string {
  if (field === "kind") return KINDS[value as Kind] ?? value;
  if (field === "source") return SOURCES[value as Source] ?? value;
  return field === "longer" || field === "shorter" ? `${value} min` : value;
}

/** The parts of "If the channel is A or B and it is longer than 40 min". */
export function phrases(match: Match): Phrase[] {
  return conditionsOf(match).map(({ field, values }) => ({
    words: FIELDS[field],
    values: values.map((value) => wordsFor(field, value.name || value.id || "")),
  }));
}

// ---- Order ----

/** The rule IDs with one moved up (-1) or down (1). */
export function moved(rules: Rule[], id: number, by: -1 | 1): number[] {
  const ids = rules.map((rule) => rule.id);
  const at = ids.indexOf(id);
  const other = ids[at + by];
  return other === undefined ? ids : ids.with(at, other).with(at + by, id);
}

/** The order that puts a new rule just before another, so the older one cannot win first. */
export function placedBefore(rules: Rule[], id: number, before: number | undefined): number[] {
  const ids = rules.map((rule) => rule.id).filter((known) => known !== id);
  const at = before ? ids.indexOf(before) : -1;
  return ids.toSpliced(at < 0 ? ids.length : at, 0, id);
}

// ---- Verdicts ----

/** Splits "No. It is 7 min long." so that its first word can stand out. */
export function splitVerdict(text: string): [string, string] {
  const parts = /^(\w+[.:])\s*(.*)$/s.exec(text);
  return parts ? [parts[1] ?? "", parts[2] ?? ""] : [text, ""];
}
