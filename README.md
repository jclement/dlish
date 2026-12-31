# dlish

*Say "delish".* Paste a video link; dlish downloads it with
[yt-dlp](https://github.com/yt-dlp/yt-dlp), files it where your rules say, and leaves an archive
that Jellyfin reads without a plugin.

> **Status: early development.** Videos, playlists and channels work from paste to filed, once or as a
> subscription. Until version 0.1.0, an update may ask you to start with a fresh database.

- **Paste and go.** See what a link is and exactly where it will be filed before it downloads.
- **Record a live stream.** Paste its link and choose Record it or Schedule recording. dlish
  records one stream alongside normal downloads, from the beginning where yt-dlp offers
  native DASH picture and sound. A second stream waits its turn and may miss the beginning.
  The usual limit is 12 hours from the stream’s start. If the slot only opens after that,
  dlish tries for up to 12 hours from then. It stops sooner when free
  space falls below 5 GB or the space needed to join the tracks. Choose Stop and keep to
  finish sooner. While catching up, the queue estimates how much has both picture and
  sound. After an interruption dlish resumes automatically. You can keep a waiting or failed
  recording, or confirm how much to discard. The saved video ends with the shorter track.
  dlish warns if pieces are missing or a time or space limit cuts the recording short.
  Subscriptions still wait for the replay.
- **Whole shows.** Paste a channel or playlist and take all of it, the newest few, everything since a
  date, or the ones you tick. Subscribe, and dlish checks it for new videos. A subscription can skip
  Shorts, replays, members-only videos, words in the title or lengths, and keep only the newest.
- **Deletes only what it wrote.** Delete one video, a selection, or a whole show with its files. You see every
  title first, and a file you put in or changed yourself stays, always.
- **Libraries and rules.** "If the channel is X or Y, file it in Kids." First match wins, and dlish
  always shows which rule matched and why.
- **Organize Watch.** Sort videos and whole shows into groups without changing any files.
  Filter by watched or unwatched. Archive hides things from Watch and protects them from
  automatic deletion. When deleting a show, archived videos stay unless you tick them.
  Search still finds them, and you can play them or bring them back.
- **Move videos.** Open a library or show, or select videos in Watch and choose Move.
  Review the old and new paths before applying current names, current rules or a different library.
  The preview lists sidecars and show artwork too. Between libraries, leave room for a copy of
  the largest video and its sidecars. dlish compares the copies before removing originals and
  keeps earlier NFOs and show artwork with no new home in `.dlish`. Stop finishes videos in
  progress. **Stop trying all paused moves** undoes unfinished moves when possible. If either
  disk is away during a copy between libraries, dlish leaves all files alone, including partial
  copies. The report names the video on record and any other paths to check. A local rename
  may need to wait for its disk. dlish keeps your position.
  Other players may forget it.
- **An archive that outlives the app.** Video, metadata, artwork and subtitles as ordinary files.
- **Watch it here.** Shows and videos with pictures, a player that goes on where you stopped, on any
  device, with captions, chapters and the next episode. Every current browser can play every video.
- **Find what was said.** Search titles, channels, descriptions, chapters and subtitles, and open the video
  at that moment. "Get subtitles" fetches them for videos you already have, one or all, without
  downloading those again.
- **Jellyfin friendly.** Names, folders and NFO files it reads without a plugin.
- **Keeps yt-dlp current,** with signature checks, a test run and rollback.
- **Careful with what it downloads.** yt-dlp cannot reach your home network unless you allow it.

One container, one Go binary, SQLite, amd64 and arm64.

## Run it

```sh
mkdir dlish && cd dlish && mkdir config media
curl -fsSLO https://raw.githubusercontent.com/jclement/dlish/main/compose.yaml
docker compose up -d
```

Open `http://<server>:8425` and create your account straight away: until you do, anyone who can reach
the page can. The two folders must be writable by the user in `compose.yaml`.

Make this first account by the server's address, `localhost`, or a local name such as `nas` or
`nas.local`, even if you give dlish a public name. Under a public name dlish refuses to make it, which
keeps web pages from claiming your new install. Afterwards every name works.

If you enable IPv6 for Docker, block the container from your home's IPv6 network in your firewall:
devices there usually have public addresses, which dlish cannot tell from the internet.

Locked out? `docker compose exec dlish dlish reset-password`

### Send a link to dlish

In **Settings → Send to dlish**, drag the bookmark to your bookmarks bar or follow the iPhone
Shortcut steps. On Android, open dlish over HTTPS in Chrome and install the app. Then choose
**Share → dlish** on a video page. If a site blocks the bookmark, paste the link into dlish.

Sign in if asked. Check the link and choose **Look it up** to see the preview. You still choose
whether to download or subscribe.

### Import or rebuild a library

In Everything, choose **Import from disk**. Pick a library and optionally a folder inside it.
Review the videos found by `.info.json`, dlish NFO or a final `[id]` with a site you enter.
Tick entries from `archive.txt` to have subscriptions skip them. dlish leaves imported files alone.
Delete them yourself when you no longer want them. After a stop, scan again.
Keep a config backup for subscriptions, watch history and settings.

### Notifications

In **Settings → Notifications**, enter one webhook address, choose JSON, ntfy, Discord
or Slack, save it and press **Test**. Problems are on by default. Turn on **New videos**
to hear about completed downloads too. Imports and old videos stay quiet.

Use a receiver you trust. Messages can include titles, library names and the address
you used to open dlish. The webhook address stays in the private database and its
backups. Older backups retain a removed address. Keep both private. See [delivery and retry details](docs/api.md#outgoing-webhook).

### Going back after an update

Before updating the schema of an existing database, dlish logs the path of a checked backup in the config folder
and keeps the latest three. In `dlish.db.v7-2026-12-28T120000.000000000Z-….bak`, `v7` is the
schema used by the release you were running before that update. The date and time are in UTC.

Stop dlish first. Move `dlish.db`, `dlish.db-wal` and `dlish.db-shm` (if present) aside together.
Copy the backup from just before the update to `dlish.db`, keeping its owner and permissions, then
start the previous release. Later database changes will be lost. Media files stay as they are.

### Jellyfin

Give Jellyfin the same `media` folder, read-only is fine, and add each dlish library with these types:

| dlish library | Jellyfin content type |
|---|---|
| Shows | Shows |
| Videos | Home Videos and Photos |
| Music | Music |

For Shows, turn off every online metadata and image downloader. Otherwise a channel that shares its
name with a television series may get that series' artwork.

### Settings

| Variable | Default | Meaning |
|---|---|---|
| `DLISH_ADDR` | `:8425` | Listen address |
| `DLISH_CONFIG_DIR` | `/config` | Database, yt-dlp versions, cookies, and up to 1 GB of temporary video. Keep it on a local disk |
| `DLISH_MEDIA_DIR` | `/media` | Parent of the default libraries |

Everything else is set in the interface.

## Work on it

Needs [mise](https://mise.jdx.dev), ffmpeg and yt-dlp.

```sh
mise run setup
mise run dev        # the server on http://127.0.0.1:8425
mise run dev:mock   # only the interface, with invented data, on http://127.0.0.1:8426
mise run check      # what must pass before a change is done
```

[DESIGN.md](DESIGN.md) explains the code and [docs/design](docs/design/README.md) the product.

## The small print

Download only what you have the right to download.

## License

[MIT](LICENSE)
