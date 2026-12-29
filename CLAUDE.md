# trakt-mcp

## Purpose

- Remote, multi-tenant MCP server exposing user's Trakt account (catalog, watchlist, history, collection, ratings, check-ins, recommendations, smart lists) to Claude and ChatGPT.
- OAuth 2.1 authorization server toward MCP clients (package `internal/mcpauth`, ory/fosite); confidential OAuth client toward Trakt (API v2).
- One Go binary, one SQLite file, exactly one instance. Trakt data (history, watchlist, ratings...) never touches disk.
- Module `github.com/samber/trakt-mcp`, binary `trakt-mcp`, `go 1.26` in `go.mod`, `CGO_ENABLED=0`.

## Package map

- `cmd/trakt-mcp`: subcommands `serve`, `genkey`, `rekey`, `disconnect <trakt slug or numeric trakt id>`, `version`, listed once in `allCommands` for the unknown-command message; wiring in `serve.go` (`authConfig`, `newApp`). `TestConformanceTR` runs the shared suite against that wiring, Trakt faked.
  - `version.go` `main.version`, stamped by `make build` (`git describe`); empty, it falls back to the build info (module version, then 12-character VCS revision with `-dirty`, then `dev`). `userAgent()` sends `trakt-mcp/<version>` on every Trakt call.
  - Shutdown (`shutdown.go`) ends within `shutdownTimeout` (1 minute). At the signal the jobs stop taking new work and `serveUntilDone` ends the `subscriptions/listen` streams, which never end on their own; stateless GET answers 405 at once, so no GET stream exists. From then on no Trakt token refresh starts (both on `draining`: `tools.Deps.Draining`, `trakt.UpstreamConfig.Draining`).
  - `Shutdown` then waits for requests until the drain deadline (the minute minus `shutdownReserve`, 5 s); at it the requests' base context is canceled, the connections closed and the handlers awaited (`inFlight`). Jobs and refresh waits (`waitRefreshes`) end within the minute, then the store closes. No refresh starts after the signal, so `RefreshTimeout` (30 s) ends every refresh before the drain deadline. A stop that cancels requests at that deadline makes `serve` exit non-zero, as a start or serve failure does.
  - `signalContext` restores the default signal handling at the first signal: a second one exits at once.
  - `TestMain` (`sqlite_test.go`) turns off SQLite sync on every test connection: a CI disk can take over half a second per fsync, enough to break the suite's 10 s request bound.
- `internal/brand`: the site's `tokens.css`, `favicon.svg` and Schibsted Grotesk font (OFL), embedded for the authorization pages; `Branding(siteURL)` returns them. Tests keep the copies byte-identical to `site/`.
- `internal/config`: flags plus unprefixed env (flag name uppercased, dashes to underscores), per-command required values, `Usage` text (subcommands from `commandsUsage`, then flags).
- `internal/crypto`: rotatable AES-256-GCM keyring (`keyid:base64`).
- `internal/jobs`: per-minute flush of batched `last_seen_at` (`Store.Close` flushes too) followed by the census (`Store.Census`, aggregate counts only, handed to `WithObserver`), hourly `mcpauth` expired-row cleanup (tokens, sign-ins in progress, client assertion ids).
  - Daily purge of users inactive 180 days: delete rows first (`mcpauth` rows in the same transaction), then revoke at Trakt; guarded against reconnects.
  - `mcpauth` purge of clients unused 180 days or never used after 24 h.
