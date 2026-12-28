# How dlish is built

The product design and its reasons are in [docs/design](docs/design/README.md). This file is for
someone changing the code. Keep it true: a change that moves a boundary edits this file too.

## Packages

| Package | Job | May import |
|---|---|---|
| `internal/model` | Shared types, no logic | nothing of ours |
| `internal/ytdlp` | Build arguments, run yt-dlp, parse progress and info JSON, classify errors | `model` |
| `internal/egress` | Loopback proxy that refuses private addresses | nothing of ours |
| `internal/updater` | Install, verify, test, switch and roll back yt-dlp versions | `ytdlp`, `model` |
| `internal/routing` | Pure rule evaluation, with a reason for every rule | `model` |
| `internal/filing` | Templates, safe names, sidecars, and moving files into place | `model` |
| `internal/playback` | Read stored videos, and repackage or convert them for a browser with ffmpeg | nothing of ours |
| `internal/captions` | Turn subtitle files into plain text with times | nothing of ours |
| `internal/indexer` | Read chapters and subtitles from disk for the search, in the background | `store`, `filing`, `playback`, `captions` |
| `internal/store` | SQLite and migrations. All SQL lives here | `model` |
| `internal/queue` | Schedule and run jobs, retries, per-site limits, crash recovery | all above |
| `internal/api` | HTTP, sign-in, server-sent events, embedded web UI | `queue`, `store`, `routing`, `filing`, `ytdlp`, `playback`, `captions` |
| `internal/app` | Read the environment, check what is needed, wire everything, start and stop | all above |
| `internal/ytdlp/ytdlptest` | A shell script that stands in for yt-dlp, for tests only | nothing of ours |
| `web` | React interface | the HTTP API |

`ytdlp`, `egress`, `routing`, `filing`, `playback` and `captions` know nothing of the database or HTTP.

## Rules that hold everywhere

1. **yt-dlp is untrusted.** Arguments are an array, never a shell string. Only `http` and `https`
   URLs parsed by Go, always after `--`. It runs with `--ignore-config`, `--no-plugin-dirs`, a
   minimal environment and the egress proxy. The proxy's address carries a credential, so it goes in
   through standard input, never the arguments, which every local user can read. ffmpeg uses the
   proxy only for `http` and `https`, so yt-dlp gives it a list of allowed protocols, takes only
   formats with such an address, and refuses live streams (`guardArgs` in `internal/ytdlp`).
   ffmpeg may not fetch `https` either: it would need its `httpproxy` protocol, with which a playlist
   can reach any address. The formats it may read are limited too, because some, such as IMF, open
   addresses unchecked. yt-dlp reads playlists itself, so this costs only what it leaves to ffmpeg:
   clips cut from a longer video, as on YouTube, and playlists with encryption that it cannot read.
   Those fail with a message that says so.
2. **yt-dlp never chooses a path.** It writes `media.%(ext)s` in a job folder. `filing` names the
   result and writes only through `os.Root`.
3. **Staging is `<library>/.dlish/<job>-<video hash>/`,** so the final rename stays on one filesystem.
   Sidecars move first and the video last.
4. **Never overwrite, never delete without being asked.** A library whose `.dlish-library` marker is
   absent is treated as unmounted: change nothing.
5. **Routing explains itself.** Evaluation returns a verdict for every rule, not only the winner.
6. **Secrets** (cookies, API keys) never appear in logs, API responses, exports, `info.json` or media
   files.
7. Times are UTC in storage and code; the interface converts them.

## How a download runs

`queue` claims a job under a lease, downloads into staging, files through a journal, and completes.
The database is the truth: a crash at any point leaves a job that the next start takes over, and one
whose filing had begun goes straight back to filing. A lock on the config folder keeps a second dlish
out, which is what makes taking over at once safe.

- **The library is the truth, not the journal.** They are usually on different disks, and a power cut
  can take back what one had not written yet. A file and its folders are flushed before its name in
  staging goes, and staging is deleted only after every file was seen in the library with its size.
  A filing that finds one gone moves it again, or stops and keeps staging.
- **A plain link's identity** is yt-dlp's ID and a hash of the page's address, because that ID is only
  the last part of it. A link whose address changes each time therefore counts as new each time.
- **Waiting is not failing.** A rate limit, a full disk, a disk that is not mounted and a stream that
  has not ended do not use up attempts. A rate limit pauses the site; a full disk pauses everything
  until 1 GB more is free or someone asks for a retry.
- **Pause, stop and cancel** end yt-dlp but let filing finish, which takes moments. Cancelling a job
  whose filing failed takes back only what that job placed.
- **Cookies** are tried only after a site refused without them, because an account used by a
  downloader can be banned.
- **Rolling yt-dlp back needs proof, not a count.** A site that changes breaks every version, and a
  run of removed videos looks like a broken one. So a video the current version cannot extract gets
  its one retry from the version before. If that works it is a vote against the current version; two
  votes from one site, with no success of the current version there in between, roll it back. Update
  checks run first, so a newer version always gets its chance.

## How a video plays

`GET /items/{id}/playback` lists up to three ways to play a video, cheapest first. The page asks its
own browser about each, starts with the first it accepts, and steps down by itself when one fails.

1. **The file itself,** with `Range`.
2. **The same streams repackaged** as fragmented MP4 in an HLS playlist (`remux.go`). Nothing is
   stored: the key frame index of the Matroska file gives the pieces, and each request copies one.
