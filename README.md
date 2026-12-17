# Mosavi-Moments-Service

Mosavi Moments is the social feed ("Moments") service of the Mosavi messaging app, written in Go. It stores and serves
posts, comments, likes and replies, the Moments square feed, per-user privacy settings and friend relations, and pushes
notifications about new posts and interactions to online users.

## Where it sits

Clients do not talk to this service directly. They reach it through the Mosavi gateway, which verifies the request
signature and passes the caller's public key in the `Pubkey` header. This service trusts that header: it reads the caller
identity from `Pubkey` (`ctx.GetHeader("pubkey")`) and does not verify the request signature itself. Write endpoints additionally verify that the
Nostr event (`event.pubkey`, `event.id`, `event.sig`) was signed by the caller, see `internal/model/req/event_auth.go`.

Because of that, the listen address must be reachable only by the gateway. Anyone who can connect to it directly can
act as any user: `DELETE /v1/moments/posts/:postId` and `DELETE /v1/moments/posts/interactions/:interactionId` have no
body and need nothing but the `Pubkey` header, so a direct caller can delete any user's posts and comments, and in
`debug` mode plaintext requests are accepted as well. The sample listens on `127.0.0.1:9001` (loopback only). To serve a
gateway on another host, listen on a private interface (e.g. `HttpAddress = "10.0.0.5:9001"`) and allow only the
gateway's address to that port with a firewall or security group; never expose the port to the internet.

Request bodies of the write endpoints are encrypted (NIP-44 key wrapping plus AES, `x-content-ek` header, see
`internal/util/encrypt`). When `Basic.Env` is `debug` and the `x-content-ek` header is empty, the body is read as plaintext.
The sample configuration uses `release`; use `debug` only for development.

Push notifications to clients are written to the gateway's Redis push streams, and online events from the Switchboard
(a separate service) are read from a Redis stream (see the `[Switchboard]` settings below).

## Requirements

- Go (see `go.mod` for the version)
- PostgreSQL
- Redis (two logical databases: `Redis.MomentsDB` and `Redis.SwitchboardDB`)
- For notification delivery: a Switchboard and a Mosavi-WsGateway-Service deployment that use the same Redis database as
  `Redis.SwitchboardDB`

## Configuration

The service reads `env.toml` (from the working directory or `../../`). `env.example.toml` is a template derived from the
structs in `internal/config/config.go`, with one comment per key:

```bash
cp env.example.toml env.toml   # then edit
```

Instead of a file, the whole TOML text can be passed in the `ENV_CONTENTS` environment variable, which takes precedence.

`env.toml` contains secrets and is ignored by git (`*.toml` in `.gitignore`).

