# HTTP API

Types are in [`internal/api/types.go`](../internal/api/types.go). Everything is under `/api/v1`.
Success is `{"data": …}`; failure is `{"error": Error}` with codes `VALIDATION_ERROR`,
`UNAUTHORIZED`, `NOT_FOUND`, `CONFLICT`, `RATE_LIMITED`, `LOOKUP_FAILED` or `INTERNAL_ERROR`.

Sign-in is a session cookie: `HttpOnly`, `SameSite=Strict`, and `Secure` when the request arrived
by HTTPS. Requests that change something must be JSON and same-origin. Only the routes marked
*open* work without a session. API tokens come later.

| Route | Body → data | Notes |
|---|---|---|
| `GET /health` *open* | → `{status, version}` | |
| `GET /session` *open* | → `Session` | |
| `POST /setup` *open* | `Credentials` → `Session` | Only while there is no account |
| `POST /session` *open* | `Credentials` → `Session` | Rate limited |
| `DELETE /session` | | Sign out |
| `GET /status` | → `Status` | |
| `GET /events` | server-sent `Event`s | Sends `resync` on connect |
| `POST /lookup` | `LookupRequest` → `Lookup` | Failure is `LOOKUP_FAILED` with a class |
| `POST /lookup/{id}/preview` | `{library_id}` → `Lookup` | No second probe |
| `GET /home` | → `Home` | |
| `GET /items?q=&state=&library=&page=` | → `[Item]` with `meta` | Search |
| `POST /items` | `AddRequest` → `Item` | `CONFLICT` if dlish has it and `again` is false |
| `GET /items/{id}` | → `Item` | |
| `POST /jobs/{id}/retry`, `POST /jobs/{id}/cancel` | → `Item` | |
| `POST /queue/pause`, `POST /queue/resume` | → `Status` | Running downloads stop and resume |
| `GET /thumbnails/{id}` | image | Lookup or item; fetched through the egress proxy |
| `GET`, `POST /libraries`; `PUT`, `DELETE /libraries/{id}` | `Library` | |
| `POST /libraries/{id}/default` | → `[Library]` | |
| `GET`, `POST /rules`; `PUT`, `DELETE /rules/{id}` | `Rule` | In order |
| `PUT /rules/order` | `RuleOrder` → `[Rule]` | `CONFLICT` if the list changed |
| `GET`, `POST /profiles`; `PUT`, `DELETE /profiles/{id}` | `Profile` | |
| `GET`, `PUT /settings` | `Settings` | |
| `GET /cookies`; `PUT`, `DELETE /cookies/{site}` | cookie file text | Content is never returned |
| `POST /ytdlp/update`, `POST /ytdlp/rollback` | → `Status` | |

Deleting files, re-filing and subscriptions belong to later steps and have no routes yet.
