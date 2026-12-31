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
| `GET /events` | server-sent `Event`s | Sends `resync` on connect, and after a change too large to describe |
| `POST /lookup` | `LookupRequest` → `Lookup` | Failure is `LOOKUP_FAILED` with a class |
| `POST /lookup/{id}/preview` | `PreviewRequest` → `Lookup` | No second probe. With `pick`, `picked` says what that choice of a listing's videos comes to, without those that `skip` leaves out |
| `GET /lookup/{id}/entries?page=` | → `[ListingEntry]` with `meta`: `Meta` | A long listing, 100 at a time |
| `POST /shows` | `AddShowRequest` → `AddedShow` | Downloads videos of a listing, and may subscribe to it. Those deleted or skipped before are left out unless `pick.again` |
| `GET /subscriptions` | → `[Subscription]` | By title, each with its 2 latest videos |
| `GET`, `PUT /subscriptions/{id}` | `SubscriptionChange` → `Subscription` | With its 20 latest videos. `watch` is what `GET /shows` needs to show its episodes. `left_out` counts the videos its settings leave out. `PUT` changes only what it names. Videos beyond the limits in `keep` are deleted soon after, unwatched ones only with `delete_unwatched`. If new limits, or `paused: false`, would delete one that is not in `agreed`, the answer is `CONFLICT` with a fresh preview in `error.keep`, and nothing changes. `unclear_count` videos stay because nothing tells whether they are among the newest; `GET /subscriptions` leaves it out |
| `POST /subscriptions/{id}/keep-preview` | `KeepRequest` → `KeepPreview` | What a limit would delete, the newest first. Changes nothing. The `item_id`s of its `videos` are what `agreed` wants after a yes |
| `DELETE /subscriptions/{id}` | | Unsubscribes. Videos and downloads stay |
| `POST /move-preview` | `MoveScope` → `MovePlan` | Give either `library_id` or a `selection` with the same fields as `DeleteScope`. Uses current names in place unless given a destination library in `target` or `rules: true`. Returns old and new paths, each video’s file changes in `files`, whether originals go in `removes`, refusals, an unchanged count and a token |
| `POST /moves` | `MoveRequest` → `Status` | Send the same `scope` and the preview's `token`. A different plan gives `CONFLICT` and a fresh `error.move`. Progress and the final report appear in `Status.moving` |
| `POST /moves/stop` | → `Status` | Finish videos in progress and skip those still waiting |
| `POST /moves/retry` | → `Status` | Retry paused moves now. `Status.moving.deferred` counts paused videos and `problems` explains why they paused |
| `POST /moves/give-up` | → `Status` | Stop trying all paused moves. Undo unfinished publication when possible. Between libraries, leave all files alone if either disk is away. A local undo waits for its disk. After the switch, keep the new video and leave remaining originals untouched. The report names the video on record and other possible files |
| `DELETE /moves` | → `Status` | Dismiss completed results. Paused moves stay on record |
| `POST /imports` | `ImportScan` → `ImportStatus` | Start a read-only scan. The folder is relative to the library. Empty means the whole library |
| `GET /imports/{id}` | → `ImportStatus` | Poll for scanning, ready, saving or done. Check each entry for problems. Previews and reports expire after an hour |
| `POST /imports/{id}` | `ImportChoice` | Accept selected zero-based row numbers once. Imported files always stay under your control |
| `DELETE /imports/{id}` | | Stop and discard this scan. Completed entries stay |
| `POST /delete-preview` | `DeleteScope` → `DeletePlan` | What deleting videos, subscriptions and shows on disk would do: which videos go, which need a choice, and which stay and why. Videos marked `archived` in `choose` stay unless ticked. `has_files` says whether files of a video go. Looks at every file and changes nothing. `CONFLICT` if a library is away or nothing is left to delete |
| `POST /deletions` | `DeleteRequest` → `Status` | Does it, for the videos in `agreed`. `agreed` names each video by `item_id`, `key` and `has_files` as the plan had them. Subscriptions end and downloads stop at once; the files go afterwards, and `Status.deleting` says how far that is. If it would not do exactly what `agreed` says, the answer is `CONFLICT` with a fresh plan in `error.delete`, and nothing changes |
| `POST /deletions/stop` | → `Status` | Keeps every video that is still to be deleted. `Status.deleting` then says how many went, how many stayed (`stopped`, or `listed` if another subscription has come to want them) and which subscriptions ended all the same |
| `DELETE /deletions` | → `Status` | Drops the report on what did not go. Deleting goes on |
| `POST /subscriptions/{id}/check` | → `Subscription` | `CONFLICT` while it is paused, its site wants calm or its library has a problem |
| `GET /home` | → `Home` | Of a long queue only the start; `queued_count` counts all. `holds` says what keeps downloads from starting: a library whose disk is away, or a site that wants someone signed in |
| `GET /items?q=&state=&library=&page=` | → `[Item]` with `meta`: `Meta` | Search. `page` counts from 1; `state` may be a comma-separated list |
| `POST /items` | `AddRequest` → `Item` | Set `record: true` for a live or scheduled recording. One that waits with a show moves to the front and stays in its library. `CONFLICT` if it is among the pasted ones already, if dlish still has the file, or if it was removed and `again` is false |
| `GET /items/{id}` | → `Item` | |
| `GET /items/{id}/delete-preview` | → `DeletePreview` | Which files would go, which would stay, and which are not there. Changes nothing |
| `POST /items/{id}/missing` | → `Item` | Takes a video whose files are all gone off the list of what is on disk. `CONFLICT` if one of them is there |
| `POST /items/{id}/subtitles` | `SubtitlesRequest` → `Item` | Queues a search for the subtitles of a video on disk, also if an earlier one found none. The item stays `have`, and its `job` has the `kind` `subtitles`. `CONFLICT` if it is not on disk |
| `POST /subscriptions/{id}/subtitles`, `POST /libraries/{id}/subtitles` | `SubtitlesRequest` → `AskedSubtitles` | The same for every video there that has no subtitles and no unfinished job, and for languages that did not come before (`Item.lost_subtitles`). `known_count` were passed over, as their site had none in these languages before |
| `DELETE /items/{id}` | → `DeletedItem` | Deletes the files that dlish wrote and leaves a tombstone. `CONFLICT`, with nothing deleted, if none of its files would go, it is being downloaded again, or its library is away. A deleted item that still has `files` waits for them to be deleted |
| `POST /jobs/{id}/stop` | → `Item` | Stop and keep a running recording. Its job has `kind=recording` and reports bytes, estimated playable `elapsed_seconds` when known and stream age in `live_seconds`. A gap sets `media.partial` |
| `POST /jobs/{id}/retry`, `POST /jobs/{id}/cancel` | → `Item` | |
| `POST /sites/{site}/retry` | | Tries again what stopped because the site wants someone signed in, and lets the shows go on that wait for it |
| `POST /queue/pause`, `POST /queue/resume` | → `Status` | Running downloads stop and resume |
| `GET /thumbnails/{id}?width=` | image | Lookup or item; fetched through the egress proxy. `width` may be 320, 640 or 1280 |
| `GET /watch` | → `WatchFront` | What was begun, and what is new |
| `GET /groups?library=` | → `VideoGroups` | In display order, with separate counts for ungrouped and archive. A show counts once, its unwatched episodes individually |
| `POST /groups` | `{"name":"Later"}` → `VideoGroup` | Up to 60 characters, unique without case |
| `PUT /groups/{id}` | `{"name":"Later"}` → `VideoGroup` | Rename |
| `PUT /groups/order` | `{"ids":[2,1]}` → `VideoGroups` | Every group once |
| `DELETE /groups/{id}` | | Keeps the videos, shows, archive and watched marks |
| `PUT /watch/sort` | `SortRequest` → `SortRequest` | Send the answer back to undo |
| `GET /watch/cards?library=&group=&archived=true&watched=&sort=&page=` | → `[WatchCard]` with `meta`: `Meta` | Shows and single videos on disk. `sort` is `newest`, `title` or `longest` |
| `GET /watch/search?q=` | → `WatchFound` | Videos with all the words, and the lines that have them. The last word may be unfinished. `more`: other videos match as well |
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
| `GET /notifications` | → `Notifications` | Returns `saved`, `format`, `problems`, `videos` and any current delivery `failure`. Never returns the address |
| `PUT /notifications` | `NotificationChange` → `Notifications` | Set `address` or leave it empty to keep the current one. Send `format`, `problems`, `videos` and optionally `origin` for links |
| `DELETE /notifications` | → `Notifications` | Forget the address and pending deliveries and restore defaults |
| `POST /notifications/test` | → string | Send one test to the saved address. Returns a sentence with the HTTP status or a connection problem |
| `GET`, `PUT /settings` | `Settings` | |
| `GET /cookies`; `PUT`, `DELETE /cookies/{site}` | cookie file text → `Cookies` | Sent as `text/plain`. Content is never returned. Jobs and shows that wait for sign-in on that site go on |
| `POST /ytdlp/update`, `POST /ytdlp/rollback` | → `Status` | |

