# Library, filing and Jellyfin

Evidence tags: **[T]** tested by scanning invented files with a throwaway Jellyfin 12.4.0 server
(current release, macOS build, 2026-12-26); **[S]** read in the
[v12.4 source](https://github.com/jellyfin/jellyfin/tree/v12.4); **[D]** documentation;
**[U]** unverified.

## 1. How each kind maps

| Kind | Jellyfin library type | Why |
|---|---|---|
| Subscribed channel | **Shows**: channel = series, year = season | Next Up, per-channel artwork, sorting by date |
| Subscribed playlist | **Shows**: playlist = series | Same machinery. A video already archived is not downloaded twice |
| Live recording | **Shows**, in its channel, dated by stream start | It is another episode |
| One-off video | **Home Videos**, a folder per uploader | Jellyfin has no built-in online provider for this type [S]. In Movies, our "Alone" was given a real film's identity and artwork [T] |
| Music video | **Music Videos** | Artist and album are read from the NFO [T] |
| Audio only | **Music** | Jellyfin reads the embedded tags [T] |

A one-off from a channel you already subscribe to joins that channel's show.

```text
/media/shows/Copper Kettle [UCxxxx]/
  tvshow.nfo  poster.jpg  fanart.jpg
  Season 2026/
    Copper Kettle - S2026E122601 - Descaling [dQx3].mkv
    Copper Kettle - S2026E122601 - Descaling [dQx3].nfo     (also .jpg, .en.srt, .info.json)
/media/videos/Tin Whistle/2026-12-26 - Reel in D [k2Lm].mkv
/media/music-videos/The Band/Song Title [p9Rt].mkv
/media/music/Artist/Album/01 - Track [u7Yh].m4a
```

These details prevent real failures:

- **The `[id]` ends every filename.** Without it, a title ending in `-trailer` disappeared: Jellyfin
  treats it as an extra [T]. It also prevents name collisions.
- **The channel ID is in the show folder.** Without it, a channel called "26" got "Season 20", and
  one called "Metadata" was ignored entirely [T].
- **Music video filenames never start with the artist.** `Band/Band - Song` and
  `Band/Band - Song 2` merged into one item [T].

### Episode numbers: `S{year}E{MMDD}{NN}`

`NN` is assigned once, when the video is first queued, and never changes. A backfilled video takes
the next free `NN` for its day, so nothing is renumbered. A batch is numbered by timestamp, then
playlist order. After 99 in one day, numbering continues from `E124001`, which no real date can
reach [T: parses]. Dates are UTC, as in yt-dlp's
[`upload_date`](https://github.com/yt-dlp/yt-dlp#output-template); with no date, use the download
date. A date-only filename is not enough: Jellyfin's by-date parser clears episode numbers [S].

## 2. Sidecars

| File | v1 | Notes |
|---|---|---|
| `tvshow.nfo`, `<name>.nfo` | yes | `season.nfo` is unnecessary |
| `<name>.jpg` | yes | Primary image for episodes and videos [S]; also [Plex's naming](https://support.plex.tv/articles/using-nfo-metadata-files-with-plex/) [D]. Convert WebP to JPEG |
| `poster.jpg`, `fanart.jpg` | yes | Channel avatar and banner |
| `<name>.<lang>.srt` | yes | |
| `<name>.info.json` | yes | Jellyfin ignores it. This is dlish's rebuild source |
| Chapters | yes | Embedded in the MKV; names are read [T] |
| Embedded tags | audio only | Video metadata comes from the NFO |

```xml
<!-- tvshow.nfo -->
<tvshow>
  <title>Copper Kettle</title><plot>…</plot><studio>YouTube</studio>
  <uniqueid type="Custom">youtube-UCxxxx</uniqueid>
</tvshow>
<!-- episode -->
<episodedetails>
  <title>Descaling</title><showtitle>Copper Kettle</showtitle>
  <season>2026</season><episode>122601</episode>
  <aired>2026-12-26</aired><plot>…</plot><tag>…</tag>
  <uniqueid type="youtube" default="true">dQx3</uniqueid>
</episodedetails>
<!-- one-off -->
<movie>
  <title>Reel in D</title><plot>…</plot><premiered>2026-12-26</premiered><studio>Tin Whistle</studio>
  <uniqueid type="youtube" default="true">k2Lm</uniqueid>
</movie>
<!-- music video -->
<musicvideo><title>Song Title</title><artist>The Band</artist><album>LP</album><premiered>2026-12-26</premiered></musicvideo>
```

Jellyfin also reads `genre`, `runtime`, `actor`, `director`, `mpaa`, `sorttitle` and `dateadded`,
among others. Dates must be `yyyy-MM-dd` [S].

### Never write `<lockdata>`

Locking looks like the way to stop mis-matching, and it does stop it. But **every episode added
later to a locked show inherits the lock and never reads its own NFO.** It has no number and shows
its filename as the title, and a full scan does not repair it [T]. Editing a locked item's NFO has
no effect either [T].

Instead, turn off the online metadata and image fetchers in that Jellyfin library. With them off,
two shows both called "The Office" stayed unmatched, and new and backfilled episodes read correctly
[T]. With them on, the same name picked up the sitcom's IDs and artwork [T].

## 3. Libraries and rules

**Library:** name, folder, layout (`show`, `video`, `music video`, `music`, `plain`), quality
profile, naming template (hidden under Advanced), and optionally "Jellyfin sees this folder as".
The layout sets the template and sidecars, so most people choose only a name, folder and layout.

**Rule:** conditions → Library. Conditions are kind (video, live, audio only), source (one-off,
channel, playlist), site, channel, playlist, URL contains, and duration over or under. Different
conditions must all match; several values in one condition mean "any of". No regex, NOT or nesting
in v1: rule order covers exceptions.

**Precedence:** choice in the add dialog → the subscription's own Library → first matching rule →
the default Library. The default cannot be deleted, so everything has a home. The match and its
reason are stored with each download.

**New install:** Libraries Shows, Videos (default) and Music. Rules: `audio only → Music`;
`channel or playlist → Shows`. Everything else goes to Videos.

| Goal | Rule, in order | Result |
|---|---|---|
| Music goes here | `site is music.youtube.com → Music` | Tagged audio under Artist/Album |
| Kids' channels there | `channel is A, B or C → Kids`, placed first | A separate folder, so Jellyfin can limit access per library |
| Everything else there | none | Default: Videos |
| Long streams on the big disk | `live, over 2 h → Streams` | Above the channel rule, so it wins |
| One playlist is a course | `playlist is X → Courses` | Its own show, dated numbering |

**Managed in the UI and stored in SQLite. Not YAML.** Two editable sources would need conflict
handling, and rules need live preview. dlish writes a read-only `/config/libraries.yaml` on each
change, for backup and for rebuilding.

## 4. Naming

**Our own tokens, not yt-dlp's.** yt-dlp downloads to a fixed name in a job folder and dlish does
the filing, so titles never reach yt-dlp's paths and preview and re-filing use the same code.
Tokens: `{channel} {channel_id} {playlist} {playlist_id} {title} {id} {site} {date} {year}
{episode} {artist} {album} {track}`. A template must contain `{id}`; a `show` one also needs
`S{year}E{episode}`.

- **Clean:** normalise to NFC; `/ \ :` become `-`; drop `? " * < > |` and control characters; trim
  trailing dots and spaces; avoid Windows device names. Keep other Unicode. This is SMB-safe.
- **Length:** cap the base name at 200 **bytes**, shortening only the title, at a character
  boundary. Filesystems usually limit names to 255 bytes, and sidecar suffixes need room. yt-dlp's
  `--trim-filenames` counts characters
  ([source](https://github.com/yt-dlp/yt-dlp/blob/master/yt_dlp/YoutubeDL.py)), so it can overflow
  in Japanese or emoji.
- **Collisions:** compare case-insensitively and never overwrite. Same site and ID means the same
  video; otherwise add the site to the name.
- **Template changes** affect new files only. "Re-file existing" previews old → new paths, then
  runs as a journalled, resumable job. **v1**, because people get templates wrong first time.
- Folder names freeze at creation. A renamed channel changes its title in the NFO, not its folder.

**Re-filing can lose watched state.** Renaming an episode inside its show kept it (one trial).
Renaming a show folder lost it in three of four trials, even with the `Custom` ID. Home Videos lost
it [T]. The preview must warn about this.

## 5. Jellyfin API

- **Auth:** `Authorization: MediaBrowser Token="<key>"`. `X-Emby-Token`, common in older guides,
  returns 401 by default in 12.4 [T]. API keys have administrator rights, so store it as a secret.
- **Refresh (v1):** `POST /Library/Media/Updated` with the new paths. Jellyfin groups changes for
  60 seconds by default, then scans the nearest known folder [S]. dlish batches too. Offer
  `POST /Library/Refresh` only as a manual button.
- **Path mapping (v1):** one optional prefix per Library. A wrong path still returns 204 [T], so
  dlish must compare it with the folders from `GET /Library/VirtualFolders` and show an error.
- **Set up the library (v1):** one button creates the Jellyfin library with fetchers off [T]. For an
  existing library, warn if fetchers are on and never change it silently.
- **Collections from playlists: later.** The call works with an API key [T], but shows already cover
  playlists.
- **Watched-state retention: later.** It deletes files using another system's data. It needs a
  chosen user, a grace period and a dry run.

**Plex:** 1.43.1 and later has an official
[NFO agent](https://support.plex.tv/articles/using-nfo-metadata-files-with-plex/) for films and
shows, so our shows should work [D, U]. It expects each film in its own folder, so one-offs need a
different template. Six-digit episode numbers in Plex are [U].
**Kodi:** uses the same NFO family; artwork may need a `-thumb` suffix [U: its wiki refused
automated access].

## 6. Moving files safely

1. Download, merge and write sidecars in `<library>/.dlish/<job>/`. Jellyfin ignores dot-folders
   [T], and the same filesystem makes the final rename atomic.
2. Move sidecars first and **the video last**, so a scan never finds a video without its NFO.
3. Record each step in the database before doing it; on start, finish or undo incomplete jobs.
4. An optional fast temp disk (**later**) copies into `.dlish/`, syncs, then renames.

- **Permissions:** `PUID`, `PGID`, `UMASK`. Never recursively chown `/media`. At start, test create,
  rename and delete in each Library and report the exact failure.
- **NFS/SMB:** rename within a share. Do not rely on file-change events across the network; that is
  why the API refresh matters. Keep SQLite on local disk. Not tested on real shares [U].
- **Missing files:** mark missing; never re-download automatically. Each Library root holds a
  `.dlish-library` marker. If it is absent, treat the disk as unmounted: pause and change nothing.
- **Moved files:** a scan matches them by site and ID, then updates the path.
- **Import a yt-dlp archive (v1):** read `.info.json`, else `[id]` in the filename, and adopt files
  where they are. Entries found only in `archive.txt` become "already seen". Re-filing is separate.
- **Rebuild (v1):** `.info.json` gives site, ID and metadata; the path and NFO give Library and
  episode number; `libraries.yaml` gives rules. Subscriptions, history and secrets are not in the
  sidecars, so back up `/config`. Subscriptions should be added to the YAML export, without cookies.

## 7. Decisions for Jeff

1. **One-offs in Home Videos, not Movies?** Recommend yes. It avoids false matches but gives a
   folder view rather than a poster wall.
2. **Rules only in the UI, with a read-only YAML export?** Recommend yes. The cost is no
   configuration-as-code.
3. **May dlish hold a Jellyfin administrator key?** Recommend yes, optional. Without it, files still
   work, but library setup and refresh are manual.
4. **Freeze show folder names when a channel renames itself?** Recommend yes, to protect watched
   state.
