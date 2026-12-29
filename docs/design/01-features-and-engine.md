# Features and download engine

Checked 2026-12-26 against yt-dlp 2026.12.12 source and docs. **[T]** = tested locally with
yt-dlp 2026.12.06 on macOS; **[U]** = unverified.

## 1. Is there a gap?

| Project | Does well | Users complain about |
|---|---|---|
| [Pinchflat](https://github.com/kieraneglin/pinchflat) | Closest to our idea: one container, media profiles, fast indexing, Jellyfin output | [On a development break](https://github.com/kieraneglin/pinchflat/issues/800); last release September 2025. [No re-filing after a template change](https://github.com/kieraneglin/pinchflat/issues/408); [deleted files come back](https://github.com/kieraneglin/pinchflat/issues/805); [members-only videos fill the queue](https://github.com/kieraneglin/pinchflat/issues/648) |
| [Tube Archivist](https://github.com/tubearchivist/tubearchivist) | Search, playback, watched state | YouTube only; needs Elasticsearch, Redis and 2–4 GB RAM; Jellyfin needs a plugin; [reindex deleted good metadata before fetching its replacement](https://github.com/tubearchivist/tubearchivist/issues/915) |
| [MeTube](https://github.com/alexta69/metube) | Paste and go, any site; now has subscriptions and SSRF protection | [No sign-in](https://github.com/alexta69/metube/issues/591); no routing rules or NFO in its docs |
| [ytdl-sub](https://github.com/jmbannon/ytdl-sub) | The best filing: NFO, artwork, Jellyfin/Plex/Kodi presets | You write YAML; its web GUI is mainly an editor **[U]** |
| [TubeSync](https://github.com/meeb/tubesync) | Active, patient retries, media-server refresh | [Manual downloads](https://github.com/meeb/tubesync/issues/384), [external deletions](https://github.com/meeb/tubesync/issues/361) and [sites beyond YouTube](https://github.com/meeb/tubesync/issues/466) were long-requested |

**None does all of it.** If you like YAML, ytdl-sub already solves filing and dlish is not
needed. The gap is MeTube's paste box with ytdl-sub's filing, set up in a UI by rules that
explain themselves.

## 2. Features

| Feature | When | Why |
|---|---|---|
| Ad hoc URLs, any yt-dlp site | **v1** | The core path |
| Playlists and channels, once or subscribed | **v1** | Second pillar |
| Backfill limit | **v1** | Default: new videos only; else last N, since a date, or all |
| Skip Shorts, members-only, by title or duration | **v1** | The noise users complain about |
| Audio only | **v1** | A quality profile, not a mode |
| Dedupe, tombstones | **v1** | Unique `(extractor, video id)`; anything deleted stays deleted |
| Retries with actionable reasons | **v1** | Most of the perceived quality |
| Subtitles, chapters, thumbnail, info JSON | **v1** | Cannot be recovered once a video is gone. Auto-generated subtitles are opt-in |
| SponsorBlock | **v1 mark**, later cut | Marks are chapters; cutting destroys the archive copy |
| Retention (keep last N, or N days) | **v1** | Per subscription, off by default |
| Record a live URL | **v1** | Section 3 |
| Auto-record subscribed live streams | later | v1 fetches the VOD after it ends |
| HTTP API and tokens | **v1** | The UI uses it anyway |
| Bookmarklet, PWA share target | **v1** | Cheap; share target needs HTTPS and is Android-first **[U]** |
| Sign-in | **v1** one local account; OIDC later | Holds cookies and starts processes: never open by default |
| Notifications | **v1** one webhook; more later | Failures and yt-dlp trouble only, by default |
| MCP server | later, first after v1 | Thin layer over the API |
| Quality upgrade | later | Early videos can lack high formats; needs safe replacement |
| Comments, multi-user, transcoding | **no** | Slow, big, or Jellyfin's job |
| Player, watched state, search inside videos | **v1** | First "no"; Jeff asked for it on 2026-12-27. See `04` |
| User scripts (`--exec`) | **no** | Webhook instead |

## 3. Engine

### Driving yt-dlp

Run the official standalone build with an argument array, never a shell, through our own thin
runner: [go-ytdlp](https://github.com/lrstanley/go-ytdlp) binds every flag, and we want about thirty.

1. **Probe**: `-J` for a video, `--flat-playlist -J` for a list. Feeds the preview and rules.
2. **Download** into `/media/.dlish/<job>/`, with the literal output name `media.%(ext)s`.
3. **File**: Go checks the results, builds the final name and renames.

Titles never reach yt-dlp's path handling, and re-filing reuses the filing code.

- **Progress**: `--newline --progress-delta 0.5 --progress-template 'download:DLP %(progress)j'`
  gives one JSON object per line; `postprocess:` covers merging. **[T]**
- **Cancel**: own process group, SIGINT, then SIGKILL after 10 s. SIGINT exits 1 and SIGTERM
  dies by signal; both leave the `.part`. **[T]**
- **Resume**: rerun the same command in the same directory; it continued from the exact byte
  against a server with Range support. **[T]** Re-probe first, since media URLs expire.
- **Archive**: our database is the truth. Do not use `--download-archive`; import and export
  its format.
- **Errors**: exit codes barely help (0, 1, 2 for usage, 101 for cancelled), so classify stderr
  with a tested pattern table. Show unmatched text verbatim.

| Class | Action |
|---|---|
| Network, 5xx | Retry: 1 m, 10 m, 1 h, 6 h, 24 h, then stop |
| Rate limited, bot check | Pause the whole **site** for an hour. Try this one again after 2 h, 4 h, 8 h, 16 h and so on; stop only if others were served meanwhile, 4 times |
| Sign-in, age, members | Stop; offer cookies |
| Private, removed, geo-blocked | Stop. Subscriptions recheck weekly, twice |
| Not live yet | Wait for the start time |
| 403 or extractor broken | Check for a yt-dlp update, then retry once |
| Disk full | Pause everything |

### Queue and politeness

The queue is SQLite rows with a lease; at start, orphaned jobs return to queued. Run three
downloads overall and **one per site**, with 5–10 s between them. yt-dlp puts YouTube's guest
limit near [300 videos an hour](https://github.com/yt-dlp/yt-dlp/wiki/Extractors#youtube).
Paste-box probes get their own slot, so a backfill never blocks a preview. Backfills run newest
first, below new videos.

### Finding new videos cheaply

- **YouTube channels**: `feeds/videos.xml?channel_id=…`, hourly with jitter. One small request,
  15 entries, `max-age=900`, no ETag. **[T]** It is undocumented, so it is only an accelerator.
- **Everything else, YouTube playlists included**: a flat listing every 6 hours. The entry I
  inspected had no date or live status **[T]**, so new items need a probe.
- **Safety net**: a flat listing of the newest 50 daily, and at once if all 15 feed entries are new.

### Cookies

Off by default. yt-dlp warns that using an account
[risks a temporary or permanent ban](https://github.com/yt-dlp/yt-dlp/wiki/Extractors#exporting-youtube-cookies),
and YouTube rotates cookies in open tabs. So: upload per site, recommend a throwaway account
exported from a private window, and use them only for jobs or subscriptions that opt in. Store
0600, never return them through the API, and give each job a copy, because yt-dlp writes the jar
back. Anyone who can read `/config` has that account.

### What YouTube needs today

- **A JavaScript runtime.** [Deno 2.3+](https://github.com/yt-dlp/yt-dlp/wiki/EJS) is recommended
  and runs scripts without file or network access. Ship it. The official executables bundle the
  solver scripts.
- **PO tokens: not by default.** yt-dlp picks clients that need none, though
  [some formats may be missing](https://github.com/yt-dlp/yt-dlp/wiki/PO-Token-Guide). The usual
  [provider](https://github.com/Brainicism/bgutil-ytdlp-pot-provider) is a second service plus a
  plugin, and warns of possible RCE if exposed. Later: optional sidecar.

This changes often: rely on yt-dlp's defaults and never hard-code a `player_client`.

### Live

- **Scheduled**: store the start time and wait in our scheduler, not with `--wait-for-video`,
  which ties up a process and dies with the container. Give up three days after the announced start.
- **From the start** uses yt-dlp’s experimental `--live-from-start` only for a pair of native
  generated DASH tracks. A stream needs a known start less than 12 hours ago. Other formats
  wait for someone to add the replay. Subscriptions still fetch replays.
- **Restart** keeps the format IDs, fragmented MP4 parts and yt-dlp checkpoints together in
  staging. Check the site after a clean exit too. Resume from saved positions while live.
  Retry after 5 seconds, 15 seconds, a minute, then every two minutes. Progress resets the
  wait. A 429 pauses the actual site as requested or for ten minutes. Restart a track pair
  after five minutes without progress on either track. After repeated failures over five
  minutes, skip one missing YouTube fragment only if the next one answers. Mark gaps.
  Network and library errors keep the parts and wait. Only answers from the site count.
  With parts, six odd answers spanning an hour of active checks allow a join.
  Warn if a track is behind. Local read errors need attention after a day or at the recording limit.
  Without parts, scheduled streams and the first 15 minutes of live streams allow time for
  formats to appear. Three private, deleted or cancelled answers over half an hour end
  an empty recording. The three-day deadline applies only with a known start and no pieces.
  Resume matching post-live DASH until both tracks finish. Warn if a track is behind
  at the end or the disk or time limit cuts the recording short. Waiting parts can be kept or discarded after confirmation.
- **Stop and keep** leaves a marker before stopping capture. Retry a failed join locally.
  Stop at 12 hours or when less than 5 GB or the space for joining remains. One recording
  has its own slot alongside downloads. Keep it between retries when there are pieces,
  until capture is sealed, cancelled, needs attention or reaches its limit. A stream still live after waiting past the
  limit gets up to 12 hours of its own and a warning that the beginning may be missing. Compose allows 60 seconds for shutdown.
- **Afterwards** the recording keeps the video ID. A later upload never replaces it by itself.

## 4. Keeping yt-dlp fresh

On 2026-08-18 a YouTube change broke downloads while stable was six weeks old;
[MeTube told users to switch to nightly](https://github.com/alexta69/metube/issues/1066).
Upstream [recommends nightly for regular users](https://github.com/yt-dlp/yt-dlp#update) and
calls stable "often stale".

1. The image bakes in a pinned version. That is the **floor**: dlish never runs anything older.
2. Daily, and after a burst of extractor failures, look for a newer nightly. Do not use `-U`: we
   need control of the swap.
3. Download the archive, check `SHA2-256SUMS` **and its GPG signature** against the key embedded
   in dlish, and unpack to `/config/yt-dlp/<version>/`. Both channels publish signatures.
4. **Canary**: `--version`, a download from a loopback fixture, then a probe of one public video.
   If the current version fails that probe too, do not judge, with one exception: if both are
   stopped only there, by a bot check, a network failure or a rate limit that lasts a day, accept
   the new one. On some networks YouTube always asks, and dlish would otherwise never update.
5. Switch atomically. Running jobs keep their old copy. Keep three versions.
6. **Roll back** if extractor failures rise in the next 20 jobs, skip that version, and tell the
   user. Settings offers pin, channel, and "update now".

Deno and ffmpeg change only with the image.

## 5. Security

yt-dlp has had [several high-severity advisories](https://github.com/yt-dlp/yt-dlp/security/advisories)
in 2026. Treat it as code that handles hostile input.

- **Argument injection**: accept only `http`/`https` URLs parsed by Go, and always put `--`
  before the URL. A URL of `--exec=…` was then rejected as a URL. **[T]** Pass
  `--ignore-config --no-plugin-dirs`, a minimal environment and an empty working directory,
  because yt-dlp can load configuration and plugins from there.
- **SSRF**: checking the pasted URL is not enough, since redirects, manifests and DNS come later.
  Run a **filtering proxy inside dlish on loopback** and pass `--proxy`. It resolves each name,
  refuses private, loopback, link-local and CGNAT addresses, and dials the address it checked,
  which defeats DNS rebinding. yt-dlp sent a metadata-address request to the proxy, and ffmpeg
  honoured `http_proxy`. **[T]** ffmpeg opens every other protocol itself, so it also gets a
  protocol whitelist. **[T]** The machine's own networks are refused too. An allowlist covers LAN sources. This contains requests, not
  a compromised process; throughput through it is **[U]**.
- **`--exec`**: never, along with `--netrc-cmd`, external downloaders, `--plugin-dirs`,
  `--config-locations`, `--enable-file-urls`, `--cookies-from-browser` and `--write-link`. Each
  runs code, reads local files or featured in an advisory.
- **Path traversal**: yt-dlp replaces slashes in titles **[T]**, but we do not rely on it. Go
  sanitises names and writes through `os.Root`, which refuses to leave the library.
- **File types**: only allowlisted media, subtitle and image extensions leave staging. A hostile
  manifest [could deliver a `.desktop` file as a subtitle](https://github.com/yt-dlp/yt-dlp/security/advisories/GHSA-c6mh-fpjc-4pr3).
- **info.json**: upstream says it
  [may contain cookies or tokens](https://github.com/yt-dlp/yt-dlp/blob/master/SECURITY.md).
  Remove headers, cookies and format URLs before filing it beside the video.
- **Extra arguments**: an **allowlist** of exact long names with checked values. A blocklist
  fails because yt-dlp accepts abbreviations: `--netrc-c` ran as `--netrc-cmd`. **[T]** Start
  with `--format-sort`, `--limit-rate`, `--sleep-requests`, `--concurrent-fragments`,
  `--impersonate`, and `--extractor-args` for named keys. No proxy options, which would bypass
  ours, and no "allow anything" switch.
- **Container**: non-root, no capabilities, read-only root filesystem.

## 6. Data model sketch

```
library       id, name, path, template, profile_id, metadata_style
rule          id, position, match_json, library_id
profile       id, name, video|audio, max_height, subs, sponsorblock, extra_args
subscription  id, url, extractor, source_id, library_id?, backfill_json, filter_json,
              retention_json, cookie_id?, next_check_at, last_error
item          id, extractor, video_id, title, channel, published_at, live_status,
              state(wanted|have|missing|deleted|ignored)   UNIQUE(extractor, video_id)
item_source   item_id, subscription_id, playlist_index
file          id, item_id, library_id, rel_path, kind, size, profile_id
job           id, item_id, kind, state, priority, site, attempt, run_after, lease_until,
              error_class, error_text, ytdlp_version
cookie        id, site, path, last_ok_at
ytdlp_version version, channel, verified_at, state(current|kept|rejected)
```

- An item exists once however many subscriptions list it. The first match files it; later ones
  only add an `item_source`.
- `missing` (gone from disk) and `deleted` never download again unless asked. If a library's
  root is unavailable, mark nothing missing.
- Items and files can be rebuilt from sidecars; rules, subscriptions and tombstones cannot, so
  back them up nightly as JSON in `/config`.

## Decisions for Jeff

1. **yt-dlp channel.** Recommend **nightly, updated automatically** with the checks above. The
   alternative, stable, went 63 days between releases this autumn. The cost is running new
   upstream code unattended.
2. **Live in v1.** Recommend recording a live URL you paste, while subscriptions wait for the
   VOD. If vanishing streams are why you asked, auto-record moves into v1 and is its
   riskiest part.
3. **Extra yt-dlp arguments.** Recommend the short allowlist. MeTube offers free-form options and
   [warns that they allow running commands](https://github.com/alexta69/metube#yt-dlp).
4. **Shared account cookies.** Recommend supporting them, off by default, with the ban warning.
   Leaving them out is safer but loses private, age-restricted and members-only videos.
