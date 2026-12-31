# Whole shows, and watching them here

Jeff, 2026-12-27, after using step 1: "we need show downloading", and "This thing should also have a
good player/search/browser interface". The second reverses "no player" in `01` and `03`. This page
wins over both. Two branches build it side by side: **shows** (sections 1–2) and **watching**
(sections 3–5).

## 1. Whole shows

A link to a channel, playlist or series offers two buttons on Add: **Download once** and
**Subscribe**. Both state the count: "Subscribe and download 24".

- **What to get:** everything, the newest N, since a date, or ticked episodes (once only). Channels
  start at "new videos only" to subscribe and at the newest 10 to download once. Playlists and
  series start at everything.
- Routed once, as a whole, with the preview showing the show's folder and one example path. The
  library and quality can be changed for this show, as for a single video.
- Adding never waits for hundreds of lookups. Entries are stored at once as wanted, and each video's
  full details are read when its turn comes. One that fails does not stop the rest.
- Already have it: skipped and linked to the show, never fetched twice. Deleted or skipped before:
  stays that way, and the count says so, unless you tick that you want those too.
- Newest first for channels, list order for playlists. A link pasted by hand goes ahead of a backfill.
- **Numbering:** `S{year}E{MMDD}{NN}` as in `02`, except a show whose site gives every episode a
  season and episode number uses those. The scheme is fixed per show when its first episode is filed,
  and a number never changes. If a site number is missing or taken, that show's episode gets the next
  free number in its season, never a date number.
- Channels also get `poster.jpg` and `fanart.jpg`.

## 2. Subscriptions

As in `01` sections 3 and 6 and `03` section 3, with the drawn screen:

- Checks: YouTube channels by feed hourly plus a flat listing daily; everything else by flat listing
  every 6 hours. Jitter, and a **Check now** button.
- Skip Shorts, live replays, members-only, by words in the title, by length.
- Retention: keep everything (default), the last N, or N days. It deletes only files that came
  from that subscription and that no other subscription or person asked for, and leaves a tombstone.
- **Delete a video** from its sheet: the files go, the row stays, it is not fetched again unless asked.
- **Select several** videos, a season or shows, on Watch, a show's page, Subscriptions and the history, and
  delete them together after a question that names every one. They go in the background.
  **Stop** keeps what has not gone yet. Whoever asks for a video again before its turn keeps it.
- Pause, edit, and two ways to end: **unsubscribe, keep the videos**, or **delete the show and its files**. What
  another show also wants, or someone pasted by hand, goes only if ticked.
- An unmounted library pauses everything about it. Nothing is marked missing or deleted.
- Subscriptions and tombstones join the YAML export.

## 3. Browse

Navigation becomes Home, **Watch**, Subscriptions, Libraries, Settings. Home stays the place to add
things and see what needs you. Watch is for what has arrived:

- **Continue watching**, newest arrivals, then shows and single videos as pictures. Filter by library
  and watched status. Sort by newest, title or length. The address remembers the filters.
- **Groups** are for arranging Watch. Move changes files on disk. A show belongs to one group,
  including later episodes. An episode may also appear as a single video in a group of its own.
  Only ungrouped shows and single videos count under **Not in a group**.
- **Sort videos** takes those cards newest first. Press a group or its number, N for a new group,
  A to archive, W to mark watched, S or right arrow to skip and U to undo. Putting the rest of
  a channel in that group takes a separate press.
- **Archive** keeps a video or show out of the way, including future episodes of an archived
  show. Subscriptions still fetch new episodes. Archiving frees no slots for older downloads.
  Limits ignore archived videos when deciding what to delete. Bringing them back protects
  videos now over the limit even after the viewing grace period ends. When deleting a show,
  archived episodes stay unless you tick them. Search labels
  archived results, and they still play. On a show, reveal archived episodes with a button.
- Select several cards or use one card’s menu to group, archive, bring back or mark watched.
  Undo restores the earlier marks and playback position.
- A show's page: artwork, description, seasons, episodes with watched marks, and one Play button that
  picks the next unwatched episode.
- Audio is listed and played too.
- Only what is on disk appears. The queue and history stay where they are.

## 4. Play

A page of its own, `/watch/<id>`, so it can be linked and reloaded.

- Resume where you left off, on any device. Watched at 90 %, or by hand. Autoplay the next episode,
  with a visible way to stop it.
- Speed, captions, chapters on the bar, picture in picture, full screen, the usual keys
  (space, arrows, J K L, F, M, C, `<` `>`), and lock-screen controls through Media Session.
- **Every filed video must play on every current browser.** The file is mkv, usually VP9 or AV1 with
  Opus. In order: the file itself, if this browser can play it; the same streams repackaged without
  re-encoding; H.264 and AAC at up to 1080p. The browser's own answers decide, not its name. If
  playback fails, step down to the next one by itself.
- Seeking anywhere works at once in all three, without converting what lies before.
- Converting is limited: one H.264 conversion at a time, at most half the cores, below downloads in
  priority, stopped soon after the viewer leaves. A second viewer who needs one is told why to wait.
  Temporary pieces live in `/config/cache`, capped and cleared at start.
- Stored files are hostile input here too. ffmpeg opens only the file it is given, from inside the
  library, with no network protocols and the format whitelist of `internal/ytdlp/args.go`. Media is
  served to signed-in people only, with the content policy unchanged apart from what playing needs.
- Watched state is dlish's own. Sharing it with Jellyfin is a later question.

## 5. Search

One box, on Watch, reached with `/`. It finds words in titles, channels, descriptions, chapter names
and **subtitles**, ranks titles first, and forgives accents and word endings. A chapter or subtitle
match shows the line and opens the video at that moment. The index is SQLite FTS5, filled from what
is already on disk, so videos filed before this version are found too.

## Not now

Accounts for other people, casting to a TV, transcoding with a graphics card, comments, and
editing metadata. Jellyfin stays the way to watch on a television.
