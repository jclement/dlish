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
| `internal/playback` | Read stored videos, and repackage or convert them for a browser with ffmpeg | nothing of ours |
| `internal/captions` | Turn subtitle files into plain text with times | nothing of ours |
| `internal/indexer` | Read chapters and subtitles from disk for the search, in the background | `store`, `filing`, `playback`, `captions` |
| `internal/store` | SQLite and migrations. All SQL lives here | `model` |
| `internal/queue` | Schedule and run jobs, retries, per-site limits, crash recovery | all above |
| `internal/api` | HTTP, sign-in, server-sent events, embedded web UI | `queue`, `store`, `routing`, `filing`, `picture`, `ytdlp`, `playback`, `captions` |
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
   formats with such an address, and refuses live streams for ordinary downloads (`guardArgs` in `internal/ytdlp`).
   ffmpeg may not fetch `https` either: it would need its `httpproxy` protocol, with which a playlist
   can reach any address. The formats it may read are limited too, because some, such as IMF, open
   addresses unchecked. yt-dlp reads playlists itself, so this costs only what it leaves to ffmpeg:
   clips cut from a longer video, as on YouTube, and playlists with encryption that it cannot read.
   Those fail with a message that says so.
   Explicit recordings use separate arguments in `internal/ytdlp/live.go`. Each selected track
   must use generated DASH, or native static DASH for the same formats just after the end.
   Capture runs without ffmpeg and aborts on unavailable fragments. For a repeated failure
   on YouTube, dlish checks the missing piece and its successor through the same egress
   proxy. Signed URLs stay in memory. On resume dlish restores lost positions from copies
   beside the tracks and clears loose fragments. dlish joins local MP4 tracks with the fd protocol and
   mov demuxer. It drops repeated decode timestamps, ends at the shorter track and checks
   for internal gaps. A separate metadata request can convert a local thumbnail to JPEG.
   Only scrubbed JSON and the picture leave its temporary directory.
2. **yt-dlp never chooses a path.** It writes `media.%(ext)s` in a job folder. `filing` names the
   result and writes only through `os.Root`.
3. **Staging is `<library>/.dlish/<job>-<video hash>/`,** so the final rename stays on one filesystem.
   Sidecars move first and the video last.
4. **Never overwrite, never delete without being asked.** A library whose `.dlish-library` marker is
   absent is treated as unmounted: change nothing. `filing.Remove` handles deletion. After an agreed
   move, `filing.MoveFS.RemoveOriginal` checks the new copy before removing the earlier one. See "How a video is deleted" and "How a show is deleted".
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
- **A claim belongs to one job.** On disks without hard links, the job saves a random marker for
  each destination in its journal before creating that name exclusively. It checks the marker
  before renaming over it. Recovery accepts an empty, zero-filled or truncated marker only
  up to the marker length and only if the journal recorded a free name. For older journals,
  only the interrupted step can have left an empty claim, and never assume so for a file
  the plan would have kept.
- **An interrupted hard link can look like two files.** Some shares give each name its own file number.
  After a crash between linking and unlinking, matching file numbers prove the link. Otherwise dlish compares
  the contents. Equal bytes let it finish, but it records the destination as found before staging goes.
  Undo leaves an uncertain sidecar alone. If the video itself is there with the same contents and the link
  cannot be proved, the job must finish so the video stays on record.
- **A plain link's identity** is yt-dlp's ID and a hash of the page's address, because that ID is only
  the last part of it. A link whose address changes each time therefore counts as new each time.
- **Waiting is not failing.** A full disk, a disk that is not mounted and a stream that has not ended do not use
  up attempts. A full disk pauses everything until 1 GB more is free or someone asks for a retry.
- **One refused video does not hold the rest.** A rate limit pauses the site for an hour. The job that met it
  waits longer, 2 hours and then twice as long each time up to 16, so others go first. Refusals are counted apart
  from failures. A pause or shutdown after a refusal keeps both waits. A refusal counts against the job
  only if the site has served another since it last refused this one
  (`store.AnsweredOthers`), and the fourth such ends it. So a site that refuses everything is waited for, however
  long that takes. Until it serves something again, whoever was refused least goes first, so that a few videos
  that are always refused cannot take every turn (`inTurn`).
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