3. **H.264 and AAC, up to 1080p** (`convert.go`), in pieces of 4 seconds under `/config/cache`.

- **The playlist is complete from the start,** so the browser can seek anywhere. A seek to a piece that
  is far from the one being made starts ffmpeg again at that place.
- **One conversion at a time,** at `nice` 10 and on at most half the cores. It stays at most 30 pieces
  ahead of the viewer. A second viewer is told whose video they wait for.
- **ffmpeg ends** when the page says it is done, when nobody asked for a piece for 30 seconds (a closed
  laptop says nothing), and with the server. It is killed as a process group.
- **The cache** holds at most 1 GiB, leaves 1 GiB of the disk free, and is emptied at start.
- **Stored files are hostile.** ffmpeg gets the open file, never a path: `filing.OpenFiled` opens it
  through `os.Root` and refuses anything but a regular file. The only protocol allowed is `fd` and
  the formats are limited, so a file cannot make ffmpeg open another one or an address.
- **Subtitles are text.** They are parsed and written again with everything escaped; the page shows
  them as text and never as HTML.
- **Playing never holds up filing.** Reading a video takes no lock. Saving how far one is waits at most
  2 seconds for the database and is otherwise skipped, since the next report comes soon.

### Why three ways, and what was tried

Tried on 2026-12-27 with Playwright 1.66 on a Mac, without a window: a 1080p60 VP9 file, a 4K60 AV1 file
and a 3-hour VP9 file, all Matroska with Opus. "Seek" is from asking until half a second had played.

| | The file | Repackaged | H.264 |
|---|---|---|---|
| Chromium | plays; seek 0.7 to 0.9 s | plays; 0.6 to 1.4 s | plays; 1.4 to 2.2 s |
| Firefox | plays; 0.8 to 1.1 s | plays; 0.6 to 1.6 s | plays; 1.1 to 3.2 s |
| WebKit | says no to Matroska | plays; 0.9 to 1.1 s | plays; 1.6 to 2.3 s |

The seeks went to the middle: 5:00 of 10:34, and 1:30:00 of 3 hours, which was no slower.

**Playwright's WebKit is not Safari.** Still unproven: whether Safari on a Mac or iPhone decodes VP9, and
AV1 on chips without a decoder for it, in place of saying so and stepping down; an iPhone's managed media
source; full screen, picture in picture and the lock screen there.

**Speed.** H.264 costs 0.55 seconds of processor time for each second of the VP9 file and 1.5 for the 4K AV1
file, on an Apple laptop core. Half of a 10-core server is five cores, so a core there may be three times
slower than that before the 4K file falls behind. It was not measured on such a server or a network share.

## How the search works

SQLite's FTS5, in two indexes. Titles, channels and descriptions are kept true by triggers. Chapters and
subtitles come from the files: `internal/indexer` reads one video after another, newest first, rests as
long as it worked, and saves each in one short transaction. A video whose files change is read again, a
damaged file is passed over, and one whose disk is away is tried again after 10 minutes. The page says how
many videos are still to be read.

- **A passage is up to 8 lines,** so words on either side of a line break are found together. It keeps the
  time of each line, and the first line with a found word is where the video opens.
- **Only letters and digits reach FTS5,** each word in quotes, so nothing typed can be an operator.
- **Lines are text.** The server sends a line in parts, some marked as found, and never as HTML.
- **Not found:** words from the middle of a sentence in languages written without spaces, such as Japanese,
  and words that are partly in the title and partly in what is said.

## What the API protects

Every route but four needs a session, and a test walks the route table to prove it. Changes must come
from the same origin and declare JSON. Pages may load only their own files; media may also come from
`blob:`, which is how a browser plays pieces that a script hands it. Thumbnails go through the
egress proxy and are served only if their bytes are JPEG, PNG, WebP or GIF.

The login limit counts by the connection's address, so behind a reverse proxy all visitors share one
allowance. Wrong passwords from many addresses only slow signing in, by two seconds for each try with
at most 32 waiting, so that a few strangers cannot keep the owner out. One address may hold 2 of those
places, where IPv6 counts by /64, and one IPv6 /48 may hold 4. Only a right password clears an address's
earlier tries. Someone with several hundred IPv4 addresses, or eight IPv6 /48 networks, can still hold
every place and so keep the owner from signing in for as long as they go on. Sessions that exist keep
working.

The first account can be made only under an address or a name that public DNS does not serve. A web
page can point its own name at a machine in the visitor's home (DNS rebinding) and would then count as
dlish's own origin.

The egress proxy refuses private addresses and the networks of the machine's own interfaces, since
devices at home usually have public IPv6 addresses. It cannot recognise other networks behind the same
router. An interface that claims more than a /16 (IPv4) or /48 (IPv6) counts with its own address only.

`libraries.yaml` in the config folder is rewritten after every change to libraries, rules and
profiles. It is an export: dlish never reads it.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `DLISH_ADDR` | `:8425` | Listen address |
| `DLISH_CONFIG_DIR` | `/config` | Database, yt-dlp versions, cookies, exports |
| `DLISH_MEDIA_DIR` | `/media` | Parent of the default libraries |
| `SUPPRESS_AUTH` | `false` | Development only: everyone is signed in. Refused unless `DLISH_ADDR` is a loopback address |

Everything else is set in the interface.
