// What every failure means to a person: a few words, a sentence, and at most two things to do. The
// classes are in docs/design/01, section 3, and the voice in docs/design/03, section 5: say what
// happened, whether trying again helps, then what to do.
import type { ErrorClass } from "../api/gen/model";
import { count, timeOfDay } from "./format";
import { siteName } from "./link";

/** Something a person can do about a failure. */
export type Action =
  | "cookies" // add a cookies file for the site
  | "retry"
  | "update" // update yt-dlp, then retry
  | "network" // open the allowed networks
  | "skip" // give up on it, though it might have worked
  | "dismiss" // give up on it, as nothing will help
  | "another"; // look up another link

export const ACTION_TEXT: Record<Action, string> = {
  cookies: "Add cookies",
  retry: "Try again",
  update: "Update yt-dlp and retry",
  network: "Allowed networks",
  skip: "Skip it",
  dismiss: "Dismiss",
  another: "Try another link",
};

export interface Failure {
  errorClass: ErrorClass | undefined;
  /** The server's sentence, which knows more than the class does: private, say, or taken down. */
  error?: string;
  site: string;
  /** Set while dlish is waiting to try again by itself. */
  runAfter?: string;
  attempt?: number;
}

export interface Explanation {
  label: string;
  text: string;
  /** For something in the queue. Empty while dlish is dealing with it by itself. */
  actions: Action[];
}

/** One try, and five more after 1 minute, 10 minutes, 1, 6 and 24 hours. */
const TRIES = 6;

/** Explains a failed or waiting download. */
export function explain(failure: Failure, now = new Date()): Explanation {
  const { errorClass, error, runAfter, attempt = 0 } = failure;
  const site = siteName(failure.site);
  const again = runAfter ? `Trying again at ${timeOfDay(runAfter, now)}` : "";

  switch (errorClass) {
    case "network": {
      const triesLeft = Math.max(TRIES - attempt, 1);
      return again
        ? {
            label: "Network trouble.",
            text: `${error ?? "The connection to the site failed."} ${again}, with ${count(triesLeft, "try", "tries")} left.`,
            actions: ["retry"],
          }
        : {
            label: "Network trouble.",
            text: `${site} could not be reached, and dlish has stopped trying. Check the connection, then try again.`,
            actions: ["retry", "skip"],
          };
    }
    case "rate_limited":
      return again
        ? { label: "Slowed down.", text: `${site} asked dlish to slow down. ${again}.`, actions: [] }
        : {
            label: "Slowed down.",
            text: `${site} kept refusing this one while it answered others, so dlish has stopped trying. Wait a few hours, then try again.`,
            actions: ["retry", "skip"],
          };
    case "needs_login":
      return {
        label: "Needs sign-in.",
        text: `${site} shows this one only to people who are signed in. Add a cookies file and dlish tries again.`,
        actions: ["cookies", "skip"],
      };
    case "members_only":
      return {
        label: "Members only.",
        text: "Only paying members of this channel can watch it. If you are one, add a cookies file.",
        actions: ["cookies", "skip"],
      };
    case "unavailable":
      return {
        label: "Not available.",
        text: `${error ?? "It was removed, is private, or is blocked in your country."} Trying again will not help.`,
        actions: ["dismiss"],
      };
    case "not_live_yet":
      return {
        label: "Not started yet.",
        text: runAfter
          ? `dlish starts when the stream does, and looks again at ${timeOfDay(runAfter, now)}.`
          : "The stream has no start time yet. Try again when it is on.",
        actions: runAfter ? ["skip"] : ["retry", "skip"],
      };
    case "extractor":
      return {
        label: "yt-dlp needs an update.",
        text: `${site} changed something that this version of yt-dlp does not understand.`,
        actions: ["update", "skip"],
      };
    case "disk_full":
      return {
        label: "The disk is full.",
        text: "Make some room, then try again. What was already downloaded is kept.",
        actions: ["retry", "skip"],
      };
    case "unsupported":
      return {
        label: "Cannot be downloaded.",
        text: `${error ?? "yt-dlp does not know how to find a video there."} Trying again will not help.`,
        actions: ["dismiss"],
      };
    case "blocked":
      return {
        label: "Blocked by dlish.",
        text: "The link leads to a private address on your network. If you trust it, allow that network in Settings, then try again.",
        actions: ["network", "retry"],
      };
    case "cancelled":
      return { label: "Cancelled.", text: "Someone stopped this download.", actions: ["retry", "dismiss"] };
    default:
      return {
        label: "Did not work.",
        text: error ? `yt-dlp said: ${error}` : "yt-dlp stopped without saying why.",
        actions: ["retry", "skip"],
      };
  }
}

/** Explains why a pasted link could not be looked up. Nothing is queued, so there is nothing to skip. */
export function explainLookup(
  errorClass: ErrorClass | undefined,
  link: { site: string; error?: string },
): Explanation {
  const site = siteName(link.site);
  switch (errorClass) {
    case "unsupported":
      return {
        label: "No video found at that link",
        text: "dlish loaded the page, and yt-dlp does not know how to find a video on it. That usually means one of these:",
        actions: ["another"],
      };
    case "needs_login":
      return {
        label: `${site} wants you signed in for this one`,
        text: "dlish can use cookies from a browser where you are signed in. Nothing else about the link is wrong.",
        actions: ["cookies", "another"],
      };
    case "members_only":
      return {
        label: "This one is for paying members",
        text: "If you are a member of this channel, dlish can use cookies from a browser where you are signed in.",
        actions: ["cookies", "another"],
      };
    case "unavailable":
      return {
        label: "This one is not available",
        text: `${link.error ?? "It was removed, is private, or is blocked in your country."} Trying again will not help.`,
        actions: ["another"],
      };
    case "not_live_yet":
      return {
        label: "This stream has not started",
        text: `${site} has nothing to show yet. Look it up again when the stream is on.`,
        actions: ["retry", "another"],
      };
    case "rate_limited":
      return {
        label: `${site} asked dlish to slow down`,
        text: "Waiting an hour usually helps. The link itself may be fine.",
        actions: ["retry", "another"],
      };
    case "network":
      return {
        label: `${site} did not answer`,
        text: `${link.error ?? "The connection to the site failed."} Check the link and your connection, then try again.`,
        actions: ["retry", "another"],
      };
    case "extractor":
      return {
        label: `${site} changed something. yt-dlp needs an update`,
        text: "dlish tests a new version first and goes back to the old one if the test fails.",
        actions: ["update", "another"],
      };
    case "blocked":
      return {
        label: "That address is on your own network",
        text: "dlish does not download from private addresses unless you allow them. If you trust this one, add its network in Settings.",
        actions: ["network", "another"],
      };
    case "disk_full":
      return {
        label: "The disk is full",
        text: "dlish needs a little room even to look at a link. Make some, then try again.",
        actions: ["retry"],
      };
    default:
      return {
        label: "That did not work",
        text: link.error ?? "yt-dlp stopped without saying why.",
        actions: ["retry", "another"],
      };
  }
}