## How subtitles come later

A job of the kind `subtitles` (`queue/subtitles.go`, `store/subtitles.go`) fetches them for a video that is filed
already. Profiles leave machine-made subtitles out, and most videos have no others.

- **It is a job like a download**, so the same claims, leases, pauses, holds and refusals apply, and a site has
  one at a time, one request to look at a video. For one video it runs just after pasted links; for many,
  after new videos and before the back catalogue, since each takes moments and an old channel can take weeks.
- **The video stays `have`**, whatever becomes of the job, and does not count as newly arrived. It can be
  watched, and deleted: that ends the job, and so does anything else that takes the video off the disk. Limits
  spare it only while the job runs or files. If the video turns out to be gone, the job ends by itself and the
  video counts as missing, so that it can be downloaded again.
- **Filing only adds** (`filing.AddSubtitles`). It uses the journal, names the files after the video and moves
  nothing but subtitles. One that is there stays, and is recorded as found and not as dlish's own. Each run
  starts from an empty staging folder, because yt-dlp takes half a file for a whole one.
- **It never holds up downloads.** A refusal of a subtitle file alone pauses only the searches of that site
  (`subtitles_pause`). A refusal of the whole site pauses everything there, and afterwards every download that can
  run goes before the searches, however many wait, until one of them is answered. A search asked for by hand keeps
  its place. A site that wants a signed-in
  account for three in a row gets no searches for a day; the show's downloads go on.
- **Many take their time.** After a search that was one of many, the next such one waits about 30 seconds.
  Otherwise they would be faster than any download, and near the number of requests at which YouTube refuses.
- **None is an answer, not a failure.** It counts only if yt-dlp says that the site lists none in these languages
  and gave no warning about something it could not fetch (`ytdlp/subtitles.go`). An empty file, a missing one and
  subtitles that the site holds back, if they were asked for, are failures. `no_subtitles` notes for which
  languages, and whether machine-made ones would have done. Asking for many passes over a video only if that
  covers the new wishes. If only some languages came, it notes the others, and whether the site has none or they
  were lost; asking for many tries the lost ones again. When many were asked for, a video that is private, gone or for members counts as having
  none, so that nobody has to dismiss hundreds.
- **It says nothing about yt-dlp's health.** Neither success nor failure counts for or against the version in
  use, because subtitles do not show whether it can download.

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
- **Members-only videos** of a subscription are counted there and are not raised one by one. One that is
  left out only for that may open up later. dlish looks again after a day, then after 2, 4, 8 and so on, two
  videos a check at most, by queueing it as if it were new (`show_entry.look_at`).
- **Skipping** (`model.Skip`) is decided from the listing where it says enough, and again once the
  video's own page was read. What a site does not say never counts against a video. It is dropped only
  if every show that wants it skips it. `show_entry.left_out` says why, and the subscription shows how
  many. New filters
  apply to new and waiting videos, never to filed ones.
- **A channel's pictures** (`queue/artwork.go`) come with the first video filed where the show's folder
  has none. They belong to the folder, so deleting videos leaves them; deleting the show takes those
  that dlish wrote. A failure is only logged.
- **Numbers** are `S{year}E{MMDD}{NN}`, in the order videos are filed. A playlist whose first filed
  video has the site's own season and episode uses those. `series` keeps the choice for good, and a
  taken or missing number gets the next free one of its season. Season 0 is specials, filed in
  `Season 00`. An episode number without a season means nothing.

## How existing videos are imported

The API holds a short-lived scan per question. Only the server remembers which files each row
names. The queue reads a marked library through `os.Root`, ignoring links and hidden paths.
It never runs yt-dlp. It reads only bounded metadata and uses actual directory entries for paths.
At agreement it checks identity, size, time and metadata again. On shares that correct the
clock it records the observed time after a correction of up to two seconds. Disk reads hold
no queue or database lock. Each item, its show membership and file records commit together.
A failed row leaves the rest free to proceed. A restart loses
the preview and keeps the committed items. An archive-only identity is an ignored item.

