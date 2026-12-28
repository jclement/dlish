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
| `internal/picture` | Fetch thumbnails and channel pictures, through the egress proxy | `ytdlp` |
| `internal/updater` | Install, verify, test, switch and roll back yt-dlp versions | `ytdlp`, `model` |
| `internal/routing` | Pure rule evaluation, with a reason for every rule | `model` |
| `internal/filing` | Templates, safe names, sidecars, and moving files into place | `model` |
| `internal/store` | SQLite and migrations. All SQL lives here | `model` |
| `internal/queue` | Schedule and run jobs, retries, per-site limits, crash recovery | all above |
| `internal/api` | HTTP, sign-in, server-sent events, embedded web UI | `queue`, `store`, `routing`, `filing`, `picture`, `ytdlp` |
| `internal/app` | Read the environment, check what is needed, wire everything, start and stop | all above |
| `internal/ytdlp/ytdlptest` | A shell script that stands in for yt-dlp, for tests only | nothing of ours |
| `web` | React interface | the HTTP API |

`ytdlp`, `egress`, `routing` and `filing` know nothing of the database or HTTP.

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
   absent is treated as unmounted: change nothing. `filing.Remove` is the only thing that deletes a
   filed video. See "How a video is deleted".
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
- **Skipping** (`model.Skip`) is decided from the listing where it says enough, and again once the
  video's own page was read. What a site does not say never counts against a video. It is dropped only
  if every show that wants it skips it, and is then noted like any other that nobody chose. New filters
  apply to new and waiting videos, never to filed ones.
- **A channel's pictures** (`queue/artwork.go`) come with the first video filed where the show's folder
  has none. They belong to the folder, so deleting videos leaves them. A failure is only logged.
- **Numbers** are `S{year}E{MMDD}{NN}`, in the order videos are filed. A playlist whose first filed
  video has the site's own season and episode uses those. `series` keeps the choice for good, and a
  taken or missing number gets the next free one of its season. Season 0 is specials, filed in
  `Season 00`. An episode number without a season means nothing.

## How a video is deleted

`store/keeping.go` decides, `queue/keeping.go` acts, `filing/remove.go` touches the disk.

- **The database first.** The item becomes a tombstone (`deleted`), and its file records stay until the
  files are gone. If dlish stops in between, the next round finishes it. If someone asks for the video
  again first, nothing is deleted. Files are not filed and deleted at the same time (`Queue.shelves`).
- **Only dlish's own files.** `file.found` marks one that was in the library before dlish came to file
  it. That one stays, and so does one whose size has changed, a symlink, whatever else is in the folder,
  and what the show shares. The folder goes only when it is empty.
- **What a subscription no longer keeps** is deleted every hour and after each of its downloads: beyond
  the newest N by the date of publishing, or N days after arriving. It spares what a person asked for
  (`item.asked`: pasted, moved up, or part of a list downloaded once), what another show wants, what
  came before the present subscription, what has an open download, and what is on a disk that is away.
  Paused subscriptions delete nothing. Ages count only once the machine's date has been steady for an
  hour. Files recorded before dlish noted who wrote them (`found = 2`) are left to a person.
- **No download for the bin.** A video that has N newer ones already is dropped before it downloads. Its
  page is still read, because only that has the true date.

## What the API protects

Every route but four needs a session, and a test walks the route table to prove it. Changes must come
from the same origin and declare JSON. Pages may load only their own files. Thumbnails go through the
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

`libraries.yaml` in the config folder is rewritten after every change to libraries, rules, profiles and
subscriptions, and when a video is deleted, so that a new install can be told what not to fetch again.
It is an export: dlish never reads it.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `DLISH_ADDR` | `:8425` | Listen address |
| `DLISH_CONFIG_DIR` | `/config` | Database, yt-dlp versions, cookies, exports |
| `DLISH_MEDIA_DIR` | `/media` | Parent of the default libraries |
| `SUPPRESS_AUTH` | `false` | Development only: everyone is signed in. Refused unless `DLISH_ADDR` is a loopback address |

Everything else is set in the interface.
