// What jsdom lacks and the app needs.
import { cleanup, configure } from "@testing-library/react";
import { afterEach, vi } from "vitest";

// A busy computer can take longer than the usual second to show a page.
configure({ asyncUtilTimeout: 5000 });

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
