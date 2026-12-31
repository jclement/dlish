// Two ways of telling someone something happened: a toast, which is seen and read out, and an
// announcement, which is only read out. Both can be sent from anywhere, including outside React.
import { useSyncExternalStore } from "react";

const TOAST_MS = 5000;
/** How many announcements stay in the log, so that several in one moment are all read. */
const LOG_LENGTH = 5;

interface Message {
  text: string;
  isProblem?: boolean;
  undo?: () => void;
}

function createChannel<T>(initial: T) {
  let current = initial;
  const watchers = new Set<() => void>();
  return {
    set(next: T) {
      current = next;
      for (const watcher of watchers) watcher();
    },
    watch(watcher: () => void) {
      watchers.add(watcher);
      return () => watchers.delete(watcher);
    },
    get: () => current,
  };
}

const toasts = createChannel<Message>({ text: "" });
const announcements = createChannel<{ id: number; text: string }[]>([]);
let lastID = 0;
let timer: ReturnType<typeof setTimeout> | undefined;

/** Shows a sentence for a few seconds. */
export function toast(text: string, isProblem = false, undo?: () => void) {
  toasts.set({ text, isProblem, undo });
  clearTimeout(timer);
  timer = setTimeout(() => toasts.set({ text: "" }), undo ? 15000 : TOAST_MS);
}

/** Shows why something failed. Made to be passed as `onError`. */
export const toastError = (error: Error) => toast(error.message, true);

/** Tells screen readers something, without showing it. */
export function announce(text: string) {
  announcements.set([...announcements.get(), { id: ++lastID, text }].slice(-LOG_LENGTH));
}

/** The regions both appear in. They are always on the page, because an added region is not read. */
export function Messages() {
  const message = useSyncExternalStore(toasts.watch, toasts.get);
  const log = useSyncExternalStore(announcements.watch, announcements.get);
  return (
    <>
      <div
        role="status"
        className="pointer-events-none fixed inset-x-4 bottom-22 z-20 flex justify-center md:bottom-8"
      >
        {message.text && (
          <p className={`bg-ink px-4.5 py-3 text-bg ${message.isProblem ? "problem-mark" : ""}`}>
            {message.text}
            {message.undo && (
              <button
                type="button"
                className="pointer-events-auto ml-3 min-h-11 font-bold underline"
                onClick={() => {
                  toasts.set({ text: "" });
                  message.undo?.();
                }}
              >
                Undo
              </button>
            )}
          </p>
        )}
      </div>
      <div role="log" aria-live="polite" className="sr-only">
        {log.map(({ id, text }) => (
          <p key={id}>{text}</p>
        ))}
      </div>
    </>
  );
}
