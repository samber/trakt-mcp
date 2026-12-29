# Security notes

Each instance is its own OAuth 2.1 authorization server toward MCP clients, built on the package `internal/mcpauth`. Its [README](../internal/mcpauth/README.md) is the reference for the rules of the first 3 sections; this page sums them up and adds what is specific to this server.

## Accepted clients

- Clients identify with a Client ID Metadata Document (an `https` client id URL the server fetches) or, with `--enable-dcr` (on by default), through Dynamic Client Registration at `/oauth/register`. ChatGPT's client, for one, is `https://chatgpt.com/oauth/client.json`, with `private_key_jwt`.
- A client is public (PKCE only) or authenticates with `private_key_jwt`, its keys inline (`jwks`) or at a `jwks_uri` on any `https` host. Registrations asking for a client secret are refused.
- Redirect URIs: `https` on any host, `http` on `localhost`, `127.0.0.1` and `::1` with any port, and private-use schemes (`cursor://...`), except `javascript`, `data`, `file`, `vbscript`, `blob`, `about`, `ms-msdt` and `search-ms`. Hosts must be ASCII, with no userinfo and no fragment. Registered and fetched clients may list at most 10 redirect URIs of 2 KiB each and a name of 100 characters.
- A request without `scope` gets the `trakt` scope; unknown scopes are ignored. A request without `resource` still gets a token for `<base-url>/mcp`.
- Clients unused for 180 days, or never used within 24 hours of registering, are purged daily, unless they still hold a live token. A client is used when it gets an authorization code or a refresh token.

## Security floor

- PKCE with S256 on every authorization code; the redirect URI must match a registered one exactly, apart from the host's case and the loopback port.
- The sign-in start (`/oauth/authorize`) refuses, before storing anything, a repeated parameter (`resource` may appear up to 4 times), a `state` over 2 KiB and any other parameter over 4 KiB. Errors before the redirect URI is verified show a page and never redirect.
- Tokens are bound to the `/mcp` resource (RFC 8707): a wrong `resource` answers `invalid_target`. Every authorization response carries the issuer (RFC 9207).
- Client keys: RSA 2048 to 4096 bits or EC P-256, at most 20. Client assertions: at most 8 KiB, `sub` equal to `client_id`, at most 1 hour of lifetime, `aud` the token endpoint or the issuer, each `jti` accepted once per client (stored as a hash). A public client sending an assertion or a secret is refused.
- Client metadata documents and key sets are fetched over HTTPS from public addresses only (SSRF guard), with a 5-second timeout and a 64 KiB cap. A document must come from its client id URL itself: a redirect refuses it. A key set may follow at most 3 redirects, each to `https` and checked the same way. A cached document is served at most 7 days past its expiry while its host is down. It is dropped as soon as the host answers 404, 410 or 400, answers with a redirect, answers 200 with a document this server refuses, or resolves to an address that is not public; the client's tokens then fail until its document is valid again, and work again without a new sign-in.
- The consent page shows the client's name and, in its own box, the host it will redirect you to, so a malicious client cannot pass itself off as Claude without you seeing where you will land. Pages carry no script, cannot be framed, and send no referrer.
- The consent form and Trakt's callback are bound to the browser that started the sign-in by a random value in the `__Host-mcpauth_csrf` cookie: `HttpOnly`, `Secure` and `SameSite=Lax`. Its `__Host-` prefix makes browsers accept it from the base host alone, so no other host of the same domain can set it. A sign-in in progress expires after 10 minutes.
- Endpoints open to anyone (client registration, client metadata fetch, sign-in start) are rate-limited (see "Rate limits") and cap their request bodies at 64 KiB, so a flood cannot fill the database.
- The HTTP server bounds header reads (10 s), the read of a whole request with its body (30 s) and idle connections (120 s).

## Tokens and refresh

- Issued tokens are opaque; the database stores only their signatures, keyed with secrets derived from the encryption keys. Tokens signed before a key rotation keep working while the old key stays listed. Access tokens last 1 hour. Unused refresh tokens expire after 180 days.
- An authorization code works once: a second exchange answers `invalid_grant` and revokes the tokens the first one issued.
- Refresh tokens rotate on every use. A refresh token presented again within 30 seconds of its first use (an assistant retrying after a lost answer) gets a new pair and retires the pair the first use issued. Past those 30 seconds, or after a revocation, reusing a refresh token revokes the whole family: the user signs in again.
- `/oauth/revoke` (RFC 7009) revokes the whole grant from either token.

## Trakt sign-in

- The server signs users in with Trakt using PKCE with S256. Trakt has no granular scopes: a connected user grants full access to their account.
- After the code exchange, the server reads the account's profile to know who signed in. A Trakt account seen for the first time is signed up, a known one is signed in. A new consent always replaces the stored Trakt tokens.
- Refusal pages ("Trakt sign-in failed", "Something went wrong") use the authorization server's layout. A refused sign-in stores no Trakt token.
- A sign-in that fails after Trakt's code exchange (profile lookup, or saving the user or their Trakt token) tries to revoke the new Trakt grant. If Trakt refuses or does not answer within 10 seconds, the server logs a warning and the grant stays until the user removes the application at Trakt.

## Trakt tokens

