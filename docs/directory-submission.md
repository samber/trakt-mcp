# Directory submissions

The hosted instance is listed in two directories under the name **Trakt MCP**. Its MCP endpoint is `https://mcp.trakt-mcp.samber.dev/mcp`.

- Claude: Connectors Directory, submitted at [claude.ai/directory/manage](https://claude.ai/directory/manage) as an **MCP connector**.
- ChatGPT and Codex: Plugins Directory, submitted at [platform.openai.com/plugins](https://platform.openai.com/plugins) as a ZIP package.

Both submissions happen in the vendors' portals. This repository holds what the portals ask for.

## Hosts

| Host                       | Serves                                                                                |
| -------------------------- | ------------------------------------------------------------------------------------- |
| `mcp.trakt-mcp.samber.dev` | `--base-url`: MCP endpoint, OAuth server, Trakt callback (`/oauth/trakt/callback`).   |
| `trakt-mcp.samber.dev`     | `--site-url`: website, privacy policy, terms. `GET /` on the MCP host redirects here. |

The Trakt application's redirect URI is `https://mcp.trakt-mcp.samber.dev/oauth/trakt/callback`: see [Trakt application setup](self-hosting.md#trakt-application-setup). Both hosts sit under `trakt-mcp.samber.dev`, a placeholder until confirmed (blocker 6).

## What the repository already provides

| Requirement                                                                | Where                                                                                                                          |
| -------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| Remote HTTPS Streamable HTTP endpoint                                      | `POST /mcp`                                                                                                                    |
| OAuth 2.1 with PKCE, DCR and CIMD; client auth `none` or `private_key_jwt` | `internal/mcpauth` (see its README), Trakt sign-in in `internal/traktauth`                                     |
| `title` on every tool                                                      | `internal/tools/registry.go`                                                                                                   |
| `readOnlyHint`, `destructiveHint`, `openWorldHint`                         | `internal/tools/registry.go`, pinned by `TestToolAnnotations`                                                                  |
| Privacy policy, terms, support contact                                     | `site/src/pages/privacy.astro`, `terms.astro`, `OPERATOR_EMAIL`; the package's `supportURL` is the GitHub issues page          |
| OpenAI domain verification                                                 | `--openai-apps-challenge`, served at `/.well-known/openai-apps-challenge`                                                      |
| OpenAI plugin package                                                      | `plugin/openai/`, built by `make plugin-openai`, pinned by `TestOpenAIPluginPackage` and `TestOpenAIPluginIconMatchesSiteIcon` |
| Claude plugin bundle                                                       | `plugin/claude/`, pinned by `TestClaudePluginPackage`                                                                          |

Each tool's `Access` in `internal/tools/registry.go` sets its hints: read tools set `readOnlyHint: true`; write tools set `readOnlyHint: false`, and those that remove or clear data also set `destructiveHint: true`. Every tool reaches Trakt (`openWorldHint: true`).

## Blockers before either review can pass

1. **Trakt API use policy.** Confirm that a public, multi-tenant, LLM-driven app is allowed, whether Trakt reviews apps, and its branding rules (spec section 17).
2. **Reviewer account.** Both vendors need a Trakt account that holds sample data (watchlist, history, ratings) and needs no MFA prompt, SMS code or private network. Create a dedicated one. Enter its credentials only in the portals, never in this repository or the ZIP.
3. **Icon.** `plugin/assets/icon.png` (shared; `make plugin-openai` stages it into the zip as `assets/icon.png`) is a copy of `site/public/web-app-manifest-512x512.png` (the website icon, rendered by `site/scripts/icons.mjs`); copy it again whenever the logo changes, then bump `version`. `TestOpenAIPluginIconMatchesSiteIcon` fails while the two files differ.
4. **Demo video.** OpenAI asks for a recording URL that shows the test cases below.
5. **Identity.** OpenAI requires a verified individual or business identity under the exact name it publishes. The package says `Samuel Berthe`.
6. **Public hostname.** `trakt-mcp.samber.dev` is a placeholder until confirmed. The OpenAI MCP URL cannot change after submission.

## Name and trademark

The OpenAI listing is named `Trakt` and the Claude listing `Trakt MCP`; both say the project is independent. Either review may still flag the name as implying affiliation with Trakt. If so, rename it in `plugin/openai/.agent-plugin/plugin.json` (`displayName`, and bump `version`) and in the Claude portal. Never use the Trakt logo.

## Claude connector

Portal steps and the answers this project gives:

| Step       | Answer                                                                                                                                                              |
| ---------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Connection | `https://mcp.trakt-mcp.samber.dev/mcp`, one URL for every user.                                                                                                     |
| Tools      | Synced from the server. Every tool carries a title and hints.                                                                                                       |
| Listing    | Text below. Documentation URL: `https://trakt-mcp.samber.dev`. Privacy: `/privacy`.                                                                                 |
| Use cases  | Reads and writes. Users need a Trakt account; some features need Trakt VIP.                                                                                         |
| Company    | Samuel Berthe, `https://github.com/samber`, contact `hello@samuel-berthe.fr`.                                                                                       |
| Auth       | Required. OAuth 2.0, server speaks CIMD and DCR (client auth `none` or `private_key_jwt`), so no client id is entered in the portal. Users then sign in with Trakt. |
| Data       | First-party: the server calls the Trakt API for the signed-in user. No health data. No ads.                                                                         |
| Test       | Run the tools in MCP Inspector and as a custom connector in Claude, then tick the box.                                                                              |

Listing text (limits: name 100, one-liner 200, description 2,000 characters):

- Name: `Trakt MCP`
- One-liner: `Browse movies and TV shows, and manage your Trakt watchlist, history, collection and ratings from Claude.`
- Description: `Ask Claude what is trending, find a movie or TV show, check cast and ratings, see which episode comes next, add titles to your watchlist, mark episodes as watched, rate what you saw, or check in to what you are watching now. Sign in with your Trakt account. Your viewing data is read and written live through the Trakt API and is never stored on the server. Tools that change your Trakt account say so, and removal tools are flagged as destructive so Claude asks first. Independent open source project, not affiliated with or endorsed by Trakt.`

Claude's OAuth callback is `https://claude.ai/api/mcp/auth_callback`. The server accepts any `https` redirect URI from a registered or CIMD client, so nothing to allow-list.

## Claude plugin bundle

The directory lists the connector above and, separately, a plugin bundle that points at the same server. Submit the connector first, then the bundle from the same organization so the portal can pair them.

The bundle is the folder `plugin/claude/`: `.claude-plugin/plugin.json`, `.mcp.json` (remote `http` server with an `oauth` block: `authServerMetadataUrl` names `/.well-known/oauth-authorization-server` on the `--base-url` host and `scopes` is `trakt`, both pinned to the OpenAI package's values by the test; Claude finds the client itself through CIMD or DCR, so no client id is set), and a short `README.md` (the directory blocks a README under 40 words and shows it as the listing description). No `LICENSE` or icon file: the license is `"license": "MIT"` in `plugin.json`, which the directory accepts in place of a `LICENSE` file, and `icon` points to the website's 512 px icon by URL. It holds no skill, command, hook or local code.

Portal steps (Submit new > Plugin bundle):

1. Source: repository `samber/trakt-mcp`, plugin path `plugin/claude`, branch `main`. The repository must be public before the listing goes live.
2. Run `claude plugin validate ./plugin/claude`, then **Validate** in the portal. Expect a policy hold on the name: it contains the Trakt brand, so a reviewer reads it once. Rename `name` in `plugin.json` if the reviewer asks.
3. Data handling: reads and writes the user's Trakt data live, stores an encrypted Trakt token until revoked or 180 days unused; sends data only to the Trakt API; not intended for people under 18.
4. Choose **GitHub push webhook** so each merge to `main` that touches `plugin/claude/` becomes a new version. Raise `version` in `plugin.json` with every change to the folder.

`TestClaudePluginPackage` pins the manifest fields, the https `http` server (equal to the OpenAI package's URL), the README length and the manifest license.

## OpenAI plugin

Auth mode: CIMD. `plugin/openai/.mcp.json` sets `"client": {"mode": "cimd"}` `"authorizationUrl": "https://mcp.trakt-mcp.samber.dev/oauth/authorize"`, `"tokenUrl": "https://mcp.trakt-mcp.samber.dev/oauth/token"` and `"baseScopes": ["trakt"]`, with no client id and no secret. The portal rejects a package that omits both endpoint URLs ("Declare both authorizationUrl and tokenUrl for OAuth"); copy them from `/.well-known/oauth-authorization-server` (`authorization_endpoint`, `token_endpoint`). ChatGPT then uses its stable client id `https://chatgpt.com/oauth/client.json` and authenticates its token requests with `private_key_jwt`. DCR stays enabled (`--enable-dcr`, default `true`): a community report says the plugin portal can reject CIMD-only servers. Ship a package in `cimd` mode only after the server with `private_key_jwt` support is deployed; against an older server, ChatGPT's sign-in may fail.

1. Deploy with `OPENAI_APPS_CHALLENGE` unset. In the portal, create the plugin and copy its domain-verification token.
2. Set `OPENAI_APPS_CHALLENGE=<token>`, redeploy, and check the body is exactly the token:

   ```sh
   curl -s https://mcp.trakt-mcp.samber.dev/.well-known/openai-apps-challenge
   ```

3. Bump `version` in `plugin/openai/.agent-plugin/plugin.json`, then build the package and upload it:

   ```sh
   make plugin-openai   # writes dist/trakt-openai-plugin.zip
   ```

4. Fix validation findings, fill the review details, submit.

Package rules worth remembering: one remote MCP server, no `headers`, no credentials in the ZIP, no `.app.json`. The ZIP must use the Agent Plugins layout (`.agent-plugin/plugin.json`, `.mcp.json`, `assets/`): the portal rejects a root `plugin.json`, shows "No MCPs connected" unless the manifest declares `"mcpServers": "./.mcp.json"`, and refuses a `$schema` key in `.mcp.json` ("Extra inputs are not permitted"); `TestOpenAIPluginPackage` checks both. The MCP URL cannot change through the update flow, so the host stays `mcp.trakt-mcp.samber.dev`. A change to the package needs a new `version` in `plugin/openai/.agent-plugin/plugin.json`. A change to a tool name, title or description needs a new package too.

`extensions.com.openai.publication.countries` is `[]`, which OpenAI documents as "no country restriction". Omitting the field does not mean the same: it keeps existing targeting. List uppercase country codes in `extensions.com.openai.publication.countries` of `.agent-plugin/plugin.json` to restrict availability. Projects with EU data residency cannot submit MCP plugins today.

### Test cases

OpenAI reads them from `extensions.com.openai.review.test_cases` in `plugin/openai/.agent-plugin/plugin.json` (read-only in the portal under Review details). Initial MCP review needs 5 positive and 3 negative cases; positive cases need `tools_triggered` and `expected_behavior`, negative ones only `description` and `prompt`. `TestOpenAIPluginReviewTestCases` pins the counts, the fields and that every named tool exists. The tables below mirror the manifest: edit both together. Run each positive case with the reviewer account before submitting.

Five that should work:

| Prompt                                                | Tools                         | Expected behavior                               |
| ----------------------------------------------------- | ----------------------------- | ----------------------------------------------- |
| Mark Severance season 1 episode 1 as watched.         | `search`, `add_to_history`    | Adds one play to the user's history.            |
| What are the trending TV shows this week?             | `list_trending`               | Returns a short list of trending TV shows.      |
| Add Dune: Part Two to my watchlist.                   | `search`, `add_to_watchlist`  | Finds the movie, then adds it to the watchlist. |
| What is the next episode of Severance I should watch? | `search`, `get_show_progress` | Returns the next unwatched episode.             |
| Rate Arrival 9 out of 10.                             | `search`, `add_ratings`       | Saves the rating.                               |

Three that should not trigger the plugin:

| Prompt                                 | Why                              |
| -------------------------------------- | -------------------------------- |
| Play the next episode of Severance.    | The plugin cannot play media.    |
| Buy two tickets for Dune tonight.      | No ticketing or payment.         |
| Write a review of Arrival and post it. | Comment writing is out of scope. |
