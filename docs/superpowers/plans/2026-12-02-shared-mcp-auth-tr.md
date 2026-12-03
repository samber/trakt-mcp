# Shared MCP Auth Package (TR) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move trakt-mcp's authorization server to the shared `internal/mcpauth` package, copied by hand from google-contacts-mcp, with a Trakt sign-in adapter and a one-way switch migration.

**Architecture:** `internal/mcpauth` arrives as an untouched copy of the canonical package (google-contacts-mcp, "GC"), guarded by its `SOURCE` hash. trakt-mcp ("TR") plugs in its Trakt sign-in (`internal/traktauth`), its site's design files (`internal/brand`) and its metrics, then deletes `internal/oauth` and the old auth tables. The package's conformance suite runs against TR's real wiring with a fake Trakt.

**Tech Stack:** Go 1.26, ory/fosite v0.49, go-jose v3, modelcontextprotocol/go-sdk v1.8.0, modernc SQLite (DELETE journal), stdlib `testing`, `httptest`.

**Spec:** google-contacts-mcp `docs/superpowers/specs/2026-12-02-shared-mcp-auth-design.md` (read it first). Package reference: `internal/mcpauth/README.md` once copied. GC's switch is the model for every TR change: GC `cmd/google-contacts-mcp/{serve.go,app_test.go,conformance_test.go}`, `internal/googleauth/`, `internal/brand/`, `internal/store/{store.go,users.go,migrations/003_mcpauth_switch.sql}`, `internal/obs/metrics.go`, `internal/jobs/jobs.go`, `internal/web/server.go`.

## Global Constraints

- Never edit `internal/mcpauth` in TR: `TestTreeMatchesSource` fails on any change. If the switch needs a package change, stop and report NEEDS_CONTEXT with the exact change; it lands in GC first, then the copy is redone.
- Copy procedure: GC `CLAUDE.md`, "Shared package rule", steps 2 to 5; TR target `internal/mcpauth`, prefix `github.com/samber/trakt-mcp/internal/mcpauth`.
- Unchanged for users and operators: callback `/oauth/trakt/callback`, scope `trakt`, refresh tokens 180 days, access tokens 1 h, every flag name and default, metric namespace `trakt_mcp`, `trakt_mcp_oauth_grants_total{kind}`.
- Values: `ScopeSentence` = `read and change your Trakt account: history, watchlist, collection, ratings, lists and check-ins`; `NextStep` = `Next, Trakt asks you to sign in and to approve this server.`; product name `Trakt MCP`; HMAC label `mcpauth-secret`; privacy `/privacy`, terms `/terms` on `--site-url`.
- New metrics, named as in GC: `trakt_mcp_oauth_client_auth_total{result}`, `trakt_mcp_oauth_key_set_fetches_total{result}`, `trakt_mcp_oauth_documents_refused_total{reason}`; label values are the package's fixed sets, as GC `docs/self-hosting.md` "Metrics" lists them.
- Switch migration `internal/store/migrations/003_mcpauth_switch.sql`: GC's SQL applies as is (TR's old tables `oauth_clients`, `oauth_tokens`, `pending_authorizations`, `oauth_client_assertions` and the `oauth_clients.metadata` JSON match GC's).
- Trakt rules stay: single-use refresh under a per-user lock, `420`/`423`/`426` verbatim, the shutdown refresh drain (`waitRefreshes`, `refreshDrainTimeout`).
- Repo conventions (TR `CLAUDE.md`): named constants with a one-line "why" comment; never ignore errors; structured `slog`; never log tokens, codes, secrets, request URLs or Trakt response bodies; comments describe current code only.
- Gates before every commit: `gofmt -l .` empty, `go vet ./...`, `make lint`, `make test`, `go generate ./internal/trakt/api && git diff --exit-code internal/trakt`.
- Commits: Conventional Commits, author and committer Samuel Berthe, no attribution trailer. No push of a PR without the owner's go.