`Basic.MosaviServiceNesc` (the service's private key, 64 hex characters) is required: start-up stops when it is missing,
not hex, zero or not below the secp256k1 curve order. It is used for the NIP-44 key exchange of every encrypted request,
response and push; errors and logs of that exchange never contain the key or a full client public key.

### Logging

Logs go to stderr: one JSON object per line when `Basic.Env = "release"`, the console format in `debug` / `test`.

| Key | Default | Meaning |
|-----|---------|---------|
| `Basic.LogLevel` | empty (= `info` in `release`, `debug` in `debug` / `test`) | `debug`, `info`, `warn` or `error`. The environment variable `LOG_LEVEL` overrides it; an unknown value logs a warning and keeps the default |

At `info` the service writes start-up / shutdown lines (one `server listening` line with the address, env, log level and
post-view mode), low-volume business events and summaries; per-request lines (the access line with the app `code` of the
answer, refused requests) are `debug`. A request that fails because of the server is logged once at `error`, with the app
code, the route, the masked public key, the trace id and the cause; `error` lines carry a stack trace. Recovered panics are
logged at `error` with their stack, and the process keeps running. Public keys are shortened to their first and last four
characters; addresses, host names of connection errors, credentials, URL query strings and the database user / name are
removed from error texts (a database connection error is reduced to the SQLSTATE or the failed network operation);
request bodies and message content are never logged.

### Revoking download links of deleted posts (`[Revoke]`, off by default)

With `[Revoke] Enabled = true` and `Endpoint` set, deleting a post revokes the author's own v1 download links in it
(`/api/v1/download/<pubkey>/<secret>/<hash>`, also as cover / thumbnail or wrapped in a `?url=` parameter) that no other
non-deleted post or comment of the author still uses. Publishing a post, comment or reply that uses such a file again
lifts the revocation. Files uploaded by other users (a different pubkey in the link) are never touched.

The service calls `POST <Endpoint>/api/v2/internal/revoke` on the download service with
`{"action":"revoke"|"unrevoke","items":[{"pubkey":"...","fileHash":"..."}]}` (at most 100 items per request, header
`X-Internal-Token` when `InternalToken` is set) and expects HTTP 200. The calls run in the background; a failure is only
logged and never affects the delete or publish. Leave the switch off unless the download service you run implements this
endpoint.

| Key | Default | Meaning |
|-----|---------|---------|
| `Revoke.Enabled` | `false` | Master switch |
| `Revoke.Endpoint` | empty | Internal base address of the download service, no path; empty = no calls |
| `Revoke.InternalToken` | empty | Value of the `X-Internal-Token` header |
| `Revoke.TimeoutMs` | `0` (= 3000) | Timeout of one call in milliseconds |

### View permission of posts (`[PostView]`, enforce by default)

`GET /v1/moments/posts/:postId` (post detail), `GET /v1/moments/posts/interactions/:postId` (likes / comments of a
post) and `POST /v1/moments/posts/interactions/:postId[/:replyId]` (like, comment, reply) apply the same rule as a user's
profile page:

- the author always sees the post;
- a visitor blocked by the author does not;
- a mutual friend sees it when it was published within the author's "friends may see the last N days" setting
  (`defaultFriendsViewScope`, 0 = no limit);
- anyone else sees it only when the author allows strangers to see the last ten posts and the post is one of them.

The interaction list then shows the same likes and comments as post detail: the post author sees all of them; anyone else
sees only likes and comments by themself or a mutual friend, and a reply only when the comment it answers is still there
and was written by themself or a mutual friend. Only the author and mutual friends of the author get any interactions.

`GET /v1/moments/square/feed` (friends feed) hides posts of a friend that are older than that friend's days setting; the
visitor's own posts are not affected.

| Key | Default | Meaning |
|-----|---------|---------|
| `PostView.Mode` | empty (= `enforce`) | `off`: no check. `shadow`: responses unchanged, the posts that would be refused or hidden are logged with the prefix `[post-view] shadow:`. `enforce`: a post the visitor may not see is answered like a missing post (code 8710, so its existence is not revealed), and the interaction list and the feed are filtered |

The environment variable `POST_VIEW_MODE` overrides `PostView.Mode`; an unknown value stops start-up. The sample sets
`enforce`; `shadow` is meant for switching an existing deployment, to measure how many requests would be refused before
enforcing.

### Per-post visibility (not supported)

`POST /v1/moments/posts` accepts the `visibility` field only when it restricts nothing: missing, `null`, `[]` (what the
apps send), `{}` or `{"scope":"public"}` without `includePubkeys` / `excludePubkeys`. Any other value (`friends`,
`private`, `include`, `exclude`, an unknown scope, a non-empty pubkey list, other fields) is refused with code 8780
before anything is stored or published, and every post is stored as public. Who may see a user's posts is controlled
only by the account-level privacy settings: friends see the last N days (`defaultFriendsViewScopeDays`), strangers
the last ten posts (`strangersCanViewLastTen`), and blocking.

### Friend / block report (`[Relations]`)

`POST /v1/moments/privacy/relations` stores the friend and block relations a client reports. One report may contain at
most `Relations.MaxItemsPerRequest` items, `friendRelations` and `blockRelations` together; a larger report is refused
as a whole with code 8755 before anything is stored. The Mosavi apps report the whole contact list (friends and blocked
contacts) in one request the first time Moments is opened, so keep the limit above the largest contact list you expect.

At most `Relations.MaxPerUser` relations are stored per user: one row per pubkey the user ever reported as a friend or
as blocked (the same pubkey in both lists is one row). Removing a relation (`method: delete`) keeps its row, because the
row records when it was removed so that an older report arriving late cannot bring it back; removed relations therefore
still count. An `upsert` report that would add rows beyond the limit is refused as a whole with code 8755 before anything
is stored; reports that only update stored relations are always accepted. A report is checked and written in one
transaction that holds a per-user lock (a PostgreSQL advisory lock), so concurrent reports of one user cannot together
pass the limit, and a report that fails stores nothing.

The mutual-friend list used by the feeds, post detail, the profile page, the interaction list and notifications is
computed in one SQL statement: it reads at most `Relations.MaxPerUser` friend relations of the user and, for each, looks
up the reverse relation with one index lookup in the target's shard. Its cost therefore grows with the number of the
user's friend relations, up to that limit, and it returns at most that many friends. A user who has more friend
relations than the limit (stored before the limit existed, or before it was lowered) has only the first
`Relations.MaxPerUser` of them, ordered by pubkey, considered.

| Key | Default | Meaning |
|-----|---------|---------|
| `Relations.MaxItemsPerRequest` | `0` (= 20000) | Maximum items in one report; 0 or negative = the default |
| `Relations.MaxPerUser` | `0` (= 20000) | Maximum relations stored per user, also the most friend relations the mutual-friend list reads; 0 or negative = the default |

### Client User-Agent

`POST /v1/moments/posts`, `GET /v1/moments/posts/:postId`, `GET /v1/moments/square/feed`, `GET /v1/moments/square/user`
and `GET /v1/moments/preview` answer code 8603 unless the `User-Agent` header has the apps' format: a numeric
`Version/<n>[.<n>...]` token and a `Language/<code>` token (e.g. `Version/2.0.0 Build/1 OS/ios Language/en`). Only the
format is checked; the version and language never change a response, and every client gets the same content.

## Database

No SQL has to be run by hand. The service creates its tables itself at start-up:

- `relations_[a-z0-9]` (36 shards by the first character of the pubkey) and `privacy_settings` are created with GORM
  auto-migration (`internal/infra/db.go`). A `feature_config` table created by earlier builds of this service is no
  longer read and can be dropped.
- `events_<period>`, `posts_<period>` and `post_interactions_<period>` are time-sharded tables. The current period and the
  next ones are created at start-up (`TableRouter.InitializeTables`, `internal/infra/table_router.go`), and a missing
  table is created on demand when a write needs it (`EnsureTableExists`). Sharding is controlled by `[TableSharding]`.

The database user needs the rights to create tables and indexes. If `Sql.Schema` is set, that schema must already exist.

## Build and run

```bash
go build ./...
go test ./...        # test/posts_test and test/relations_test need the PostgreSQL of the [Sql] settings and fail without it
go run main.go       # or: make run
```

`internal/repo` has PostgreSQL tests (including cursor paging of the interaction list, the friends feed and a user's
posts in both directions across shard tables) that are skipped unless `MOMENTS_TEST_PG_DSN` is set, e.g.
`MOMENTS_TEST_PG_DSN="host=127.0.0.1 port=5432 user=postgres dbname=postgres sslmode=disable"`; they create and drop
their own schemas `revoke_ref_test`, `post_view_scope_test`, `paging_test` and `relations_pg_test`; `internal/service`
has more (`relations_limit_test`, `relations_per_user_test`, `relations_per_user_conc_test`,
`relations_per_user_atomic_test`). Use a throwaway database.

Health check: `GET /health` (returns `ok`) and `GET /v1/moments/health` (checks the PostgreSQL and Redis connections).

`make help` lists the other targets (`lint`, `test`, `build`, ...). Linting uses `golangci-lint` (`make install-tools`).

## HTTP API

All routes below are served under the `/v1/moments` prefix. The caller identity is read from the `Pubkey` header (set by the gateway).

| Method | Route | Purpose |
|--------|-------|---------|
| GET | `/health` | Health check (PostgreSQL and Redis) |
| GET | `/privacy/settings` | Get the Moments privacy settings of a user |
| POST | `/privacy/settings` | Update the Moments privacy settings (key-value list) |
| POST | `/privacy/relations` | Report friend / block relations (upsert or delete) |
| GET | `/square/feed` | Moments square feed (cursor pagination) |
| GET | `/square/user` | Posts on the Moments profile page of a given user |
| GET | `/preview` | Preview images of a user's Moments |
| POST | `/posts` | Publish a post |
| GET | `/posts/:postId` | Post detail |
| DELETE | `/posts/:postId` | Delete a post |
| GET | `/posts/interactions/:postId` | Comments / likes of a post, paginated |
| POST | `/posts/interactions/:postId` | Like or comment on a post |
| POST | `/posts/interactions/:postId/:replyId` | Reply to a comment |
| DELETE | `/posts/interactions/:interactionId` | Delete an interaction (remove a like, delete a comment or reply) |

Outside the prefix, `GET /health` is also served at the root, and `GET /v1/moments/docs/openapi.yaml` serves
[docs/openapi.yaml](docs/openapi.yaml), the API definition.

## Layout

```
main.go                      entry point
cmd/server/                  HTTP server start-up and graceful shutdown
internal/config/             configuration structs and loading
internal/infra/              PostgreSQL and Redis clients and the table router (time sharding)
internal/controller/         HTTP handlers (request decoding, event author checks)
internal/service/            business logic, notification push, Switchboard client
internal/repo/               database access
internal/model/              request / response / GORM models and error codes
internal/util/               encryption, i18n, request helpers
docs/openapi.yaml            API definition
test/                        unit and integration tests
```

## Trademarks

"Mosavi" and the Mosavi logo are trademarks and are not licensed under the AGPL. If you distribute a
modified version or run it as a public service, use your own name and logo so that it cannot be confused with the
official Mosavi service.

## License

Copyright (C) 2026 Mosavi

Mosavi-Moments-Service is licensed under the [GNU Affero General Public License v3.0](LICENSE).
