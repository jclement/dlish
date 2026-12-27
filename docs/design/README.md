# dlish: the plan

dlish is a self-hosted container that downloads web video with yt-dlp, files it by rules you can
read, and leaves an archive that Jellyfin understands without a plugin.

Status: proposed. Nothing is built.

| Document | Owns |
|---|---|
| [00-brief](00-brief.md) | The original ask and starting assumptions |
| [01-features-and-engine](01-features-and-engine.md) | Features, downloading, yt-dlp updates, security |
| [02-library-and-jellyfin](02-library-and-jellyfin.md) | Folders, naming, sidecars, rules, Jellyfin |
| [03-ux](03-ux.md) and [mockups](mockups/index.html) | Brand, screens, wording |

**Where they disagree, this page wins.**

## Disagreements settled

| Question | Decision | Why |
|---|---|---|
| Staging folder: `/media/.dlish` or one per library? | `<library>/.dlish/<job>/` | Libraries may be separate mounts, and rename is only atomic within one filesystem |
| New install: one library or three? | Three (Shows, Videos, Music) and two rules, as in `02` | A lone Videos library would file the first subscription in the wrong layout |
| Is each video of a subscription routed, or the subscription as a whole? | As a whole, once, when you subscribe | A series must not scatter. Length and live rules apply to one-off links only, so the "long streams" example in `02` does too |
| How much does a new subscription download? | Channels: new videos only. Playlists: everything | People add a playlist because they want what is in it. The button shows the count |
| Settings backup: nightly JSON or YAML on change? | One read-only YAML export on each change: libraries, rules, subscriptions and tombstones; never cookies or keys | One format, always current |
| `PUID`/`PGID`, or a non-root container? | Compose `user: "1000:1000"`; no `PUID`/`PGID` | Those variables need a root start and extra capabilities. The startup check explains permission errors |

The sketch in `01` section 6 also needs: `library.layout`, `library.jellyfin_path`, and a permanent
`season` and `episode` on `item`.

## Build order

Each step is usable by itself.

1. **Paste, route, file.** Container, sign-in, probe, preview, rules with the tester, the queue,
   sidecars, retries with reasons, the outbound proxy, and yt-dlp self-update.
2. **Subscriptions.** Channels and playlists, backfill, skip filters, retention, tombstones.
3. **Jellyfin.** Library setup button, targeted refresh, path check. Files already work in step 1.
4. **Archive care.** Re-file with preview, import an existing yt-dlp archive, rebuild from disk.
5. **Live recording** of a pasted URL, webhook, share target and bookmarklet.

That completes v1. First afterwards: MCP server, automatic live recording, OIDC sign-in.

## Prove before building on it

- Resuming `--live-from-start` after a restart.
- Throughput through the outbound proxy with a 4K download.
- Six-digit episode numbers in Plex.
- Rename behaviour on real NFS and SMB shares.
