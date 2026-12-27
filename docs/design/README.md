# dlish: the plan

dlish is a self-hosted container that downloads web video with yt-dlp, files it by rules you can
read, and leaves an archive that Jellyfin understands without a plugin.

Status: accepted by Jeff on 2026-12-27. Step 1 is done and in use. Building steps 2 and 3.

Accepted as recommended:

- **Live:** v1 records a live link you paste. Subscriptions fetch the replay after a stream ends.
  Recording a channel automatically whenever it goes live comes after v1.
- **Brand:** tape and marker.
- **yt-dlp:** nightly builds, updated unattended with the checks in `01` section 4.
- **Rules:** edited only in the UI, with a read-only YAML export.

The other "Decisions for Jeff" in each document follow their recommendation unless he says otherwise.

| Document | Owns |
|---|---|
| [00-brief](00-brief.md) | The original ask and starting assumptions |
| [01-features-and-engine](01-features-and-engine.md) | Features, downloading, yt-dlp updates, security |
| [02-library-and-jellyfin](02-library-and-jellyfin.md) | Folders, naming, sidecars, rules, Jellyfin |
| [03-ux](03-ux.md) and [mockups](mockups/index.html) | Brand, screens, wording |
| [04-shows-and-watching](04-shows-and-watching.md) | Whole shows, subscriptions, browsing, playing, searching |

**Where they disagree, this page wins.**

## Disagreements settled

| Question | Decision | Why |
|---|---|---|
| Staging folder: `/media/.dlish` or one per library? | `<library>/.dlish/<job>/` | Libraries may be separate mounts, and rename is only atomic within one filesystem |
| New install: one library or three? | Three (Shows, Videos, Music) and two rules, as in `02` | A lone Videos library would file the first subscription in the wrong layout |
| Is each video of a subscription routed, or the subscription as a whole? | As a whole, once, when you subscribe | A series must not scatter. Length and live rules apply to one-off links only, so the "long streams" example in `02` does too |
| How much does a new subscription download? | Channels: new videos only. Playlists: everything | People add a playlist because they want what is in it. The button shows the count |
| Settings backup: nightly JSON or YAML on change? | One read-only YAML export on each change: libraries, rules, subscriptions and tombstones; never cookies or keys | One format, always current |
| Sign-in: passkeys or a password? | One local account with a password | Passkeys need HTTPS, and many home servers are reached at plain `http://nas:8080`. Passkeys can come later |
| Cookies: opt in for each download? | Used only after a site refuses without them | The choice is made when you add cookies for a site; nothing is sent while it is not needed |
| A player and browsing, or leave that to Jellyfin? | Both: dlish browses, searches and plays; Jellyfin stays for televisions | Jeff asked for it on 2026-12-27, after using step 1 |
| `PUID`/`PGID`, or a non-root container? | Compose `user: "1000:1000"`; no `PUID`/`PGID` | Those variables need a root start and extra capabilities. The startup check explains permission errors |

The sketch in `01` section 6 also needs: `library.layout`, `library.jellyfin_path`, and a permanent
`season` and `episode` on `item`.

## Build order

Each step is usable by itself.

1. **Paste, route, file.** Container, sign-in, probe, preview, rules with the tester, the queue,
   sidecars, retries with reasons, the outbound proxy, and yt-dlp self-update.
2. **Shows and subscriptions.** Whole channels, playlists and series, once or kept up to date; skip
   filters, retention, deleting, tombstones (`04` sections 1–2).
3. **Watching.** Browse, search and a player (`04` sections 3–5). Built alongside step 2.
4. **Jellyfin.** Library setup button, targeted refresh, path check. Files already work in step 1.
5. **Archive care.** Re-file with preview, import an existing yt-dlp archive, rebuild from disk.
6. **Live recording** of a pasted URL, webhook, share target and bookmarklet.

That completes v1. First afterwards: MCP server, automatic live recording, OIDC sign-in.

## Prove before building on it

- Resuming `--live-from-start` after a restart.
- Throughput through the outbound proxy with a 4K download.
- Six-digit episode numbers in Plex.
- Rename behaviour on real NFS and SMB shares.
