# Self-hosting

Run your own `trakt-mcp` instance: one Go binary, one SQLite file, exactly one process. For what the server does and how to use it, see the [README](../README.md).

## Quick start (local)

You need Go 1.26 or newer and a Trakt API application (see [Trakt application setup](#trakt-application-setup); for local use, add `http://localhost:8080/oauth/trakt/callback` as a redirect URI).

```sh
go install github.com/samber/trakt-mcp/cmd/trakt-mcp@latest

# Generate an encryption key for the Trakt tokens stored in the database.
export ENCRYPTION_KEYS="$(trakt-mcp genkey)"

trakt-mcp serve \
  --base-url http://localhost:8080 \
  --site-url http://localhost:4321 \
  --trakt-client-id "<your Trakt client id>"
```

The server listens on `127.0.0.1:8080`, stores its database in `./data/trakt-mcp.db`, and serves the MCP endpoint at `http://localhost:8080/mcp`. The server renders no web page: `GET /` redirects to `--site-url`. To check it is running, open `http://localhost:8080/.well-known/oauth-authorization-server`, which returns JSON.

Plain `http` is accepted only for `localhost` and `127.0.0.1`. Claude and ChatGPT connect from their own cloud, so they cannot reach a server on your laptop: to try them, expose the server through an HTTPS tunnel and use the tunnel URL as `--base-url`, or deploy it on a server with a public HTTPS address.

No prebuilt binary or Docker image is published today: build with `go install`, `go build ./cmd/trakt-mcp` or `make build` (`CGO_ENABLED=0` works).

The build sets the version that `trakt-mcp version` prints and that every request to Trakt sends in its `User-Agent` header (`trakt-mcp/<version>`):

- `make build` compiles every package, then writes `dist/trakt-mcp` stamped with the output of `git describe --tags --always --dirty`. Run `make build VERSION=v1.2.3` to stamp another value.
- Without make, stamp it yourself: `go build -ldflags "-X main.version=v1.2.3" ./cmd/trakt-mcp`.
- An unstamped binary reports the module version Go recorded: `go install ...@v1.2.3` gives `v1.2.3`, and a plain `go build` in a git checkout gives the pseudo-version Go 1.24 and later record (`v0.0.0-<date>-<commit>`, or one based on the last tag, with `+dirty` for uncommitted changes). Only when Go recorded no module version does it report the commit (12 characters, plus `-dirty`), else `dev`.

## Commands

| Command                                       | Purpose                                                                   |
| --------------------------------------------- | ------------------------------------------------------------------------- |
| `serve` (default)                             | Runs the server.                                                          |
| `genkey`                                      | Prints a new encryption key entry (`keyid:base64`) for `ENCRYPTION_KEYS`. |
| `rekey`                                       | Re-encrypts every stored Trakt token with the active (first) key.         |
| `disconnect <trakt slug or numeric Trakt id>` | Revokes the user's grant at Trakt and deletes every row about them.       |
| `version`                                     | Prints the version.                                                       |

Flags come before positional arguments, for example `trakt-mcp disconnect --db-path /data/trakt-mcp.db 1234567`. Prefer the numeric Trakt id: a slug can change, and `disconnect` prints the Trakt id, slug and internal user id it matched.

## Deploys and shutdown

- Stop the old instance before you start the new one. Token refreshes are coordinated inside one process only: two processes on one database can race on a user's single-use Trakt refresh token, and the loser deletes that user, who must reconnect. Most PaaS hosts overlap old and new instances during a deploy by default; switch that off (stop-then-start, or a single-instance deploy strategy).
- Give the process a kill grace period of more than 1 minute after `SIGTERM`: on `SIGINT` or `SIGTERM` the server stops within 1 minute. It stops accepting connections, its background jobs stop taking new work, and it ends the open MCP notification streams (`subscriptions/listen`; clients reopen them on the next instance) at once. From then on no Trakt token refresh starts: a tool call that needs one fails with a retry-later error. Requests in flight run to their end. A token refresh already running began before the signal and ends within 30 s, inside the drain. After 55 s the server cancels the requests still running and waits up to 5 s for them to return. The background jobs then end, the server waits for any token refresh still running and closes the database. The process exits with status 0 after a clean stop, and 1 when it had to cancel requests. A second `SIGTERM` or `SIGINT` during the stop ends the process at once, without the steps left: a refresh it cuts after Trakt rotated the grant leaves that user to reconnect. A shorter grace (Fly.io defaults to 5 s, Cloud Run to 10 s) can kill a refresh the same way.
- `serve`, `rekey` and `disconnect` refuse to open a database that records a migration the binary does not embed, with an error naming the file: an older binary does not run on a database a newer one migrated. Run the newer build again or restore a backup made with the older one; never delete the file.
- **Upgrading to the shared authorization server** (the first build with migration `003_mcpauth_switch.sql`). Back up the database first: the first start migrates it one way, and the previous binary refuses the migrated file. Then expect:
  - One reconnect. The migration keeps the users, their Trakt tokens and the clients registered through DCR, and drops every token issued to assistants, every sign-in in progress, the spent client assertion ids and the cached client documents. Every user then re-authorizes their assistant once (consent page, then Trakt). If your `--base-url` was already an origin, nobody removes or re-adds a connector.
  - A `--base-url` with a path, query, fragment or user was accepted before and now fails at startup. Give the origin alone, such as `https://trakt.example.com`; a trailing slash is accepted. Moving to an origin changes 2 URLs. The Trakt redirect URI is `<base-url>/oauth/trakt/callback`: add the new one to your Trakt application (see [Trakt application setup](#trakt-application-setup)). The MCP URL is `<base-url>/mcp`: every user must update the connector URL in their assistant.
  - `oauth_client_auth_total`, `oauth_key_set_fetches_total` and `oauth_documents_refused_total` are new metrics (see [Metrics](#metrics)). The other metrics keep their names and labels.
  - Authorization log messages start with `mcpauth:`, and Trakt sign-in ones with `traktauth:`, instead of `oauth:`: update alerts keyed on them.
  - A user who refuses the application on Trakt's page sees "Access declined" instead of "Trakt access not granted". Any other error Trakt returns to the callback shows the shared "Sign-in failed" page (status 502) instead of "Trakt sign-in failed", which now covers only a failed code exchange or profile lookup. None of these pages has a retry link any more: the user starts again from their assistant.

## Configuration

Every flag can also be set with an environment variable of the same name, uppercased, with dashes replaced by underscores (`--db-path` becomes `DB_PATH`). There is no prefix. When both are set, the flag wins. The two secrets, `TRAKT_CLIENT_SECRET` and `ENCRYPTION_KEYS`, can only be set in the environment, so they never appear in process listings.

| Flag                       | Environment variable     | Default                                                 | Purpose                                                                                                                                                                                  |
| -------------------------- | ------------------------ | ------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--base-url`               | `BASE_URL`               | required for `serve`                                    | Public HTTPS URL of the server, without a path. Also the OAuth issuer. `http` is accepted only for `localhost` and `127.0.0.1`.                                                          |
| `--site-url`               | `SITE_URL`               | required for `serve`                                    | Website URL. `GET /` redirects to it with a 302. Must be `https`, or `http` on `localhost`.                                                                                              |
| `--listen`                 | `LISTEN`                 | `127.0.0.1:8080`, or `0.0.0.0:$PORT` when `PORT` is set | Listen address.                                                                                                                                                                          |
| `--db-path`                | `DB_PATH`                | `./data/trakt-mcp.db`                                   | SQLite file. One server instance only; `rekey` and `disconnect` may run beside it. Rollback journal: a network volume works.                                                             |
| `--trakt-client-id`        | `TRAKT_CLIENT_ID`        | required for `serve` and `disconnect`                   | Trakt application client id, also sent as the `trakt-api-key` header.                                                                                                                    |
| (environment only)         | `TRAKT_CLIENT_SECRET`    | optional                                                | Trakt application client secret. Trakt deprecated it in favor of PKCE, which the server always uses. When unset, no `client_secret` is sent.                                             |
| (environment only)         | `ENCRYPTION_KEYS`        | required for `serve`, `rekey` and `disconnect`          | Comma-separated `keyid:base64` keys from `genkey`. The first one encrypts new data; the others still decrypt.                                                                            |
| `--enable-dcr`             | `ENABLE_DCR`             | `true`                                                  | Keep OAuth Dynamic Client Registration for clients that do not support Client ID Metadata Documents.                                                                                     |
| `--log-level`              | `LOG_LEVEL`              | `info`                                                  | `debug`, `info`, `warn` or `error`. `debug` writes tool arguments and results, which contain personal data, to the logs.                                                                 |
| `--metrics`                | `METRICS`                | `false`                                                 | Enable the Prometheus endpoint.                                                                                                                                                          |
| `--metrics-path`           | `METRICS_PATH`           | `/metrics`                                              | Metrics endpoint path.                                                                                                                                                                   |
| `--metrics-listen`         | `METRICS_LISTEN`         | main listener                                           | Optional separate address for metrics, e.g. `127.0.0.1:9090`.                                                                                                                            |
| `--metrics-user`           | `METRICS_USER`           | none                                                    | Basic-auth user, required with `--metrics`.                                                                                                                                              |
| `--metrics-password`       | `METRICS_PASSWORD`       | none                                                    | Basic-auth password, 16 characters or more. Required with `--metrics` unless `--metrics-password-file` is set.                                                                           |
| `--metrics-password-file`  | `METRICS_PASSWORD_FILE`  | none                                                    | File holding the basic-auth password. Safer than passing it on the command line. Cannot be combined with `--metrics-password`.                                                           |
| `--health-user`            | `HEALTH_USER`            | none                                                    | Basic-auth user of `GET /health`. With `--health-password`, turns the route on; without them the path is a 404.                                                                          |
| `--health-password`        | `HEALTH_PASSWORD`        | none                                                    | Basic-auth password of `GET /health`, 16 characters or more. Required with `--health-user`.                                                                                              |
| `--rate-limit-reads`       | `RATE_LIMIT_READS`       | `120`                                                   | Read tool calls per user per minute.                                                                                                                                                     |
| `--rate-limit-writes`      | `RATE_LIMIT_WRITES`      | `30`                                                    | Write tool calls per user per minute.                                                                                                                                                    |
| `--rate-limit-global`      | `RATE_LIMIT_GLOBAL`      | `1200`                                                  | Trakt requests per minute across all users, so the instance stays inside the application's Trakt budget.                                                                                 |
| `--max-in-flight-requests` | `MAX_IN_FLIGHT_REQUESTS` | `1000`                                                  | MCP requests running at once across all users, `subscriptions/listen` streams included. A request over the cap gets `503` with `Retry-After`.                                            |
| `--openai-apps-challenge`  | `OPENAI_APPS_CHALLENGE`  | none                                                    | OpenAI domain-verification token, served as plain text at `/.well-known/openai-apps-challenge`. Without it, that path answers 404. See [directory submissions](directory-submission.md). |

Required values per command:

- `serve`: `--base-url`, `--site-url`, `--db-path`, `--trakt-client-id`, `ENCRYPTION_KEYS`.
- `disconnect`: `--db-path`, `--trakt-client-id`, `ENCRYPTION_KEYS`. The client id revokes the grant at Trakt.
- `rekey`: `--db-path`, `ENCRYPTION_KEYS`.
- `TRAKT_CLIENT_SECRET` is optional for all three.

**Name collisions.** The unprefixed names can clash with variables your host or shell already sets. Check these before you deploy: `BASE_URL`, `SITE_URL`, `LISTEN`, `DB_PATH`, `TRAKT_CLIENT_ID`, `TRAKT_CLIENT_SECRET`, `ENCRYPTION_KEYS`, `ENABLE_DCR`, `LOG_LEVEL`, `METRICS`, `METRICS_PATH`, `METRICS_LISTEN`, `METRICS_USER`, `METRICS_PASSWORD`, `METRICS_PASSWORD_FILE`, `HEALTH_USER`, `HEALTH_PASSWORD`, `RATE_LIMIT_READS`, `RATE_LIMIT_WRITES`, `RATE_LIMIT_GLOBAL`, `MAX_IN_FLIGHT_REQUESTS`, `OPENAI_APPS_CHALLENGE`, plus `PORT`.

### Health

With `--health-user` and `--health-password`, `GET /health` (and `HEAD`) answers on the main listener behind Basic auth, for an uptime monitor. It takes the database write lock, reads the schema and releases it without writing, so a locked file is reported instead of hidden. It answers `200 {"status":"ok","database":"ok"}`, or `503 {"status":"unavailable","database":"<state>"}` with one of:

- `locked`: another writer (the `rekey` command, a stale lock on a network volume) held the lock past the 5 s busy timeout.
- `timeout`: the probe did not finish in 7 s, for example because the volume hangs.
- `error`: any other database failure. Details are in the logs, never in the answer.

A missing or wrong credential gets a 401. Without the two flags the path is a 404. Use a password different from the metrics one: the monitor's credential can then read nothing but this answer. The route counts against `--max-in-flight-requests` like any other request on the main listener.

### Metrics

With `--metrics`, the endpoint serves these metrics, all prefixed `trakt_mcp_`, beside the standard Go runtime (`go_`) and process (`process_`) metrics. No label carries a user or client identifier. The database gauges are aggregate counts: they never expose a row, a name or an id. The `config_*` gauges hold the numeric and on/off settings of the running instance, set once at start; secrets, URLs and names are never exposed, and the in-flight cap has its own gauge, `requests_in_flight_max`.

| Metric                                | Labels and values                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `tool_calls_total`                    | `tool`; `status`: `ok`, `error`, `rate_limited`, `canceled`, `invalid_input` (arguments the tool's input schema refused).                                                                                                                                                                                                                                                                                                                                                                                                             |
| `tool_call_duration_seconds`          | `tool` (histogram).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| `trakt_calls_total`                   | `endpoint`: the first segment of the Trakt API path (`checkin`, `comments`, `movies`, `oauth`, `people`, `recommendations`, `search`, `shows`, `smart-lists`, `sync`, `users`), `other` for any other path; `code`: the HTTP status, `0` without a response. One per request, retries included.                                                                                                                                                                                                                                       |
| `trakt_call_duration_seconds`         | `endpoint` (histogram).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| `rate_limited_total`                  | `kind`: `read`, `write` (a user's per-minute budget), `global` (the instance's Trakt budget), `trakt` (Trakt answered 429).                                                                                                                                                                                                                                                                                                                                                                                                           |
| `requests_in_flight`                  | Gauge: MCP requests running now, listen streams included. No label.                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| `requests_in_flight_max`              | Gauge: the configured `--max-in-flight-requests`, so saturation is `requests_in_flight / requests_in_flight_max`. No label.                                                                                                                                                                                                                                                                                                                                                                                                           |
| `requests_refused_total`              | Counter: MCP requests answered `503` by `--max-in-flight-requests`. No label.                                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| `health_checks_total`                 | Counter: requests to the health endpoint (only when --health-user is set). `result`: `ok`, `locked` (another writer held the database lock past the 5 s busy timeout), `timeout` (the probe did not finish in 7 s), `error` (any other database failure), `unauthorized` (missing or wrong credentials).                                                                                                                                                                                                                              |
| `connected_users`                     | Gauge: users who connected their Trakt account. Read from the database every minute. No label.                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `connections`                         | Gauge: (user, MCP client) pairs holding a live refresh token. Read every minute. No label.                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| `mcp_clients`                         | Gauge: MCP clients the authorization server knows. `source`: `cimd` (Client ID Metadata Document), `dcr` (Dynamic Client Registration). Read every minute.                                                                                                                                                                                                                                                                                                                                                                            |
| `active_users`                        | Gauge: users last seen within the window. `window`: `1h`, `24h`. Read every minute, so it lags by up to a minute more (`last_seen_at` is flushed once a minute).                                                                                                                                                                                                                                                                                                                                                                      |
| `config_rate_limit_reads_per_minute`  | Gauge: the configured `--rate-limit-reads`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| `config_rate_limit_writes_per_minute` | Gauge: the configured `--rate-limit-writes`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `config_rate_limit_global_per_minute` | Gauge: the configured `--rate-limit-global`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `config_dcr_enabled`                  | Gauge: `1` when `--enable-dcr` is on, else `0`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| `oauth_grants_total`                  | `kind`: `authorization_code` (code exchange), `refresh_token` (refresh). One per token response to an assistant.                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `oauth_client_auth_total`             | `result`: `ok`; `invalid` (unknown client, malformed or unverifiable assertion, a client secret sent); `downgrade` (a `private_key_jwt` client without an assertion, or a public client with one); `bad_alg`; `lifetime` (assertion expired, too long or not yet valid); `jti_reused`; `keys_unavailable` (the client's key set cannot be fetched); `document_unusable` (a CIMD client holding tokens while its document is refused or unreachable: the request answers 500 so the client keeps its tokens); `error` (store failure). |
| `oauth_key_set_fetches_total`         | `result`: `ok`, `error`, `stale` (served from cache after a failed fetch), `refetch_throttled` (a refetch for an unknown key id within a minute of the last one).                                                                                                                                                                                                                                                                                                                                                                     |
| `oauth_documents_refused_total`       | `reason`: `status_400`, `status_404`, `status_410`, `invalid_json`, `invalid_metadata`, `client_id_mismatch`, `auth_method`, `invalid_keys`, `content_type`, `too_large`, `redirect`, `forbidden_address`.                                                                                                                                                                                                                                                                                                                            |

## Trakt application setup

1. Sign in to Trakt and open [trakt.tv/oauth/applications](https://trakt.tv/oauth/applications). Create a new application.
2. Fill the name and description. Add the redirect URI `https://<host>/oauth/trakt/callback`, where `<host>` is the host of `--base-url`.
3. Save, then copy the client id into `--trakt-client-id`. The client secret is optional: Trakt deprecated it in favor of PKCE, which the server always uses. Set `TRAKT_CLIENT_SECRET` only if you still want to send it.

Trakt sends no granular scopes: a connected user grants full access to their account. Read Trakt's API use policy before you open an instance to the public.

**Rotating the Trakt client secret.** Skip this when you run without a secret. Otherwise, regenerate the secret on the application page, set it in `TRAKT_CLIENT_SECRET`, and restart. Trakt's behavior with two live secrets is not documented; verify before rotating. Assume refreshes fail between the two steps, so do it during a quiet period.

**Rotating the encryption key.**

1. Run `trakt-mcp genkey` and put the new entry first in `ENCRYPTION_KEYS`, keeping the old one after it: `ENCRYPTION_KEYS="<new>,<old>"`.
2. Restart the server.
3. Run `trakt-mcp rekey` against the live database. It re-encrypts every Trakt token with the new key.
4. Keep the old key listed for 180 days. The tokens the server issues to assistants are signed with a secret derived from the keys, so removing the old key early forces users who have not used their assistant since the rotation to reconnect.

## What the server stores

- The Trakt user id and slug, the date the user connected and the date of their last use.
- The Trakt access and refresh tokens, encrypted with AES-256-GCM.
- Signatures of the tokens issued to assistants, and the assistants' client registrations.
- Sign-ins in progress. They expire after 10 minutes and are deleted within the hour.

The server never stores watch history, watchlist, ratings, collection, comments, or the arguments and results of tool calls: every tool call reads or writes Trakt live.

**Erasing a user.** A user disconnects the connector in their assistant and revokes the application in their Trakt settings. The server deletes their rows on their next failed Trakt call, or after 180 days without use (daily purge). Run `trakt-mcp disconnect` to delete at once. Clients unused for 180 days, or never used within 24 hours of registering, are purged too.

The database lives on your volume, so your backups hold this data until they expire.

## Website

`GET /` redirects to `--site-url`. The `site/` directory holds the Astro site of the hosted instance (landing page, privacy policy, terms), which you can adapt. Publish your own privacy policy: it must match what the server stores (see [What the server stores](#what-the-server-stores)).

Once the server runs, connect your assistant as described in [Connect Claude and ChatGPT](../README.md#1-connect-claude-and-chatgpt).
