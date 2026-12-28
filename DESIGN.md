# How dlish is built

The product design and its reasons are in [docs/design](docs/design/README.md). This file is for
someone changing the code. Keep it true: a change that moves a boundary edits this file too.

## Packages

| Package | Job | May import |
|---|---|---|
| `internal/model` | Shared types, no logic | nothing of ours |
| `internal/ytdlp` | Build arguments, run yt-dlp, parse progress and info JSON, classify errors | `model` |
| `internal/egress` | Loopback proxy that refuses private addresses | nothing of ours |
| `internal/feed` | Read a YouTube channel's public feed, through the egress proxy | `model` |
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
- **A library whose disk is away holds up only itself.** Its jobs are not claimed until a check, once a
  minute, finds it well again. No job is claimed before the first check after a start.
- **Pause, stop and cancel** end yt-dlp but let filing finish, which takes moments. Cancelling a job
  whose filing failed takes back only what that job placed.
- **A site that wants someone signed in** is asked three times, not once for each video. After three such
  refusals in a row, with no success there in between, the show's other downloads from that site are held
  (`show.login_site`, so a restart keeps it) until cookies are added or someone says try again. A pasted
  link is never held.
- **Cookies** are tried only after a site refused without them, because an account used by a
  downloader can be banned.
- **Rolling yt-dlp back needs proof, not a count.** A site that changes breaks every version, and a
  run of removed videos looks like a broken one. So a video the current version cannot extract gets
  its one retry from the version before. If that works it is a vote against the current version; two
  votes from one site, with no success of the current version there in between, roll it back. Update
  checks run first, so a newer version always gets its chance.

## How a whole show works

A *show* is a channel or playlist someone added, once or as a subscription (`store/shows.go`,
`queue/shows.go`, `queue/check.go`). `show_entry` holds everything its site ever listed, also what
nobody wanted, because that is how a check knows what is new.

- **Adding asks the site once.** All entries and jobs are stored in one transaction, from the listing
  alone, so a restart leaves all of them or none. Each video's own page is read when its turn comes.
  Only then are its date and true identity certain: one that is older than asked for, or that dlish
  already has under another ID, is dropped before anything downloads.
- **A video exists once.** The first show that lists it files it. Others only point to it. If two shows
  want it from different dates on, the earlier date counts.
- **A generic list's identity** is hashed with its address like a plain link's, as yt-dlp's ID for it is
  only the last part of the address.
- **A check only adds.** An empty listing, another list behind the same link or an error is written
  down as a problem and changes nothing else. A shorter listing changes nothing. So nothing a site
  answers can mark a video as removed, and no check touches a file. What a feed found counts even if the
  listing after it fails.
- **An empty first answer is not an empty list.** A subscription to new videos only that began with one
  takes the first listing that has videos as already seen (`show.unlisted`).
- **Old is not new.** A video that appears in a channel's listing for the first time but was published
  before the subscription began is noted and left alone. YouTube's lists give only rough dates, such
  as "2 months ago", so a doubtful one is decided by its own page.
- **How often.** YouTube channels: their feed every hour, and the newest 50 of each tab every day or
  when all 15 videos of the feed are new, and everything if the 50th of any tab was not seen before.
  Everything else: the whole listing every 6 hours. Times vary
  by a tenth. A check waits while its site has asked for calm or its library is not there. A time further ahead than the longest wait
  was set by a wrong clock, and counts as now.
- **Order.** Pasted links, then new videos from checks, then the rest of a show that was added.
  Pasting the link of a video that waits with a show moves it to the front, however old it is.
- **Members-only videos** of a subscription are counted there and are not raised one by one.
- **Numbers** are `S{year}E{MMDD}{NN}`, in the order videos are filed. A playlist whose first filed
  video has the site's own season and episode uses those. `series` keeps the choice for good, and a
  taken or missing number gets the next free one of its season. Season 0 is specials, filed in
  `Season 00`. An episode number without a season means nothing.

## How a video plays

`GET /items/{id}/playback` lists up to three ways to play a video, cheapest first. The page asks its
own browser about each, starts with the first it accepts, and steps down by itself when one fails.

1. **The file itself,** with `Range`.
2. **The same streams repackaged** as fragmented MP4 in an HLS playlist (`remux.go`). Nothing is
   kept: the key frame index of the Matroska file gives the pieces, and each request copies one. It goes
   through a nameless file under `/config/cache`, so that a viewer on a slow line does not hold one of the
   four places for ffmpeg. There are at most 32 of those files.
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
- **A lost connection is not a video that cannot play.** The page asks until dlish answers, for up to a
  minute and a half, and then connects the same way at the same place. A way is given up only if it fails
  while dlish answers and showed less than 5 seconds since it was last connected. The page keeps the place
  itself: an element forgets it with every new source, and Firefox takes a lost connection for the end of
  the video.
- **Sound may outlast the picture.** A conversion repeats the last picture until the sound ends. One that
  begins after the picture's end has none to repeat, and shows black. Only for such files does ffmpeg wait
  for the slower of the two (`-max_interleave_delta 0`): where the sound ends first, it would convert all
  the rest before it gave out another piece.
- **Specials (season 0) are played last,** and never start by themselves after a regular episode.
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
subtitles come from the files: `internal/indexer` reads one video after another, the last one to arrive
first, rests as long as it worked, and saves each in one short transaction. It asks for the next video each
time, so a new arrival does not wait for the first run through a large library.

- **What cannot be read is tried again.** A missing file, a disk fault or a slow share says nothing about the
  video. It is due again after 10 minutes, then after twice as long each time, 8 times in 21 hours, and
  what could be read is found meanwhile. The page says how many videos are still to be read, and how many
  could not be. A file that ffprobe calls invalid is passed over at once, and other files start afresh.
- **A library whose disk is away,** or whose share answers with an error, is asked once in 10 minutes, not once for each video. That is not a try.
- **Stopping does not wait for a share that hangs:** 3 seconds, and then dlish ends without the indexer.
- **A passage is up to 8 lines,** so words on either side of a line break are found together. It keeps the
  time of each line. The video opens at the line whose different found words have the most letters, so
  "kettle" counts for more than "the".
- **Every beginning of a word finds it.** The indexes hold stems, so "universi" would find nothing between
  "univers" and "university". `word_search` holds the words as written, without their places, and gives up to
  30 that begin like the last one typed. In a test with 21 MB of subtitles the index of stems took 11 MB and
  this one 7 MB, a third of the size of the text.
- **No video hides the others.** If the best 600 passages come from few videos, the search is made again with 3
  from each video. It shows 40 videos, and says when there are more.
- **Two searches run at once.** The page gives up a search when its words change, and that ends the query.
- **Names of chapters are cut** at 300 bytes, and a video has at most 1,000, since a stranger wrote them.
- **Only letters, digits and accents reach FTS5,** each word in quotes, so nothing typed can be an operator.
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