When only size and time suggest another name for a file, import compares contents.
It caches digests per preview or agreement, sampling the start, middle and end of large
files before reading them in full. Equal videos are refused. Equal sidecars are omitted
from the later entry. A known alias or a read failure still stops that row.

Imports always set `found = 1`. Shared show files are never adopted. A missing video keeps its
item ID and gains no rights from its earlier paths. Only listings write subscription choices.
An explicitly requested video with found media takes no place in a subscription limit. Its date
still helps decide whether the listing order can be trusted for undated videos.
A nested or unsafe show folder never becomes the name for future downloads. Each preview
and agreement reads the possible owners once. The transaction checks indexed names and sizes
and looks for new filing destinations or moves before recording each video. If ownership
changes, the queue refreshes its view outside the transaction and retries that row once.

## How an existing video moves

- **Preview and agreement.** `queue.PlanMove` lists the paths, sidecars, shared files, NFO
  rewrites and refusals. A saved show keeps its library even after a one-time download or
  unsubscribe. Individual links use the first matching rule. An explicit target overrides both.
  A yes repeats the preview and checks a digest of the ordered plan and answer. A change
  returns a fresh question. Episode allocation during preview rolls back.
- **One worker per pair of free libraries.** Moves that share either library wait their turn.
  Stop skips unstarted videos. Playback can continue during a copy and during cleanup. The
  worker checks for viewers and refuses new playback only around the video rename and switch.
  The durable started flag protects the video from deletion and expiry. Other videos can still
  expire. A missing-file check consults that flag before and after looking at the disk. Starting
  a move takes the shelves lock briefly so it cannot start and undo during that look.
- **Publish without replacing.** The preview checks link counts and space for copies. Check
  again before copying. Probe exclusive rename or a hard link with provable identity on both
  disks. Probe names derive from the journal under `.dlish` so a retry can clean those exact
  names. Log both ends before a rename. A case change takes two hops. A pending rename
  normally needs one matching end. Two names require a logged link attempt and proof of
  identity. The video goes last. Only unsupported directory sync errors are tolerated.
- **Read costs.** Local renames check size and time without reading file contents. A layout
  change or different generated NFO length calls for new metadata. Preserve the older file
  under `.dlish`. Between libraries, log the incomplete file before creation, hash the input
  while copying and verify the flushed copy in one pass. Sync and close before setting the
  copy's time. If a share changes that time on rename, verify the digest before adopting the
  disk's time in the journal and catalog. Originals keep their usual checks. Recovery can need
  another read. The short catalog transaction checks settings, eligibility and prior records.
  The item, arrival time and watch row survive.
- **Cleanup and recovery.** After the switch, retire an original to its journalled private name.
  Save that step before unlinking, so a retry never takes a later occupant of the public name.
  Require separate single-link files, check the markers, compare byte for byte and verify the
  digest during comparison. Save removal before advancing. A changed sidecar stays without
  blocking the video. Before the switch, undo in reverse order and verify the survivor before
  discarding a complete copy. If a sidecar's old name is taken, leave both files.
- **Paused moves.** An untouched failure releases its row. An interrupted move that cannot
  finish or undo keeps the plan, journal, phase, library references and reason in `refile`.
  Retry after ten minutes or on request. Stop trying drops untouched work and undoes unfinished
  publication when possible. Between libraries, if either disk is away before the switch, the old
  names are still on record. Release the move and leave all files alone. Within one library the
  only video may have a private name, so keep the undo request until that disk returns. After
  the switch, release the recorded video without cleanup. Report possible paths from the journal.
- **Whole shows.** Plan episodes first and check for remaining episodes before moving shared
  files and again at the switch. If an episode stayed behind, a new preview can finish the
  folder in another order. When leaving a show layout, save unchanged show files with no
  public destination in `.dlish`. Leave changed artwork in place. Prune only empty directories
  with a recorded identity from a successful mkdir.