## Review Focus

- A Trakt user whose slug changed since their last sign-in: the same Trakt id maps to the same user id, and the slug is updated. Test in Task 3.
- Trakt's token endpoint refusing the code (expired or replayed): a "Trakt sign-in failed" page (502), no user stored, the code absent from logs. Test in Task 3.
- An existing database at migration 002 holding DCR clients written before `private_key_jwt` support (no `auth_method` key): both clients survive as public `none` clients with their names, redirect URIs and creation dates. Test in Task 5.
- The daily purge of an inactive user: their `auth_` rows go in the same transaction as the user. Test in Task 5.
- A user who refuses the app on Trakt's page (`error=access_denied` at the callback): the package's "Access declined" page (403) and no user row. Test in Task 5.

---

## File Structure

| Path | Responsibility |
|---|---|
| `internal/mcpauth/` | Copy of GC's package (with `SOURCE`, `LICENSE`, `conformance/`); never edited here |
| `internal/brand/` | `tokens.css`, `favicon.svg`, Schibsted Grotesk woff2 and `OFL.txt`, `Branding(siteURL)` |
| `internal/traktauth/` | `mcpauth.Upstream` for Trakt: PKCE redirect, code exchange, profile, user and Trakt token save; refusal page template |
| `internal/traktauth/trakttest/` | Fake Trakt (authorize, token, revoke, `users/settings`) for tests only |
| `internal/obs/metrics.go` | `Metrics.Auth()` mapping `mcpauth.Metrics` onto TR's registry |
| `internal/store/` | `AuthStore`, mcpauth migrations before the app's, `003_mcpauth_switch.sql`, user deletion through `DeleteUserRows` |
| `cmd/trakt-mcp/serve.go` | `authConfig`, `appDeps`, `newApp`; `runServe` keeps the refresh drain |
| Removed | `internal/oauth/`, `internal/store/oauth.go` and their tests |

---

### Task 1: Copy the shared package

**Files:**
- Create: `internal/mcpauth/` (copy)
- Modify: `go.mod`, `go.sum`, `CLAUDE.md`

**Interfaces:**
- Produces: the package API used by later tasks: `mcpauth.New(cfg Config, st *Store, up Upstream) (*Server, error)`; `Config`, `Branding`, `Metrics`; `Upstream`, `Pending` (`ID`, `Kind`, `SetAppData`, `AppData`), `FinishResult{UserID, AppStep}`, `KindMCP`; `OpenStore(db *sql.DB, now func() time.Time) *Store`, `Migrate(ctx, db) error`, `Migrations() fs.FS`; `(*Store).DeleteExpired`, `PurgeUnusedClients(ctx, usedBefore, neverUsedBefore time.Time) (int, error)`, `DeleteUserRows(ctx, tx *sql.Tx, userID string) error`; `(*Server).Mount`, `Verifier`, `ResourceMetadataURL`, `RenderPage`; `mcpauth.UserID(ctx) (string, bool)`; `conformance.Run(t, Factory)`.

- [ ] **Step 1: Check the source.** In GC: `git -C "$GC" status --porcelain -- internal/mcpauth` prints nothing; note `git -C "$GC" rev-parse HEAD`.
- [ ] **Step 2: Copy.** Run GC `CLAUDE.md` "Shared package rule" steps 2 to 4 from TR's root with `DST=internal/mcpauth` and `NEW=github.com/samber/trakt-mcp/internal/mcpauth`.
- [ ] **Step 3: Tidy.** Run `go mod tidy`. Expected: `golang.org/x/net` moves to the direct block; no other `require` line changes (both repos pin fosite v0.49.0, go-jose v3.0.5, go-sdk v1.8.0, modernc sqlite v1.63.0). Any other change: stop and report.
- [ ] **Step 4: Run** `go test ./internal/mcpauth/...`. Expected: PASS, `TestTreeMatchesSource` included.
- [ ] **Step 5: CLAUDE.md.** Add a "Shared package rule" section: the package is GC's canonical copy; never edit it here (`TestTreeMatchesSource`); a change goes to GC, then the copy is redone with GC's procedure. Add the package map line for `internal/mcpauth`.
- [ ] **Step 6: Gates, then commit** `feat(mcpauth): copy the shared authorization package from google-contacts-mcp`.
- [ ] **Step 7: Prove the guard.** Append one byte to `internal/mcpauth/README.md`; `go test ./internal/mcpauth -run TestTreeMatchesSource` FAILS with "edited in place"; `git checkout -- internal/mcpauth/README.md`; it passes again.

