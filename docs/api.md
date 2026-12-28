# HTTP API

Types are in [`internal/api/types.go`](../internal/api/types.go), those for watching in
[`types_watch.go`](../internal/api/types_watch.go). Everything is under `/api/v1`.
Success is `{"data": …}`; failure is `{"error": Error}` with codes `VALIDATION_ERROR`,
`UNAUTHORIZED`, `FORBIDDEN`, `NOT_FOUND`, `CONFLICT`, `RATE_LIMITED`, `LOOKUP_FAILED` or `INTERNAL_ERROR`.

Sign-in is a session cookie: `HttpOnly`, `SameSite=Strict`, and `Secure` when the request arrived
by HTTPS. Requests that change something must be
same-origin and carry `Content-Type: application/json`, also when they have no body; only cookies are
`text/plain`. Only the routes marked
*open* work without a session. API tokens come later.

| Route | Body → data | Notes |
|---|---|---|
| `GET /health` *open* | → `Health` | |
| `GET /session` *open* | → `Session` | |
| `POST /setup` *open* | `Credentials` → `Session` | Only while there is no account. `FORBIDDEN` unless dlish was opened by an address or a local name |
| `POST /session` *open* | `Credentials` → `Session` | Rate limited; slow while many addresses fail |
| `DELETE /session` | | Sign out |
| `GET /status` | → `Status` | |
| `GET /events` | server-sent `Event`s | Sends `resync` on connect |
| `POST /lookup` | `LookupRequest` → `Lookup` | Failure is `LOOKUP_FAILED` with a class |
| `POST /lookup/{id}/preview` | `PreviewRequest` → `Lookup` | No second probe |
| `GET /home` | → `Home` | |
| `GET /items?q=&state=&library=&page=` | → `[Item]` with `meta`: `Meta` | Search. `page` counts from 1; `state` may be a comma-separated list |
| `POST /items` | `AddRequest` → `Item` | `CONFLICT` if it is queued, if dlish still has the file, or if it was removed and `again` is false |
| `GET /items/{id}` | → `Item` | |
| `POST /jobs/{id}/retry`, `POST /jobs/{id}/cancel` | → `Item` | |
| `POST /queue/pause`, `POST /queue/resume` | → `Status` | Running downloads stop and resume |
| `GET /thumbnails/{id}?width=` | image | Lookup or item; fetched through the egress proxy. `width` may be 320, 640 or 1280 |
| `GET /watch` | → `WatchFront` | What was begun, and what is new |
| `GET /watch/cards?library=&unwatched=true&sort=&page=` | → `[WatchCard]` with `meta`: `Meta` | Shows and single videos on disk. `sort` is `newest`, `title` or `longest` |
| `GET /watch/search?q=` | → `WatchFound` | Videos with all the words, and the lines that have them. The last word may be unfinished |
| `PUT /watch/watched` | `WatchedMark` | |
| `GET /shows?library=&key=` | → `WatchShow` | |
| `GET /shows/artwork?library=&key=&kind=&width=` | image | `kind` is `poster` or `fanart` |
| `GET /items/{id}/playback` | → `Playback` | Reads the file. `CONFLICT` if its disk is away or it is damaged |
| `PUT /items/{id}/progress` | `ProgressReport` → `ProgressSaved` | |
| `GET /items/{id}/file` | the video | Takes `Range` |
| `GET /items/{id}/remux/{piece}` | HLS playlist, header and pieces | The same streams as MP4 |
| `GET /items/{id}/convert/{viewer}/{piece}` | the same, as H.264 and AAC | `CONFLICT` while another viewer has a conversion. `viewer` is a name the page makes up: 8 to 64 letters, digits or `-` |
| `DELETE /items/{id}/convert/{viewer}` | | The viewer is done |
| `GET /items/{id}/captions/{name}` | WebVTT | One of `Playback.captions` |
| `GET`, `POST /libraries`; `PUT`, `DELETE /libraries/{id}` | `Library` | |
| `POST /libraries/{id}/default` | → `[Library]` | |
| `GET`, `POST /rules`; `PUT`, `DELETE /rules/{id}` | `Rule` | In order |
| `PUT /rules/order` | `RuleOrder` → `[Rule]` | `CONFLICT` if the list changed |
| `GET`, `POST /profiles`; `PUT`, `DELETE /profiles/{id}` | `Profile` | |
| `GET`, `PUT /settings` | `Settings` | |
| `GET /cookies`; `PUT`, `DELETE /cookies/{site}` | cookie file text → `Cookies` | Sent as `text/plain`. Content is never returned. Jobs that wait for sign-in on that site run again |
| `POST /ytdlp/update`, `POST /ytdlp/rollback` | → `Status` | |

Deleting files, re-filing and subscriptions belong to later steps and have no routes yet.