## How a video is deleted

`store/keeping.go` decides, `queue/keeping.go` acts, `filing/remove.go` touches the disk.

- **The database first.** The item becomes a tombstone (`deleted`), and its file records stay until the
  files are gone. If dlish stops in between, the next round finishes it. If someone asks for the video
  again first, nothing is deleted yet. Files are not filed and deleted at the same time (`Queue.shelves`).
- **Only dlish's own files.** `file.found` marks one that was in the library before dlish came to file
  it. That one stays, and so does one whose size or time has changed, a symlink, whatever else is in the
  folder, and what the show shares. The folder goes only when it is empty. The time is read back from the
  disk after filing, and 2 seconds of difference count as none, because FAT and some network shares round.
- **A new copy replaces a deleted one.** If a deleted video is asked for again before its files are gone, or after they
  could not be deleted, the new copy may go to another folder. Asking marks those files (`found = 3`). The transaction
  that records the new copy makes those that are not part of it `old` (`replaceFiles`), and only after that they are
  deleted by the same rules. Those that cannot be deleted yet stay on record and are tried again every hour. Nothing
  shows them or counts them as the video's. A video that was only missing, or is fetched again, is another matter:
  nobody agreed to delete anything, so its earlier files stay on disk without a record. Subtitles that lie beside the
  new video under its name stay on record in every case (`subtitlesBeside`).
- **A cancelled download can leave files on record.** Whether the video was deleted or only missing,
  Delete checks what is still there. If only sidecars remain, a person can delete them from the video's
  sheet. A group deletion leaves them alone and says the video is missing.
- **An old file may be one in use**, under another name: a disk can take two names for equal, and the folder of one
  library can lie in that of another or be a link to it. So each is compared on disk with the files that stay, in all
  libraries (`withoutUsed`). Even with different file numbers, equal size and times within two seconds
  suffice to spare the old name, on local disks too. That can leave a separate copy on disk without a record.
  If a library cannot be checked, deletion waits. Taking ownership through another name needs proof that
  the file is the same one dlish wrote for this video, as well as matching size and time.
- **The question comes from the same code.** `filing.Examine` says for each file what `filing.Remove` would
  do. If no file would go, nothing is deleted and the record stays: another disk may be mounted there, or a
  share or a restored backup may show other times than before. A video whose files are all gone can be taken
  off the list instead (`Queue.TakeOff`), which makes it `missing` and touches no file. Files that cannot be
  deleted stay on record, and the video's sheet says so until they are gone.
- **Which are the newest** (`isNewer`). Dates decide. Where they are equal or missing, the order of the
  listing does (`show_entry.place`), unless it contradicts the dates anywhere. A listing has an order only if
  every entry has a date, or every one an episode number, and all of them run one way. Without that, only a
  YouTube channel is known to begin with its newest video (`newestFirst`). A new video has a place only if it
  was listed above all known ones, and known ones that are missing above it then lose theirs. If a playlist
  grows at its other end, its places are forgotten.
- **A number never deletes a video while it keeps an older one** (`beyond`). A video goes only if N others are
  certainly newer, and every video that the number keeps is too. So one video of unknown age can hold up the
  others. The question and the subscription's page say how many stay for that reason.
- **What was told is what is saved.** Counting and deleting use one function (`findSpare`). The question names
  every video that goes. A change of the limits, or going on after a pause, names the videos a person agreed
  to lose, and is refused with a fresh list if it would now delete another. A change holds only what the
  person changed, and is read and written in one transaction, so an old page or a slow line brings nothing
  back.
- **What a subscription no longer keeps** is deleted every hour and after each of its downloads: beyond
  the newest N, or N days after arriving. An arrival from before the subscription or before the video was
  published was noted by a wrong clock and does not count. It spares what a person asked for
  (`item.asked`: pasted, moved up, or part of a list downloaded once), what another show wants, what
  came before the present subscription, what has an open download, and what is on a disk that is away.
  Paused subscriptions delete nothing. Ages count only once the machine's date has been steady for an
  hour. A video that nobody has watched here stays too, unless the subscription says it may go
  (`show.delete_unwatched`), and so does one that someone watched or marked within a day: it counts as
  watched at 90 % and may still be playing. Files recorded before dlish noted who wrote them (`found = 2`) or when they were changed are left to
  a person. A video whose own file someone changed, replaced or moved is passed over whole, with its
  sidecars, its record and its place on the Watch page.