### Task 2: Site design files for the authorization pages

**Files:**
- Create: `internal/brand/{brand.go,brand_test.go,tokens.css,favicon.svg,schibsted-grotesk-latin-wght-normal.woff2,OFL.txt}`

**Interfaces:**
- Consumes: `mcpauth.Branding` (Task 1).
- Produces: `brand.ProductName = "Trakt MCP"`; `func Branding(siteURL string) mcpauth.Branding` (links only when `siteURL` is set).

- [ ] **Step 1: Write failing tests**, ported from GC `internal/brand/brand_test.go` with TR's paths: `TestBrand_TokensMatchSite` (bytes equal `site/src/styles/tokens.css`), `TestBrand_LogoMatchesSiteFavicon` (bytes equal `site/public/favicon.svg`), `TestBrand_FontMatchesSitePackage` (equals `site/node_modules/@fontsource-variable/schibsted-grotesk/files/schibsted-grotesk-latin-wght-normal.woff2`, skipped when `node_modules` is absent, as in GC), `TestBrand_Links` (`""` gives no links; `https://trakt.example/` gives site `https://trakt.example`, privacy `https://trakt.example/privacy`, terms `https://trakt.example/terms`).
- [ ] **Step 2: Run** `go test ./internal/brand/...`; FAIL (package missing).
- [ ] **Step 3: Implement.** Copy the two site files; run `npm ci` in `site/` and copy the font and its OFL license. `brand.go` mirrors GC's.
- [ ] **Step 4: Run** tests and gates; PASS.
- [ ] **Step 5: Screenshots.** Render the consent and error pages with `brand.Branding("https://trakt-mcp.samber.dev")` and the Global Constraints values (a throwaway harness outside the commit), phone 390 px and desktop 1280 px, light and dark, Playwright at deviceScaleFactor 2, next to the landing page hero. The controller sends them to the owner; Task 5's merge waits for approval.
- [ ] **Step 6: Commit** `feat(brand): embed the site design files for the authorization pages`.

### Task 3: Trakt sign-in behind mcpauth

**Files:**
- Create: `internal/traktauth/{upstream.go,upstream_test.go,templates/trakt_error.html}`, `internal/traktauth/trakttest/trakttest.go`

**Interfaces:**
- Consumes: `mcpauth.Upstream`, `Pending`, `FinishResult`; `trakt.NewCodeVerifier() (string, error)`; `(*trakt.Upstream).AuthCodeURL(state, codeVerifier string) string`, `Exchange(ctx, code, codeVerifier string) (store.TraktToken, error)`, `Profile(ctx, accessToken string) (trakt.Profile, error)`; `(*store.Store).UpsertUser(ctx, traktID, slug string)`, `SaveTraktToken(ctx, userID string, tok store.TraktToken) error`.
- Produces:
  - `traktauth.New(st *store.Store, up *trakt.Upstream, log *slog.Logger) *Upstream`; `(*Upstream).UsePages(p Pages)`; `type Pages interface{ RenderPage(w http.ResponseWriter, r *http.Request, status int, name string, data any) }`; `traktauth.PageTemplates() fs.FS`.
  - `trakttest.New(t *testing.T, baseURL string) *Fake`; `(*Fake).Handler() http.Handler`; `(*Fake).Config(redirectURL string) trakt.UpstreamConfig` (auth, token, revoke and API URLs under `baseURL`); `SetAccount(traktID, slug string)`; `FailExchange(status int)`; `FailProfile(status int)`; `DenyNext()` (the authorize page redirects back with `error=access_denied`); `Revoked() []string`; constants `ClientID`, `ClientSecret`. The authorize page redirects at once to the `redirect_uri` with a code and the `state`.

