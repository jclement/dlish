// Selecting several things in a list. Only what is on screen can be selected: after a change of page or filter the
// rest is no longer part of it, so nothing goes that nobody sees.
import { type KeyboardEvent, type MouseEvent, type ReactNode, useEffect, useRef, useState } from "react";

export interface Selection<T> {
  isOn: boolean;
  /** What is selected, in the order of the list. */
  picked: T[];
  /** Everything on screen that can be selected. */
  shown: T[];
  has: (one: T) => boolean;
  /** Selects or lets go of one. With `isRange` it does the same to all from the last one to this. */
  toggle: (one: T, isRange: boolean) => void;
  /** Selects all, or none if all are. */
  toggleAll: () => void;
  start: () => void;
  stop: () => void;
  opener: React.RefObject<HTMLButtonElement | null>;
}

/** Keeps a selection from `shown`. `keyOf` tells the things apart. Escape leaves. */
export function useSelection<T>(shown: T[], keyOf: (one: T) => string | number): Selection<T> {
  const [isOn, setOn] = useState(false);
  const [keys, setKeys] = useState<ReadonlySet<string | number>>(new Set());
  const last = useRef<string | number>(undefined);
  const opener = useRef<HTMLButtonElement>(null);
  const picked = shown.filter((one) => keys.has(keyOf(one)));
  // What left the screen does not come back selected.
  if (picked.length < keys.size) setKeys(new Set(picked.map(keyOf)));
  const stop = () => {
    setOn(false);
    setKeys(new Set());
    last.current = undefined;
    opener.current?.focus({ preventScroll: true });
  };
  useEscape(isOn, stop);
  return {
    isOn,
    picked,
    shown,
    opener,
    stop,
    start: () => setOn(true),
    has: (one) => keys.has(keyOf(one)),
    toggle: (one, isRange) => {
      const order = shown.map(keyOf);
      const to = order.indexOf(keyOf(one));
      const from = isRange && last.current !== undefined ? order.indexOf(last.current) : -1;
      const next = new Set(picked.map(keyOf));
      const isAdding = !next.has(keyOf(one));
      for (const key of from < 0 ? [keyOf(one)] : order.slice(Math.min(from, to), Math.max(from, to) + 1)) {
        if (isAdding) next.add(key);
        else next.delete(key);
      }
      last.current = keyOf(one);
      setKeys(next);
    },
    toggleAll: () => setKeys(new Set(picked.length === shown.length ? [] : shown.map(keyOf))),
  };
}

function useEscape(isOn: boolean, leave: () => void) {
  const latest = useRef(leave);
  latest.current = leave;
  useEffect(() => {
    if (!isOn) return;
    // A dialog over the page takes the key for itself.
    const onKey = ({ key }: globalThis.KeyboardEvent) =>
      key === "Escape" && !document.querySelector("dialog[open]") && latest.current();
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [isOn]);
}

/** The button that begins it, beside the list's title. */
export function SelectButton<T>({ selection }: { selection: Selection<T> }) {
  if (!selection.shown.length && !selection.isOn) return null;
  return (
    <button
      ref={selection.opener}
      type="button"
      className="btn"
      onClick={selection.isOn ? selection.stop : selection.start}
    >
      {selection.isOn ? "Stop selecting" : "Select"}
    </button>
  );
}

/** Firefox does nothing with a tick box when Shift is held with the space bar, so that is done here. */
const isRangeKey = ({ key, shiftKey }: KeyboardEvent) => key === " " && shiftKey;

/**
 * One thing of the list. While selecting, a press anywhere on it selects it, and the links in it rest. Without `one`
 * it cannot be selected.
 */
export function Selectable<T>({
  selection,
  one,
  name,
  children,
}: {
  selection: Selection<T>;
  one: T | undefined;
  name: string;
  children: ReactNode;
}) {
  return (
    <div className="relative">
      <div inert={selection.isOn} className={selection.isOn && one === undefined ? "opacity-50" : ""}>
        {children}
      </div>
      {selection.isOn && one !== undefined && (
        <input
          type="checkbox"
          className="pick"
          aria-label={name}
          checked={selection.has(one)}
          // The change itself does not say whether Shift was held.
          onClick={(event: MouseEvent) => selection.toggle(one, event.shiftKey)}
          onChange={() => {}}
          onKeyDown={(event) => {
            if (!isRangeKey(event)) return;
            event.preventDefault();
            selection.toggle(one, true);
          }}
          // The click comes with the key's way up.
          onKeyUp={(event) => isRangeKey(event) && event.preventDefault()}
        />
      )}
    </div>
  );
}

/** What can be done with the selection. On a phone it takes the place of the navigation, under the thumb. */
export function SelectionBar<T>({
  selection,
  remove,
  move,
  actions,
}: {
  selection: Selection<T>;
  remove: () => void;
  move: ReactNode;
  actions?: ReactNode;
}) {
  const [more, expand] = useState(false);
  const { picked, shown, isOn, stop, toggleAll } = selection;
  if (!isOn) return null;
  return (
    <section
      aria-label="Selection"
      className="selection-bar fixed inset-x-0 bottom-0 z-20 border-t-2 border-ink bg-bg pb-[env(safe-area-inset-bottom)]"
    >
      <div className="wrap flex min-h-[60px] flex-wrap items-center gap-1 py-1 sm:gap-2">
        <button type="button" className="btn btn-text -ml-2" onClick={stop}>
          Cancel
        </button>
        <span role="status" className="mr-auto">
          {picked.length.toLocaleString("en")} selected
        </span>
        <button type="button" className="btn whitespace-nowrap" onClick={toggleAll}>
          {picked.length === shown.length && shown.length > 0
            ? "None"
            : `All ${shown.length.toLocaleString("en")}`}
        </button>
        {actions && (
          <button
            type="button"
            aria-expanded={more}
            className="btn order-1 md:hidden"
            onClick={() => expand(!more)}
          >
            More
          </button>
        )}
        <div className={actions && !more ? "contents compact-actions" : "contents"}>
          {actions}
          {move}
          <button
            type="button"
            className="btn btn-go order-2 max-md:ml-auto"
            disabled={!picked.length}
            onClick={remove}
          >
            Delete
          </button>
        </div>
      </div>
    </section>
  );
}
