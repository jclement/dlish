// The keys that video players share. They work anywhere on the page, except where a key already means
// something, such as space on a button.
import { useEffect, useRef } from "react";

export interface Controls {
  toggle: () => void;
  skip: (seconds: number) => void;
  louder: (by: number) => void;
  mute: () => void;
  fullScreen: () => void;
  captions: () => void;
  faster: (steps: number) => void;
}

/** What a key does. Undefined means it is not ours. */
export function actionFor(key: string, controls: Controls): (() => void) | undefined {
  const actions: Record<string, () => void> = {
    " ": controls.toggle,
    k: controls.toggle,
    j: () => controls.skip(-10),
    l: () => controls.skip(10),
    ArrowLeft: () => controls.skip(-5),
    ArrowRight: () => controls.skip(5),
    ArrowUp: () => controls.louder(0.1),
    ArrowDown: () => controls.louder(-0.1),
    m: controls.mute,
    f: controls.fullScreen,
    c: controls.captions,
    "<": () => controls.faster(-1),
    ">": () => controls.faster(1),
  };
  const name = key.length === 1 ? key.toLowerCase() : key;
  return Object.hasOwn(actions, name) ? actions[name] : undefined;
}

const TYPING = "input:not([type=range]), textarea, select, [contenteditable]";
const PRESSABLE = "button, a, summary, input, select";

/** `player` is the element inside which the up and down arrows change the volume and not the page. */
export function useKeys(controls: Controls, player: { readonly current: HTMLElement | null }) {
  const latest = useRef(controls);
  latest.current = controls;
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey) return;
      const target = event.target instanceof Element ? event.target : document.body;
      if (target.closest(TYPING) || target.closest("dialog")) return;
      if (event.key === " " && target.closest(PRESSABLE)) return;
      if (/^Arrow/.test(event.key) && target.matches("input[type=range]")) return;
      if (/^Arrow(Up|Down)$/.test(event.key) && !player.current?.contains(target)) return;
      const action = actionFor(event.key, latest.current);
      if (!action) return;
      event.preventDefault();
      action();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [player]);
}