- [ ] **Step 1: Write failing tests** in `upstream_test.go`, each refusal asserting status, page text, the CSP header, no user stored, and no Trakt token or code in the captured logs:
  - `TestStart_RedirectsToTraktWithS256`: `state` equals `p.ID`; `code_challenge_method=S256`; `code_challenge` is base64url(SHA-256) of the verifier kept in app data.
  - `TestFinish_StoresUserAndTraktGrant`: returns the user id; the user row has the fake's Trakt id and slug; the stored Trakt token decrypts to the fake's pair.
  - `TestFinish_SlugChangeKeepsUser` (Review Focus): same Trakt id, new slug: same user id, slug updated.
  - `TestFinish_ExchangeFailureShowsPage` (Review Focus): token endpoint answers 401: status 502, title `Trakt sign-in failed`.
  - `TestFinish_ProfileFailureShowsPage`: `users/settings` answers 500: same page.
  - `TestFinish_WithoutStartDataFails`: empty app data: status 500, title `Something went wrong`, logged at error with the kind.
  - `TestFinish_NoPagesWritesNothing`: before `UsePages`, a refusal writes nothing and returns an error.
- [ ] **Step 2: Run** `go test ./internal/traktauth/...`; FAIL.
- [ ] **Step 3: Implement.** Start stores `{"verifier": ...}` as app data and redirects (303) to `AuthCodeURL(p.ID, verifier)`. Finish exchanges, reads the profile, upserts the user, replaces the Trakt grant, returns `FinishResult{UserID}`. Pages: `Trakt sign-in failed` / `Trakt did not complete the sign-in. Start again from your assistant.` (502); `Something went wrong` / `The server could not complete the sign-in. Start again from your assistant.` (500). `trakt_error.html` is GC's `google_error.html` card with the adapter's title and message. Logs use the `traktauth:` prefix.
- [ ] **Step 4: Run** tests and gates; PASS.
- [ ] **Step 5: Commit** `feat(traktauth): sign in with Trakt behind the shared authorization server`.

### Task 4: Auth metrics

**Files:**
- Modify: `internal/obs/metrics.go`, `internal/obs/metrics_test.go`

**Interfaces:**
- Produces: `func (m *Metrics) Auth() mcpauth.Metrics`: `ClientAuth(result)`, `KeySetFetch(result)`, `DocumentRefused(reason)` increment the three new counters; `Grant(kind)` increments the existing `oauth_grants_total{kind}`. Nil-safe like the other methods.

- [ ] **Step 1: Write failing tests**: `TestMetrics_AuthCounts` (each method increments `trakt_mcp_oauth_client_auth_total{result="ok"}`, `trakt_mcp_oauth_key_set_fetches_total{result="stale"}`, `trakt_mcp_oauth_documents_refused_total{reason="status_404"}`, `trakt_mcp_oauth_grants_total{kind="refresh_token"}` by one); `TestMetrics_AuthNilSafe`.
- [ ] **Step 2: Run**; FAIL.
- [ ] **Step 3: Implement** with GC's help texts and label names (`result`, `reason`, `kind`).
- [ ] **Step 4: Run** tests and gates; PASS.
- [ ] **Step 5: Commit** `feat(obs): count client auth, key-set fetches and refused documents`.

### Task 5: Switch trakt-mcp to mcpauth