- **It leaves the search.** Triggers take its title, and the chapters and subtitles read from it, out of the
  index with the change to `deleted`, not when its files are gone. The indexer saves nothing for it either.
  Its title comes back when someone asks for it again, and its files are read again once they are filed.
- **Nothing is left to watch.** Everything on the Watch page is an item in state `have`, so a deleted video
  is gone from it at once. Its `watch` row goes with it, and it starts afresh if it is fetched again.
- **No download for the bin.** A video that a limit would delete at once is dropped before it downloads, by
  the same rules, so not while unwatched ones stay. Its
  page is still read, because only that has the true date.

## How a show is deleted

Many videos at once, whole shows, or both. `store/deleting.go` decides, `queue/deleting.go` acts, and each
video goes the way above.

- **One function says what is covered** (`findDoom`), for the question and for the deletion. A show is named by
  its subscription or by its place on disk, and each leads to the other. It covers what is filed with the show,
  what it filed, and what waits for it. Its videos in another library are covered too, and named.
- **Three lists.** What goes. What goes only if the person ticks it: videos another show also wants, and in a
  whole show those somebody asked for one by one. What stays: a video whose own file was changed or is
  missing, one that is being filed or stopped half way through that, and one with a file that cannot be looked
  at. That last kind never holds up the others; only a library that is away as a whole does.
- **What was told is what happens.** The answer (`queue.Agreement`) holds every video of the three lists. If
  one would now go or stay in another way, or is new, nothing changes and the answer is a fresh question. It
  names each by its ID and the site's key, as an ID can come to mean another video.
- **No file goes that was not told of.** A video in the queue can have files from an earlier time, and a lost one
  can come back. If the question named them (`has_files`), they go. If not, they stay, and dlish drops its record
  of them, so that no later round deletes them. "In the queue" means a job of the kind `download`.
- **The answer is quick, the work is not.** `BeginDeletion` is one transaction: subscriptions end, waiting and
  running downloads stop, and the filed videos go on a list (`deletion_item`). It looks at no file.
  `keepDeleting` then takes one video at a time and rests between them, so that a network share and other
  writes get their turn. It looks at the files once more just before, and keeps the video if its own file has
  changed or gone meanwhile. The list survives a restart. A library that is away holds up only its own videos.
- **The newer wish wins.** Whoever asks for a video after the yes, or adds a list that has it, takes it off the
  list in the same transaction (`takeOff`). `DeleteAgreed` looks at the list in the transaction that marks the
  video as deleted, so there is no moment in between: either it stays, or it is deleted already and is fetched
  again. As a second safeguard the list notes when the video had arrived. If it has arrived again since, it
  stays. A show that is added again keeps its own files. If no person asked, but a check found it in another
  subscription, it stays too, and the report says so (`listed`).
- **A search for subtitles does not hold up a deletion, nor is it a wish to keep the video.** The yes ends one that
  is open, and so does the video's turn, whatever state it is in. Only while it puts files beside the video does
  the turn wait, for moments. What it had filed before is on record like any other file, so it counts in the
  question and goes with the video. While a video waits to be deleted, no new search is accepted for it.
- **Stop** (`StopDeletion`) keeps every video whose turn has not come. The one whose files are just going is
  finished. A subscription that ended with the deleting stays ended, and the report says so (`deletion_end`).
  What was only in the queue left it with the yes and counts as deleted. One whose old files had come back is
  looked at once more after that (`findStopped`), and is no longer missing if its video is there.
