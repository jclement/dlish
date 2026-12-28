// How this browser likes to play videos. Kept in the browser, since a phone and a desk differ.
import { useCallback, useState } from "react";

export interface Preferences {
  volume: number;
  isMuted: boolean;
  rate: number;
  /** The language of the captions, or empty for none. */
  captions: string;
  playsNext: boolean;
}

const KEY = "dlish.player";
const DEFAULTS: Preferences = { volume: 1, isMuted: false, rate: 1, captions: "", playsNext: true };

export const RATES = [0.5, 0.75, 1, 1.25, 1.5, 1.75, 2, 2.5, 3];

function read(): Preferences {
  try {
    const saved = JSON.parse(localStorage.getItem(KEY) ?? "{}") as Partial<Preferences>;
    const all = { ...DEFAULTS, ...saved };
    return RATES.includes(all.rate) && all.volume >= 0 && all.volume <= 1 ? all : DEFAULTS;
  } catch {
    return DEFAULTS; // storage may be switched off
  }
}

export function usePreferences() {
  const [preferences, set] = useState(read);
  const change = useCallback((part: Partial<Preferences>) => {
    set((old) => {
      const all = { ...old, ...part };
      try {
        localStorage.setItem(KEY, JSON.stringify(all));
      } catch {
        // Then it lasts as long as the page.
      }
      return all;
    });
  }, []);
  return [preferences, change] as const;
}
