# dlish

*Say "delish".* Paste a video link; dlish downloads it with
[yt-dlp](https://github.com/yt-dlp/yt-dlp), files it where your rules say, and leaves an archive
that Jellyfin reads without a plugin.

> **Status: early development.** There is nothing to install yet. The design is in
> [docs/design](docs/design/README.md).

## Commands

| Command | What it does |
|---|---|
| `dlish serve` | Runs the server on `DLISH_ADDR` (`:8425`), keeping its state in `DLISH_CONFIG_DIR` (`/config`) and your files in `DLISH_MEDIA_DIR` (`/media`) |
| `dlish reset-password` | Sets a new password if you are locked out, and signs everyone out |
| `dlish version` | Prints the version |

It needs `yt-dlp`, `ffmpeg` and `ffprobe` on the path, and a JavaScript runtime such as Deno for
YouTube. The first visitor creates the only account, so open it before you expose it.

## What it will do

- **Paste and go.** See what a link is and exactly where it will be filed before it downloads.
- **Libraries and rules.** "If the channel is X or Y, file it in Kids." First match wins, and dlish
  always shows which rule matched and why.
- **Subscriptions.** Follow channels and playlists, or download them once.
- **An archive that outlives the app.** Video, metadata, artwork and subtitles as ordinary files.
- **Jellyfin friendly.** Channels become shows, with years as seasons.
- **Keeps yt-dlp current,** with signature checks, a test run and rollback.

One container, one Go binary, SQLite, amd64 and arm64.

Download only what you have the right to download.

## License

[MIT](LICENSE)