**Files:**
- Create: `internal/store/migrations/003_mcpauth_switch.sql`, `cmd/trakt-mcp/{app_test.go,conformance_test.go}`
- Modify: `cmd/trakt-mcp/serve.go`, `internal/store/{store.go,users.go}`, `internal/web/server.go`, `internal/tools/{server.go,registry.go,harness_test.go}`, `internal/jobs/jobs.go`, `internal/config/config.go`, and their tests
- Delete: `internal/oauth/`, `internal/store/oauth.go`, `internal/store/oauth*_test.go` (migrations 001 and 002 stay: migrations are never deleted)

**Interfaces:**
- Consumes: Tasks 1 to 4.
- Produces: `(*store.Store).AuthStore(now func() time.Time) *mcpauth.Store`; `authConfig(cfg config.Config, kr *crypto.Keyring, log *slog.Logger, metrics *obs.Metrics) mcpauth.Config`; `appDeps{cfg, auth, st, authStore, trakt trakt.UpstreamConfig, log, metrics, metricsHandler}`; `newApp(d appDeps) (*app, error)` with `app{handler, trakt *trakt.Upstream, limiter}`; `web.AuthServer interface{ Mount(*http.ServeMux) }`; `jobs.Run(ctx, st *store.Store, auth *mcpauth.Store, rv Revoker, now func() time.Time)`.

