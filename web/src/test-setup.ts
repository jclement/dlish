// What jsdom lacks and the app needs.
import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

window.scrollTo = () => {};

// A track's cues never load here, so nothing but its mode can change.
Object.defineProperty(HTMLTrackElement.prototype, "track", {
  get() {
    return Object.assign(new EventTarget(), { mode: "disabled", activeCues: null });
  },
});

if (!HTMLDialogElement.prototype.showModal) {
  HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  HTMLDialogElement.prototype.close = function () {
    this.open = false;
    this.dispatchEvent(new Event("close"));
  };
}