- **What did not go is said**, with the reason, on every page until someone dismisses it.
- **The show's own files** (`tvshow.nfo`, poster, fanart) are on record since `0006_deleting.sql` (`show_file`),
  with size and time, if dlish wrote them. When a whole show is deleted and no video of it is left, they go by
  the same rules, and then the folder if it is empty. Those from before that have no record, so they stay, and
  the question says so. They also stay if a video of the show did.
- **It stays deleted.** The entries remain, so no subscription or check fetches the videos again. Adding the
  show again works, and leaves them out unless the person says otherwise (`Pick.Again`).
- **Checks of one disk take turns** (`checkLibrary`). A check that meets another waits for it, so that a busy
  disk is not taken for a dead one.

## How Watch stays organized

Migration 0010 keeps group and archive marks beside `watch`, in `shelf` for a video and
`show_shelf` for a library and series key. A show mark covers future episodes. An episode
can have a group of its own without leaving its show. Either archive mark hides a video.
`onDisk` still uses the covering `item_browse` index. Only the quick sorter looks up channel
IDs for its page of single videos, after browsing. Search and direct playback include archived
videos. Continue, new arrivals and the choice of what plays next leave them out.

`Store.Sort` applies one selection in one transaction. Only watched changes expand a show to
its current episodes. The reply saves the fields changed on each row, including watch times and
position, so undoing a group change leaves later playback alone. A missing target rolls back
the selection. Group IDs are never reused. Deleting a group clears only its memberships.

For download decisions archived videos still hold their places among the newest. For expiry
they count only as evidence of listing order. Bringing videos back compares the limit before
and after, ignoring unwatched status and the viewing grace period. Returned or displaced
videos that would expire are marked as personally requested. Archived videos need an explicit
tick in a deletion plan. Deleting the last copy clears the show's group and archive marks.
Moving a show copies its marks in `RecordMove` and
keeps the old ones until the last episode leaves. When two places merge, the destination
group wins and either archive mark keeps the merged show safe.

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

## How notifications reach the owner

Migration 0009 records notifications alongside the changes to jobs, subscriptions,
moves and yt-dlp status. A retry of the same job or paused move cannot notify twice.
The migration and the job trigger share a view that excludes members-only videos
that the subscription merely notes. A subscription check alerts on its second
consecutive failure, or immediately when a person needs to act. The previous problem
and one alert flag distinguish those cases. A successful check ends the sequence.
An import never completes a download job. The API worker compares the queue’s disk
health with the last known set of troubled libraries. The first check sets a baseline.

The worker gathers one kind of event at a time and sends outside any transaction.
It gathers for 30 seconds and leaves at least 15 minutes between successful deliveries
of one kind. Test messages bypass both waits. Resolved problems leave the pending
list. A POST covers only IDs through the last one read. Later arrivals join a retry
with their own attempt counts. After four failed attempts, new video notices expire
and unresolved problems retry hourly. A successful delivery or Test clears the warning.
Pending events, waits and the warning survive restarts. A corrected clock cannot
leave a future send time or an impossible retry deadline blocking delivery.
Changing the address clears its backlog and both waits.
There is a small window for a duplicate if the receiver accepts a POST and dlish
stops before recording success.

Only the signed-in owner can set the destination. This HTTP client can reach a local
receiver directly. It follows no redirects, times out after five seconds and reads
at most 1 KiB of the reply body. The URL can contain a token, so neither request
errors nor replies are logged or passed through to the browser. See the
[webhook contract](docs/api.md#outgoing-webhook).

## What the API protects

Every route but four needs a session, and a test walks the route table to prove it. Changes must come
from the same origin and declare JSON. Pages may load only their own files; media may also come from
`blob:`, which is how a browser plays pieces that a script hands it. Thumbnails go through the
egress proxy and are served only if their bytes are JPEG, PNG, WebP or GIF.

Any site can open `/add?url=…` or `/add?text=…`. The app takes an explicit HTTP or HTTPS URL,
falling back to the first such link in text, and replaces the history entry with `/add`. The draft
stays in memory through sign-in. Only a user action starts a lookup. The original GET can still
appear in reverse proxy logs. The installed app uses the same server and has no service worker.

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
