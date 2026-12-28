// Links as people paste them, and sites as people say them.

/**
 * Returns a usable link, or undefined. A missing "https://" is added, as browsers do, but only to
 * something that looks like a public address: other text on the clipboard is not a link.
 */
export function readLink(text: string): string | undefined {
  const trimmed = text.trim();
  if (/^https?:\/\/\S+$/i.test(trimmed)) return URL.canParse(trimmed) ? trimmed : undefined;
  const isBareAddress = /^[\w-]+(\.[\w-]+)+(\/\S*)?$/.test(trimmed);
  return isBareAddress ? `https://${trimmed}` : undefined;
}

/** The host without "www.", which is how dlish names a site. */
export function siteOf(link: string): string {
  try {
    return new URL(link).hostname.replace(/^www\./, "");
  } catch {
    return "";
  }
}

const names: Record<string, string> = {
  "youtube.com": "YouTube",
  "youtu.be": "YouTube",
  "vimeo.com": "Vimeo",
  "twitch.tv": "Twitch",
};

/** "YouTube" for the best known sites, and the host for the rest. */
export const siteName = (site: string) => names[site] ?? (site || "The site");

/** Some apps share a title and link together, leaving the URL field empty. */
export function sharedLink(url: string, text: string): string {
  const direct = url.trim();
  if (/^https?:\/\/[^/\s?#]\S*$/i.test(direct) && URL.canParse(direct)) return direct;
  for (const match of text.matchAll(/(?:^|[\s(<"'“])((?:https?):\/\/[^\s<>"”]+)/gi)) {
    let candidate = match[1]?.replace(/[.,;!?'’]+$/, "") ?? "";
    if (candidate.endsWith(")") && !candidate.includes("(")) candidate = candidate.slice(0, -1);
    if (URL.canParse(candidate)) return candidate;
  }
  return "";
}