- Trakt access and refresh tokens are encrypted with AES-256-GCM under a rotatable keyring, bound to the user they belong to (the user id is the additional data). A copy of the database alone does not reveal them. Keys rotate with `genkey` and `rekey`.
- Secrets are read from the environment only, never from flags: `ENCRYPTION_KEYS`, and `TRAKT_CLIENT_SECRET` when set (optional: Trakt deprecated it in favor of PKCE). Printed or logged, the configuration types show `[redacted]` in place of these secrets and of the metrics password.
- Trakt refresh tokens are single-use. Each user has at most 1 refresh in flight in the process, and it stores the new pair before it ends, so concurrent calls share it and never burn the grant. A failed save is tried 3 times, 100 ms apart, and a whole refresh is bounded to 30 seconds.
- When Trakt answers `invalid_grant` to a refresh (grant revoked, or a token already spent), the server deletes the user, unless a new consent replaced the grant meanwhile. The assistant then starts a new sign-in.
- The server never forwards a token it issued to Trakt.

## Hosts and redirects

- Trakt calls go to fixed Trakt endpoints set in code: the API, token and revocation endpoints at `api.trakt.tv`. No flag changes them.
- Each Trakt request is bounded to 30 seconds.
- The Trakt HTTP clients never follow redirects, so a hostile answer cannot move a bearer token or the client secret to another host.

## Rate limits

- Each user has a read bucket (120 a minute by default, `--rate-limit-reads`) and a write bucket (30 a minute, `--rate-limit-writes`), in memory. A user's writes run 1 at a time.
- An application-wide bucket (1200 a minute by default, `--rate-limit-global`) keeps one user from spending the instance's Trakt budget. Every bucket's burst equals its per-minute count, since Trakt counts requests per window. A refused call says when to retry.
- The MCP endpoint takes one JSON-RPC request per HTTP call and refuses a batch (a JSON array body) with a 400, so one request cannot run many calls past the in-flight cap. A request body is capped at 1 MiB (413 above it).
- `--max-in-flight-requests` (1000) caps the MCP requests running at once. Long-lived `subscriptions/listen` streams count in it, so they have their own bounds: `--max-in-flight-streams` (100) across all users, 5 per account, and `--max-stream-lifetime` (1 hour) after which a stream is ended and the client reconnects. A refused stream gets a JSON-RPC error; one account cannot fill the instance's request slots.
- The authorization server's budgets are global and fixed: 5 client registrations a second (burst 20), 20 new sign-ins a second (burst 100), and 5 outbound fetches a second (burst 20) each for client metadata documents and key sets. A spent budget refuses the request: registration answers 429 with `Retry-After`, a sign-in start the "Too many sign-ins" page (also 429).

## Tools

- Tools accept only Trakt slugs (`^[a-z0-9-]+$`), numeric ids and IMDb ids (`^(tt|nm)[0-9]+$`), so no argument can inject a path or query into a Trakt call.
- Comment text from other Trakt users is untrusted. Tool descriptions say so, and the output keeps it in a dedicated field (`untrusted_text`, cut to 1000 characters).
- Write tools change your real Trakt account, and their descriptions say so. Clients see removal and deletion tools flagged as destructive and the read tools flagged as read-only.

## Logs and metrics

- Logs never contain tokens, codes, secrets, request URLs or Trakt response bodies at the default level. Each tool call logs 1 info line with tool, user id, user label (the Trakt slug), duration, status, Trakt status and result count; a failed call adds its error class, with no argument or result. Error details that could quote a client's metadata document or assertion are logged at `debug` only. Every failure returned to a client is logged with its error class and, for a Trakt status or kind, that status or kind, never the text of the error: a failed call on its tool call line, a failed item of a batch or part of an answer on its own `tool item failed` line (with the item index or part name), and every HTTP answer with a status of 400 or more on a `http response failed` line (method, route without query string, status, and the OAuth or JSON-RPC error code of a JSON answer).
- `debug` also logs tool arguments and results: do not use it in production. The server warns at start when the level is `debug`.
- Metrics are off by default. They carry no user or client identifiers and sit behind basic authentication (a password of at least 16 characters).

## Data stored

- The database holds, per user, the Trakt account id and slug, the creation and last-use times, and the encrypted Trakt tokens.
- The authorization server adds its rows: clients, signatures of issued tokens, hashes of client assertion ids, and sign-ins in progress. A sign-in in progress holds the PKCE verifier sent to Trakt, unencrypted, for at most 10 minutes: the verifier is useless without the code Trakt sends only to the user's browser.
- Trakt data never touches disk: history, watchlist, collection, ratings, lists, tool arguments and results pass through memory only.

## Disconnection and erasure

- `trakt-mcp disconnect <trakt-slug-or-id>` revokes the user's Trakt grant, then deletes the user. A failed revoke only warns: the local data goes regardless, and the user can still remove the application at Trakt. A slug held by several users fails without touching any: use the numeric Trakt id.
- Users inactive for 180 days are purged daily: their rows are deleted first, then the Trakt grant is revoked. A user who used the server or reconnected in the meantime is kept.
- Deleting a user, by any path (`disconnect`, the purge, Trakt refusing a refresh), removes every row about them in 1 transaction: the user row, the Trakt tokens and the tokens issued to their assistants. Nothing about them stays in the database.

## Website

- The website is static and served apart from the Go server. Its production builds load Google Tag Manager (container `GTM-WGDBMZKQ`), PostHog (through a first-party proxy host, no session recording) and Ahrefs Web Analytics. They start after the window load event, once the browser is idle; no analytics tag has a `noscript` fallback.
- The site's own events carry a name and nothing else (`connector_url_copy`, `github_click`).
- The Go server serves no page of its own and loads no third-party script; its authorization pages are drawn from the website's design files.

Please report vulnerabilities privately through the repository's **Security** tab, not in a public issue.