- [ ] **Step 1: Write failing tests**:
  - `TestConformanceTR`: `conformance.Run` with a factory returning `newTestApp(t, opts).srv`: the real `newApp` at an httptest URL, the fake Trakt mounted on the same origin under `/fake-trakt` (the suite's browser follows same-origin redirects only), the auth store opened with `opts.Now`, `opts` passed to `mcpauth.New` unchanged apart from `Issuer` and `Resource`, `EnableDCR` mapped onto TR's config.
  - `TestMigration003KeepsDCRClients` (Review Focus): a database migrated to 002 holding one DCR client without `auth_method` in its metadata, one with `"auth_method":"none"`, one CIMD client, tokens, a pending row, a `jti` row, and a user with a Trakt token. After `store.Open`: both DCR clients are in `auth_clients` (`source` `dcr`, method `none`, same name, redirect URIs, `created_at`); the CIMD client is not; the four old tables are gone; the user and Trakt token remain; reopening raises no `ErrUnknownMigration`.
  - `TestStore_UnknownAuthMigrationRefused`: a database recording `mcpauth/999_future.sql` fails `Open` with `ErrUnknownMigration` and is left as it was.
  - `TestDeleteUser_RemovesAuthRows` and `TestPurge_DeletesAuthRowsOfPurgedUser` (Review Focus): the user's `auth_tokens` rows are gone after the delete and after the inactive-user purge.
  - `TestApp_UserIDReachesTools`: DCR registration, consent, fake Trakt, code exchange, then an MCP call to a read tool: the Trakt API request carries the user's stored Trakt access token, and the tool-call log line carries the user id `traktauth` returned.
  - `TestApp_MCPChallengeOnEveryMethod`: unauthenticated `GET` and `DELETE /mcp` answer 401 with `resource_metadata` in `WWW-Authenticate`.
  - `TestApp_TraktAccessDeniedShowsPage` (Review Focus): `DenyNext()`, then the callback answers 403 with the package's `Access declined` page and no user row exists.
  - `TestAuthConfig_SecretsFromKeyring`: with keyring `new,old`, `Secret` and `RotatedSecrets` equal `kr.HMACSecrets("mcpauth-secret")`; `CallbackPath` is `/oauth/trakt/callback`, `Scope` `trakt`, `RefreshTTL` 180 days.
  - `TestConfig_BaseURLMustBeOrigin`: a `--base-url` with a path, query, fragment or user fails `Load`; a trailing slash passes (port GC's check).
- [ ] **Step 2: Run** `go test ./...`; the new tests FAIL.
- [ ] **Step 3: Implement**, following GC's switch file by file:
  - `store.Open` refuses unknown versions across both sets before any migration, then runs `mcpauth.Migrate` before the app's migrations. `003_mcpauth_switch.sql` is GC's SQL.
  - `deleteUserChildren` loses `oauth_tokens`; every user deletion (`DeleteUser`, `DeleteUserIfRefresh`, `DeleteUserIfInactive`) runs the list, then `DeleteUserRows`, in its transaction. The inactive purge keeps its guard on the Trakt refresh token.
  - `serve.go`: constants `traktCallbackPath`, `authScope`, `authScopeSentence`, `authNextStep`, `refreshTokenTTL`, `authSecretLabel`; `authConfig`, `appDeps`, `newApp` as in GC; the Trakt upstream's redirect URL is `Issuer + CallbackPath`; `runServe` keeps `metrics.Transport`, the jobs and `waitRefreshes`.
  - `jobs.Run`: hourly `auth.DeleteExpired`; daily `auth.PurgeUnusedClients` with today's thresholds (180 days unused, 24 h never used).
  - `web.New` takes `AuthServer`; `/mcp` is registered for every method, so the bearer check answers any unauthenticated request.
  - `tools`: `mcpauth.UserID` and `authSrv.Verifier()`; the test verifier sets the `TokenInfo.Extra` key `mcpauth.UserID` reads.
  - `config`: `--base-url` must be an origin.
  - Delete the old packages and files listed above.
- [ ] **Step 4: Run** all gates. In the report, list every behaviour change users or operators will notice beyond the reconnect, checked against the controller's baseline conformance report.
- [ ] **Step 5: Commit** `feat(auth)!: move trakt-mcp to the shared mcpauth package`, with a body naming the one-time reconnect.

### Task 6: Documentation

**Files:**
- Modify: `docs/security.md`, `docs/self-hosting.md`, `README.md`, `CLAUDE.md`

- [ ] **Step 1: `docs/security.md`**: GC's sections (Accepted clients, Security floor, Tokens and refresh, Trakt sign-in, Tools and logs), the standard's rules from the package README, TR's own bullets kept (single-use Trakt refresh, tool argument patterns, untrusted comment text, inactive purge, rate limits).
- [ ] **Step 2: `docs/self-hosting.md`**: an upgrade note like GC's (back up first; `003_mcpauth_switch.sql` is one-way; one reconnect; `--base-url` origin only; new metrics; `mcpauth:` and `traktauth:` log prefixes instead of `oauth:`; the "Trakt access not granted" page and its retry link replaced by "Access declined"); `--base-url` row says "without a path"; a "Metrics" section listing every `trakt_mcp_` metric with its labels and values; key rotation step 4 worded as in GC.
- [ ] **Step 3: `README.md`**: the one-reconnect note in the connect section.
- [ ] **Step 4: `CLAUDE.md`**: package map (drop `internal/oauth`; add `internal/traktauth`, `trakttest`, `internal/brand`; store and jobs lines as in GC); the CIMD, DCR, `private_key_jwt`, PKCE, RFC 9207, RFC 8707 and RFC 9728 entries become one OAuth jargon block pointing to `internal/mcpauth/README.md`, with TR's values (scope `trakt`, refresh 180 days, DCR behind `--enable-dcr`, callback `/oauth/trakt/callback`); conventions: deletion through `deleteChildRows` and `DeleteUserRows`, never hold a store transaction across a call into `mcpauth`, metrics in sync with the `docs/self-hosting.md` table.
- [ ] **Step 5: Verify** `grep -rn "internal/oauth\|oauth\.UserID\|oauth_tokens" --include=*.go --include=*.md . | grep -v docs/superpowers` prints nothing.
- [ ] **Step 6: Commit** `docs: describe the shared authorization server and the one-time reconnect`.

---

## After this plan

- Final whole-branch review, then the owner decides on the pull request (draft) once the Task 2 screenshots are approved.
- Plan 3 (car-mcp, `tesla/internal/mcpauth`): same copy, the Tesla adapter with its e-mail app step and `/web/login` through `BeginSignIn`, namespace `tesla_mcp`, metric renames.
