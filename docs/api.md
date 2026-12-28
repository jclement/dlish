# HTTP API

Types are in [`internal/api/types.go`](../internal/api/types.go). Everything is under `/api/v1`.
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
| `POST /shows` | `AddShowRequest` → `AddedShow` | Downloads videos of a listing, and may subscribe to it |
| `GET /subscriptions` | → `[Subscription]` | By title, each with its 2 latest videos |
| `GET`, `PUT /subscriptions/{id}` | `SubscriptionChange` → `Subscription` | With its 20 latest videos. `PUT` replaces every setting, and videos beyond `keep_last` or `keep_days` are deleted soon after |
| `POST /subscriptions/{id}/keep-preview` | `KeepRequest` → `KeepPreview` | What a limit would delete. Changes nothing. Ask before a `PUT` that sets one |
| `DELETE /subscriptions/{id}` | | Unsubscribes. Videos and downloads stay |
| `POST /subscriptions/{id}/check` | → `Subscription` | `CONFLICT` while it is paused, its site wants calm or its library has a problem |
| `GET /home` | → `Home` | Of a long queue only the start; `queued_count` counts all. `holds` says what keeps downloads from starting: a library whose disk is away, or a site that wants someone signed in |
| `GET /items?q=&state=&library=&page=` | → `[Item]` with `meta`: `Meta` | Search. `page` counts from 1; `state` may be a comma-separated list |
| `POST /items` | `AddRequest` → `Item` | One that waits with a show moves to the front and stays in its library. `CONFLICT` if it is among the pasted ones already, if dlish still has the file, or if it was removed and `again` is false |
| `GET /items/{id}` | → `Item` | |
| `DELETE /items/{id}` | → `DeletedItem` | Deletes the files that dlish wrote and leaves a tombstone. `CONFLICT`, with nothing deleted, if there is no file, it is being downloaded again, or its library is away |
| `POST /jobs/{id}/retry`, `POST /jobs/{id}/cancel` | → `Item` | |
| `POST /sites/{site}/retry` | | Tries again what stopped because the site wants someone signed in, and lets the shows go on that wait for it |
| `POST /queue/pause`, `POST /queue/resume` | → `Status` | Running downloads stop and resume |
| `GET /thumbnails/{id}` | image | Lookup or item; fetched through the egress proxy |
| `GET`, `POST /libraries`; `PUT`, `DELETE /libraries/{id}` | `Library` | |
| `POST /libraries/{id}/default` | → `[Library]` | |
| `GET`, `POST /rules`; `PUT`, `DELETE /rules/{id}` | `Rule` | In order |
| `PUT /rules/order` | `RuleOrder` → `[Rule]` | `CONFLICT` if the list changed |
| `GET`, `POST /profiles`; `PUT`, `DELETE /profiles/{id}` | `Profile` | |
| `GET`, `PUT /settings` | `Settings` | |
| `GET /cookies`; `PUT`, `DELETE /cookies/{site}` | cookie file text → `Cookies` | Sent as `text/plain`. Content is never returned. Jobs and shows that wait for sign-in on that site go on |
| `POST /ytdlp/update`, `POST /ytdlp/rollback` | → `Status` | |

Re-filing files belongs to a later step and has no route yet.