Re-filing files belongs to a later step and has no route yet.

## Organizing Watch

Omit `group` for all, use a group ID or `none` for ungrouped shows and single videos.
`archived=true` selects the archive. `watched=yes` selects finished videos and fully watched
shows. `watched=no` (also `unwatched=true`) selects the rest. With `group=none&channels=true`,
single videos include a `channel_key` when the site supplied a channel ID.

For example, send `{"scope":{"item_ids":[7,9],"shows":[{"library_id":1,"key":"example:channel:4"}]},"group_id":2,"archived":false}`
to `PUT /watch/sort`. Supply any combination of `group_id` (zero clears it), `archived` and
`watched`. A show mark follows future episodes except for watched, which covers present episodes.
The reply contains `restore` entries for the fields changed. Times and positions are milliseconds,
with zero for an absent mark. Up to 8 MiB is accepted here for a large undo. A missing group,
show or video fails the whole change with `NOT_FOUND`.

## Outgoing webhook

Choose **Settings → Notifications**. The receiver gets an HTTP POST. The default
format is `json`, with these five fields on every delivery.

```json
{
  "event": "problem",
  "title": "dlish needs attention",
  "message": "Download needs attention: Evening ferry",
  "link": "https://example.test",
  "time": "2026-12-28T18:30:00Z"
}
```

