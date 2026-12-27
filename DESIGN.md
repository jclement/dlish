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
| `internal/store` | SQLite and migrations. All SQL lives here | `model` |
| `internal/queue` | Schedule and run jobs, retries, per-site limits, crash recovery | all above |
| `internal/api` | HTTP, sign-in, server-sent events, embedded web UI | `queue`, `store`, `routing`, `filing`, `ytdlp` |
| `web` | React interface | the HTTP API |

`ytdlp`, `egress`, `routing` and `filing` know nothing of the database or HTTP.

## Rules that hold everywhere

1. **yt-dlp is untrusted.** Arguments are an array, never a shell string. Only `http` and `https`
   URLs parsed by Go, always after `--`. It runs with `--ignore-config`, `--no-plugin-dirs`, a
   minimal environment and the egress proxy. The proxy's address carries a credential, so it goes in
   through standard input, never the arguments, which every local user can read.
2. **yt-dlp never chooses a path.** It writes `media.%(ext)s` in a job folder. `filing` names the
   result and writes only through `os.Root`.
3. **Staging is `<library>/.dlish/<job>-<video hash>/`,** so the final rename stays on one filesystem.
   Sidecars move first and the video last.
4. **Never overwrite, never delete without being asked.** A library whose `.dlish-library` marker is
   absent is treated as unmounted: change nothing.
5. **Routing explains itself.** Evaluation returns a verdict for every rule, not only the winner.
6. **Secrets** (cookies, API keys) never appear in logs, API responses, exports or `info.json`.
7. Times are UTC in storage and code; the interface converts them.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `DLISH_ADDR` | `:8425` | Listen address |
| `DLISH_CONFIG_DIR` | `/config` | Database, yt-dlp versions, cookies, exports |
| `DLISH_MEDIA_DIR` | `/media` | Parent of the default libraries |

Everything else is set in the interface.