- `internal/limits`: per-user read/write token buckets (burst = per-minute count), global Trakt budget bucket, per-user write lock.
- `internal/mcpauth`: OAuth authorization server package: metadata, CIMD, DCR, consent, upstream callback, token, revoke, bearer verifier, per-user client list and revoke for app dashboards (`UserClients`, `RevokeUserClient`). `internal/mcpauth` is one package kept identical in the 5 MCP repos (clevercloud-mcp, google-contacts-mcp, trakt-mcp, whatsapp-mcp, car-mcp `tesla/`), except `assets/pages.css` (the styles of each app's own pages): change all five copies or none, and keep go-sdk on one version. Shared surface: `Config.OnGrantEnded` (`GrantEndedFunc`: told once a user holds no live token of a client, after revoke, refresh reuse or expiry sweep; nil does nothing), `HoldsLiveTokenTx`, `Pending.ClientID()`, `mcpauth.ClientID(ctx)`, `Pending.AuthorizeURL()`, `RenderPageWithScript` (one fixed inline script allowed by its SHA-256 hash plus `connect-src 'self'`; never build the script from request data). Reference: `internal/mcpauth/README.md`.
- `internal/obs`: Prometheus metrics (namespace `trakt_mcp`), per-call tool logging. `stats.go`: census gauges (`connected_users`, `connections`, `mcp_clients{source}`, `active_users{window}`) and `RegisterConfig`, one `config_<setting>` gauge per numeric or on/off setting, wired by `configSettings` in `cmd/trakt-mcp/configmetrics.go` (`TestConfigSettingsDocumented` pins the table rows). `Metrics.Auth()` maps `mcpauth.Metrics`; every metric and label value is listed in `docs/self-hosting.md`.
- `internal/store`: SQLite store, embedded migrations (`migrations/*.sql`), users and encrypted Trakt tokens. `AuthStore` opens the `mcpauth` store on the same database.
  - `Open` runs the `mcpauth` migrations (recorded as `mcpauth/NNN_*.sql`) before the app's: `003_mcpauth_switch.sql` copies DCR clients into `auth_clients`, then drops the old OAuth tables.
  - `Open` refuses, before migrating, a database recording a migration of either set this binary does not embed (`ErrUnknownMigration`); such a file is never deleted.
- `internal/trakt`: hand-written wrapper.
  - `client.go`: headers, timeouts, retries, pagination; error kinds in `errors.go`.
  - `upstream.go`: OAuth exchange, single-use refresh, revoke, profile. Once `UpstreamConfig.Draining` closes, no rotation starts (`ErrShuttingDown`, a `KindUnreachable` cause), nor for a caller already canceled; `Upstream.Wait` waits for the running refreshes.
  - `api/`: code generated by `oapi-codegen` from `openapi.filtered.json`. Never edit by hand.
  - `gen/filterspec`: filters Trakt's official OpenAPI file down to `endpoints.txt`, applies overlay patches.
- `internal/traktauth`: Trakt sign-in behind `mcpauth` (`mcpauth.Upstream`): redirect with PKCE, code exchange, profile lookup, user and Trakt token save.
  - A failure after the exchange revokes the new Trakt grant, on a context detached from the request.
  - Refusals render `templates/trakt_error.html` in the shared layout (`PageTemplates`, `UsePages`).
  - A 403 on the profile read after the code exchange (Trakt has no per-permission scopes, so the status is the only signal) shows `pageMissingRights` with a button to `Pending.AuthorizeURL()` (replays the client's authorize request, so the user reaches Trakt's page again). The button is absent when the `Pending` has no authorization request. Other failures keep `pageTraktFailed`, no button.
  - `trakttest/`: fake Trakt (authorization page, token and revoke endpoints, `users/settings`) for tests only.
- `internal/tools`: MCP server and tools. Tool table in `registry.go` (plus `catalog.go`); one file per area. `endListenWhenDraining` ends a `subscriptions/listen` call when `Deps.Draining` closes (shutdown); `callContext` cancels a tool call when its HTTP request ends (shutdown or client gone), which go-sdk does not do.
  - `limitInFlight` (`inflight.go`) wraps the `/mcp` handler outermost: over `--max-in-flight-requests` (1000) running requests, 503 with `Retry-After`; listen streams count. Metrics `requests_in_flight`, `requests_in_flight_max`, `requests_refused_total`.
  - `refuseBatches` (`refuse_batches.go`) sits inside the bearer check and outside go-sdk: a POST whose first non-whitespace byte is `[` gets 400 (go-sdk refuses batches only when `MCP-Protocol-Version` is sent); metric `batch_requests_refused_total`. `maxRequestBodyBytes` (1 MiB) is go-sdk's `MaxRequestBodyBytes`.
  - `limitStreams` (`streams.go`), a receiving middleware on `subscriptions/listen`: `--max-in-flight-streams` (100, below the request cap), `maxStreamsPerUser` (5) and `--max-stream-lifetime` (1h, ended by canceling the call context like `endListenWhenDraining`). Metrics `streams_in_flight`, `streams_refused_total{reason}`, `streams_expired_total`; a refusal logs `stream refused` with `reason` and the user id.
- `internal/web`: HTTP mux (MCP on every method, so the bearer challenge answers any of them; OAuth via `AuthServer`), `GET /` redirect to `--site-url`, `GET /.well-known/openai-apps-challenge` (only with `--openai-apps-challenge`), metrics basic auth. Renders no page.
- `plugin/openai/`: ChatGPT/Codex plugin package (`.agent-plugin/plugin.json`, `.mcp.json`); `make plugin-openai` stages it with the shared `plugin/assets/icon.png` and zips it into `dist/trakt-openai-plugin.zip`. `internal/tools/plugin_test.go` checks that the manifest names `.mcp.json`, that `.mcp.json` holds only `mcpServers` (`TestOpenAIPluginPackage`) and that the icon is a copy of `site/public/web-app-manifest-512x512.png` (`TestOpenAIPluginIconMatchesSiteIcon`). Submission steps for it and for the Claude connector: `docs/directory-submission.md`.
- `plugin/claude/`: Claude directory plugin bundle (`.claude-plugin/plugin.json`, `.mcp.json`, a `README.md` of 40+ words that the directory requires; the license is `"license": "MIT"` in `plugin.json`), MCP server only, no LICENSE or icon file (`icon` is the site icon by URL). Raise `version` in `plugin.json` on every change to the folder: the directory publishes each new version from `main`. `TestClaudePluginPackage` pins its rules and keeps its URL, metadata URL and scope equal to the OpenAI package's; run `claude plugin validate ./plugin/claude` too. Steps: `docs/directory-submission.md`.
- `site/`: Astro website (landing page, privacy policy, terms) for the hosted instance; own gates and rules in `site/CLAUDE.md`.

## Gates

Run all before every commit. `Makefile` has no `gofmt` or `vet` target; run those directly.

```sh
gofmt -l .                                              # must print nothing
go vet ./...
make lint                                               # golangci-lint run
make test                                               # go test -race -v ./...
go generate ./internal/trakt/api && git diff --exit-code internal/trakt   # generated client not stale
```

- Run `make generate` after editing `internal/trakt/endpoints.txt` or the overlay; commit `openapi.filtered.json` and `api/api.gen.go` together. `make spec-fetch` refreshes the cached upstream spec in `$TMPDIR`.
- Run `make plugin-openai` whenever anything in `plugin/openai/` or `plugin/assets/` changes, or a tool name, title or description changes. Bump `version` in `plugin/openai/.agent-plugin/plugin.json` first: OpenAI rejects a changed package with an old version.
- Change the tool count in one test only (`TestRegistryHas74Tools`, renamed with the count); keep README, plugin and site lists in sync.

Other `make` targets: `build` (compiles every package, then writes `dist/trakt-mcp` stamped with `git describe`; `VERSION=` overrides), `coverage` (writes `cover.out`, `cover.html`), `watch-test`, `tools` (golangci-lint v2 among them), `lint-fix`, `audit`, `outdated`, `weight`. `generate`, `spec-fetch` and `plugin-openai` are described above.

## CI and automation

- `.github/workflows/test.yml`: push to `main` and PRs; matrix Go `go.mod` + `stable`; checks the generated Trakt client offline (`go generate` + `git diff`), then `make build`, `make test`, `make coverage`, Codecov upload.
- `.github/workflows/deploy.yml`: push to `main` or manual dispatch, original repository only (never forks); deploys to Clever Cloud with `clever-tools@latest` through `npx` (secrets `CLEVER_TOKEN` and `CLEVER_SECRET`, variable `CLEVER_APP_ID`).
- `.github/workflows/site.yml`: push to `main` and PRs touching `site/**`, the workflow or `internal/tools/*.go` (the gate compares the site's tool list with them); Node from `site/package.json` engines; runs the site gates in `site/` (`npm ci`, `check`, `build`, `test`, `verify`; the gate's tests read `dist/`, so `build` comes first), telemetry off.
- `.github/workflows/spec-drift.yml`: weekly cron + manual; reruns `make generate` against Trakt's live OpenAPI file, fails on diff. Never on PRs.
- `.github/workflows/lint.yml`: push to `main`, PRs, weekly cron, manual; `golangci-lint-action` with `.golangci.yml` on Go `stable`, 120 s timeout (`make lint`: 60 s). Linter version not pinned.
- `.github/workflows/security.yml`: push to `main`, PRs, weekly cron, manual; Bearer, CodeQL, two Trivy jobs. `govulncheck` job commented out.
- `.github/workflows/release.yml`: manual dispatch with a `semver` input (owner only); runs `make test`, tags, creates a GitHub release. Publishes no binary and no Docker image.
- `.github/workflows/dependabot-automerge.yaml`: auto-merge (squash) of Dependabot `github_actions` PRs only.
- `.github/dependabot.yml`: monthly updates of GitHub Actions, Go modules and npm (`site/`). npm patch updates and TypeScript major updates are ignored (`astro check` refuses TypeScript 7; the site pins `^6.0.3`); `astro` and `@astrojs/*` move together in one PR.

## Domain jargon

- **Trakt slug**: URL id of a show, movie, person or user (`breaking-bad`). Tools also take the numeric **Trakt id** and the **IMDb id** (`tt…` titles, `nm…` people). Episodes have no slug.
- **`trakt-api-key`**: header carrying the app client id on every call, beside `trakt-api-version: 2`.
- **Single-use refresh**: every Trakt refresh returns a new refresh token and kills the old one.
  - Refresh runs under a per-user lock; new pair written before unlock.
  - Only `invalid_grant` discards the stored token (and deletes the user).
- **420 / 423 / 426**: Trakt account limit reached / account locked / VIP required. Surfaced verbatim, never retried.
- **VIP**: paid Trakt tier; raises list, watchlist, collection caps; needed for watchlist notes.
- **Scrobble**: media-center playback reporting. Out of scope. **Check-in**: manual "watching now"; 409 returns the active one.
- **Collection**: media the user owns. **Watchlist** (singular in Trakt enums): to watch later. **History**: watched plays.
- **Smart list**: Trakt saved filter list; 2 tools shipped, live behavior unverified (spec 17).
- **Codegen pipeline**: `endpoints.txt` -> `filterspec` (+ overlay) -> `openapi.filtered.json` -> `oapi-codegen` -> `api/api.gen.go`. Patch the filtered spec, never generated code.
- **OAuth jargon** (CIMD, DCR, `private_key_jwt`, PKCE, RFC 9207 `iss`, RFC 8707 `resource`, RFC 9728, refresh grace window): the standard, described in `internal/mcpauth/README.md`.
  - Values here: scope `trakt`, refresh tokens 180 days, DCR behind `--enable-dcr`, upstream callback `/oauth/trakt/callback`.
- **Upstream**: the app's sign-in behind `mcpauth` (`Start`, `Finish`); here `internal/traktauth`.
- **PKCE toward Trakt**: S256, the verifier kept in the pending sign-in's app data until `Finish`.
- **Network volume**: the SQLite file may sit on a mounted network filesystem, so journal mode is DELETE, not WAL. No replication or backup ships with the project.

## Conventions

- Env vars unprefixed (`--db-path` -> `DB_PATH`); secrets env only: `ENCRYPTION_KEYS` (required), `TRAKT_CLIENT_SECRET` (optional; Trakt deprecated it for PKCE, omitted from requests when empty).
- Never log tool arguments or results above `debug`. Never log tokens, codes, secrets, request URLs or Trakt response bodies.
  - A type holding a secret shows `[redacted]` in its `String`, `GoString` and `LogValue` (`config.Config`, `trakt.UpstreamConfig`), tested with `%v`, `%+v`, `%#v` and slog. `config.Config` prints only the count of its positional arguments: one names a user.
- Branch on `*trakt.Error` `Kind`, never on its message. Use `ConflictBody()` for the 409 check-in payload.
- Log a failed Trakt call with `trakt.ErrorAttr(err)`: status, kind and cause only, since the message can quote Trakt's response body.
- Treat comment text and other third-party strings as untrusted; bound them with `boundText`.
- A log line that carries `user_id` also carries `user`, the human-readable label (the Trakt slug), added by `obs.UserLabeler` (`internal/obs/userlabel.go`) from an in-memory map the store keeps (`Store.UserLabel`, `internal/store/labels.go`); the lookup never touches the database, because a log line may be written while a transaction holds its single connection. Change what the label shows in `userLabel` only. Never put the label in a metric label or a tool result.
- No magic numbers or strings inline: named constants, each with one-line "why" comment.
- Never ignore error. Structured `slog` logging.
- User deletion runs `deleteChildRows` (`internal/store/users.go`): the explicit `deleteUserChildren` list, then `mcpauth` `DeleteUserRows`, in one transaction. Add every new per-user table to the list.
- Never hold a store transaction across a call into `mcpauth`: both share the single SQLite connection, so it deadlocks. `DeleteUserRows` takes the caller's transaction by design.
- Every tool needs a `title` and explicit `readOnlyHint`, `destructiveHint`, `openWorldHint`: Claude's and OpenAI's directories reject tools without them (`TestToolAnnotations`).
- Flags must stay in sync with the configuration table in `docs/self-hosting.md` and spec section 13.
- Metrics and their label values (the `mcpauth` sets included) must stay in sync with the metrics table in `docs/self-hosting.md`.
- Every new numeric or on/off flag gets a `config_*` gauge in `configSettings` (never a secret, URL or name). Database gauges are aggregate counts: never a per-user or per-client label.
- Every failure returned to a client is logged, with fixed labels only, never error text: a failed call on its `tool call` line (`error_class`, `trakt_status`, `trakt_kind`; info for an expected outcome, warn for an unreachable upstream, error otherwise); a failure that the call survives (a failed item of a batch, a failed part of an answer) on a `tool item failed` line, logged where the failure is turned into the answer's text; every HTTP answer with a status of 400 or more on `http response failed` (`web.LogFailures`, `internal/web/failures.go`, kept identical in the 5 MCP repos, wrapped around every handler in `newHTTPServer`). Set the `class` where a `toolError` is built; one without a class is logged as `client_error`.
- A new MCP server also means a new entry in `MCP_SITES` (`site/src/data/mcps.ts`) of every other MCP repo: each site's footer links to all the others (rule in `site/CLAUDE.md`), and each README lists the others in its "See also" list above "Tools". Never ship a new server without those PRs.
- Conventional Commits.

## MCP tool design: batching

- Design tools around agent tasks, not API endpoints. Never mirror endpoints 1:1.
- Mutating tools take an array: `items` with `minItems: 1`. Single-item use is N=1. Never ship a unit tool next to its plural twin: overlapping tools degrade tool selection.
- Batch on the server. Never rely on the agent's parallel tool calls for throughput. Chunk to the upstream batch limit.
- Return one result per item: `index`, `status`, then `id` or an actionable error, plus a one-line summary ("48 created, 2 failed: items 7, 31"). Never claim atomicity unless tested.
- Destructive tools: set `destructiveHint: true` and use a lower cap.
- Prefer idempotent workflow tools (upsert by natural key) over separate create and update, so retries after timeouts are safe.
- Reads: expose batch get by IDs, and keep search single-query. Support `response_format` (`concise` | `detailed`), default `concise`.
- Errors must be specific and actionable, with a correctly formatted example input.
- Never expose a generic `batch_operations` tool that mixes heterogeneous operation types.

### Latency and rate limits

- Batching increases the duration of a single tool call. Keep the worst case under the MCP client's request timeout. If it cannot fit, return partial results plus the remaining items.
- Parallelize the upstream HTTP requests a batch fans out to, using bounded concurrency. Exception: keep mutations serialized per tenant when the upstream requires it.
- Size `maxItems` from the upstream rate limits, not only from the upstream batch limit: one tool call must not be able to exhaust the per-minute quota on its own.
- On 429 or 503, retry with exponential backoff and jitter, and honor `Retry-After`. Reduce concurrency adaptively while rate limited, then ramp back up.
- Wait for `Retry-After` only if elapsed time + `Retry-After` + the estimated remaining work fits within the MCP client's request timeout. Otherwise, fail fast with a rate-limit error carrying `retry_after_seconds`, the completed items and the remaining items, so the agent can retry only what is left.

## References

- Design spec: `docs/superpowers/specs/2026-11-23-trakt-mcp-design.md`
- Plan: `docs/superpowers/plans/2026-11-23-trakt-mcp.md`
- Auth package reference: `internal/mcpauth/README.md`
- Roadmap: GitHub issues labelled `enhancement`