`event` is `problem`, `video` or `test`. The title and message are for people and may
change. A batch gives the count and names up to five entries. The link is the dlish origin supplied
when saving, or an empty string. Time is the first event in the batch in UTC (RFC 3339).

For `ntfy`, enter the topic URL. The body is plain text with a `Title` header and a
`Click` header when the link is known. For `discord` or `slack`, enter the incoming
webhook URL. The JSON uses `content` or `text` respectively.

Each name occupies one line. Control and formatting characters become spaces.
Slack receives escaped text and Discord receives escaped Markdown. The dlish link
is appended separately.

Members-only videos that a subscription merely notes stay quiet. Two consecutive
failed subscription checks trigger a problem. A check that needs action, such as
signing in, triggers a problem on the first failure.

The first message of each kind waits 30 seconds. After a successful delivery (HTTP 2xx),
the next message of that kind waits at least 15 minutes and includes the events
that accumulated. Problems resolved before sending drop out. These waits survive a
restart. A new address starts fresh. Tests send immediately and leave the waits alone.
Other statuses, including redirects, and connection failures get three more tries
after 1, 5 and 30 minutes. After four failures, dlish drops new video notices and
retries problems every hour until delivered or resolved. Settings shows a warning
until a delivery or Test succeeds or the settings are saved. Replacing the address
drops its backlog. Turning off an event drops pending deliveries of that kind.
A receiver may see a retry if it accepted a message but the acknowledgement was lost.
