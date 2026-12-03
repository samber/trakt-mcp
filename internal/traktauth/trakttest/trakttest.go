// Package trakttest is a fake of the Trakt endpoints the server calls during
// a sign-in and a disconnect: the authorization page, the token endpoint, the
// revoke endpoint and the API's users/settings. It exists for tests only.
package trakttest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/samber/trakt-mcp/internal/trakt"
)

const (
	// ClientID is the Trakt OAuth client id the fake accepts.
	ClientID = "trakt-client-id"
	// ClientSecret is the Trakt OAuth client secret the fake accepts; a
	// request without one passes too, as at Trakt, which deprecated it for PKCE.
	ClientSecret = "trakt-client-secret" //nolint:gosec // G101: a test value, not a credential

	// AccessToken is the Trakt access token every exchange returns unless a
	// test calls SetTokens.
	AccessToken = "trakt-access-token" //nolint:gosec // G101: a test value, not a credential
	// RefreshToken is the Trakt refresh token paired with AccessToken.
	RefreshToken = "trakt-refresh-token" //nolint:gosec // G101: a test value, not a credential

	// DefaultTraktID is the Trakt user id every sign-in yields unless a test
	// calls SetAccount.
	DefaultTraktID = "1001"
	// DefaultSlug is the Trakt slug of that account.
	DefaultSlug = "ada"

	// Paths the fake serves, relative to its base URL. The API's base URL is
	// the base URL itself.
	pathAuthorize = "/oauth/authorize"
	pathToken     = "/oauth/token" //nolint:gosec // G101: an endpoint path, not a credential
	pathRevoke    = "/oauth/revoke"
	pathSettings  = "/users/settings"

	// accessTokenLifetime is the expires_in of every token response: Trakt's
	// access tokens live one day.
	accessTokenLifetime = 24 * time.Hour
	// maxBodyBytes bounds a request body; the client's are a few hundred bytes.
	maxBodyBytes = 16 << 10

	// Values Trakt's OAuth endpoints read and answer (RFC 6749, RFC 7636).
	grantAuthorizationCode = "authorization_code"
	responseTypeCode       = "code"
	pkceMethodS256         = "S256"
	errAccessDenied        = "access_denied"
	errInvalidGrant        = "invalid_grant"
	errInvalidClient       = "invalid_client"
	errInvalidRequest      = "invalid_request"
	errServerError         = "server_error"
	errUnsupportedGrant    = "unsupported_grant_type"

	// Headers the Trakt API reads on every call.
	headerAPIKey     = "trakt-api-key" //nolint:gosec // G101: a header name, not a credential
	headerAPIVersion = "trakt-api-version"
	headerAuth       = "Authorization"
	// apiVersion is the only Trakt API version.
	apiVersion   = "2"
	bearerPrefix = "Bearer "
)

// grant is what an authorization code stands for.
type grant struct {
	challenge, redirectURI string
}

// Fake is the fake Trakt. Serve its Handler at the base URL given to New.
type Fake struct {
	t    *testing.T
	base string

	mu sync.Mutex
	// traktID and slug are the account behind every access token.
	traktID, slug string
	// accessToken and refreshToken are the pair the next exchange returns.
	// users/settings accepts that access token only.
	accessToken, refreshToken string
	// exchangeStatus, profileStatus and revokeStatus, when non-zero, make the
	// token endpoint, users/settings and the revoke endpoint fail with that
	// status.
	exchangeStatus, profileStatus, revokeStatus int
	// denyNext makes the next authorization request end in access_denied.
	denyNext bool
	codes    map[string]grant
	revoked  []string
}

// New returns a fake whose handler will be served at baseURL (an absolute URL
// with no trailing slash).
func New(t *testing.T, baseURL string) *Fake {
	t.Helper()

	return &Fake{
		t: t, base: baseURL, traktID: DefaultTraktID, slug: DefaultSlug,
		accessToken: AccessToken, refreshToken: RefreshToken, codes: map[string]grant{},
	}
}

// Config is the trakt.UpstreamConfig that reaches the fake, with redirectURL
// as the OAuth callback. HTTP and Logger stay empty for the caller to set.
func (f *Fake) Config(redirectURL string) trakt.UpstreamConfig {
	return trakt.UpstreamConfig{
		ClientID:     ClientID,
		ClientSecret: ClientSecret,
		RedirectURL:  redirectURL,
		AuthURL:      f.base + pathAuthorize,
		TokenURL:     f.base + pathToken,
		RevokeURL:    f.base + pathRevoke,
		APIBaseURL:   f.base,
	}
}

// SetAccount changes the account behind every access token from now on. A
// numeric traktID is Trakt's numeric id; any other value is sent as the
// account's uuid with a null numeric id, which the client reads as the id.
func (f *Fake) SetAccount(traktID, slug string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.traktID, f.slug = traktID, slug
}

// SetTokens makes every later exchange return this pair. From then on the
// fake's users/settings accepts only this access token, so a test can tell
// which pair a sign-in used. Whether Trakt keeps an earlier pair working is
// unverified (design spec section 17); the fake does not model it.
func (f *Fake) SetTokens(accessToken, refreshToken string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.accessToken, f.refreshToken = accessToken, refreshToken
}

// FailExchange makes the token endpoint answer status from now on; 0 restores
// the exchange.
func (f *Fake) FailExchange(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.exchangeStatus = status
}

// FailProfile makes users/settings answer status from now on; 0 restores it.
func (f *Fake) FailProfile(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.profileStatus = status
}

// FailRevoke makes the revoke endpoint answer status from now on, recording
// nothing; 0 restores it.
func (f *Fake) FailRevoke(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.revokeStatus = status
}

// DenyNext makes the next authorization request end as a user refusing the
// app: the browser goes back to redirect_uri with error=access_denied.
func (f *Fake) DenyNext() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.denyNext = true
}

// Revoked returns every token revoked so far, in order.
func (f *Fake) Revoked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.revoked)
}

// Handler serves the fake's endpoints.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathAuthorize, f.serveAuthorize)
	mux.HandleFunc("POST "+pathToken, f.serveToken)
	mux.HandleFunc("POST "+pathRevoke, f.serveRevoke)
	mux.HandleFunc("GET "+pathSettings, f.serveSettings)

	return mux
}

// serveAuthorize signs the browser in at once: it sends it back to
// redirect_uri with the state and a code bound to the request's PKCE
// challenge, or with access_denied after DenyNext.
func (f *Fake) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != responseTypeCode || q.Get("client_id") != ClientID ||
		q.Get("code_challenge_method") != pkceMethodS256 || q.Get("code_challenge") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}

	target, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || !target.IsAbs() || target.Host == "" {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}

	answer := url.Values{"state": {q.Get("state")}}

	f.mu.Lock()
	if f.denyNext {
		f.denyNext = false

		answer.Set("error", errAccessDenied)
	} else {
		code := rand.Text()
		f.codes[code] = grant{challenge: q.Get("code_challenge"), redirectURI: target.String()}
		answer.Set("code", code)
	}
	f.mu.Unlock()

	target.RawQuery = answer.Encode()
	// Like Trakt, the fake sends the browser to the redirect URI it was given;
	// it serves tests only.
	http.Redirect(w, r, target.String(), http.StatusFound) //nolint:gosec // G710: test fake, see above
}

// serveToken exchanges a code from serveAuthorize whose PKCE verifier and
// redirect URI match. A failure set by FailExchange quotes the code in its
// error description, so a test sees whether response bodies reach logs.
func (f *Fake) serveToken(w http.ResponseWriter, r *http.Request) {
	body, ok := f.decodeBody(w, r)
	if !ok {
		return
	}

	code := body["code"]

	f.mu.Lock()
	g, known := f.codes[code]
	// A code works once, failed exchanges included.
	delete(f.codes, code)
	failure, accessToken, refreshToken := f.exchangeStatus, f.accessToken, f.refreshToken
	f.mu.Unlock()

	if failure != 0 {
		f.writeOAuthError(w, failure, oauthErrorFor(failure), "code "+code+" refused")
		return
	}

	if body["grant_type"] != grantAuthorizationCode {
		f.writeOAuthError(w, http.StatusBadRequest, errUnsupportedGrant, "only authorization codes")
		return
	}

	sum := sha256.Sum256([]byte(body["code_verifier"]))
	if !known || !f.clientMatches(body) || body["redirect_uri"] != g.redirectURI ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		f.writeOAuthError(w, http.StatusUnauthorized, errInvalidGrant, "invalid code")
		return
	}

	f.writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"token_type":    "bearer",
		"expires_in":    int64(accessTokenLifetime.Seconds()),
		"scope":         "public",
		"created_at":    time.Now().Unix(),
	})
}

// serveRevoke records the token a known client revokes. A failure set by
// FailRevoke quotes the token in its error description, so a test sees
// whether response bodies reach logs.
func (f *Fake) serveRevoke(w http.ResponseWriter, r *http.Request) {
	body, ok := f.decodeBody(w, r)
	if !ok {
		return
	}

	if !f.clientMatches(body) || body["token"] == "" {
		f.writeOAuthError(w, http.StatusUnauthorized, errInvalidClient, "unknown client")
		return
	}

	if failure := f.recordRevoke(body["token"]); failure != 0 {
		f.writeOAuthError(w, failure, oauthErrorFor(failure), "token "+body["token"]+" refused")
		return
	}

	f.writeJSON(w, http.StatusOK, map[string]any{})
}

// recordRevoke records token as revoked, unless FailRevoke set a failure:
// it returns that status, or 0 once recorded.
func (f *Fake) recordRevoke(token string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.revokeStatus == 0 {
		f.revoked = append(f.revoked, token)
	}

	return f.revokeStatus
}

// serveSettings answers the account behind the current access token. A
// failure set by FailProfile quotes the presented token in its error
// description, so a test sees whether response bodies reach logs.
func (f *Fake) serveSettings(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	failure, traktID, slug, accessToken := f.profileStatus, f.traktID, f.slug, f.accessToken
	f.mu.Unlock()

	auth := r.Header.Get(headerAuth)

	if failure != 0 {
		f.writeOAuthError(w, failure, oauthErrorFor(failure), "token "+auth+" refused")
		return
	}

	if r.Header.Get(headerAPIKey) != ClientID || r.Header.Get(headerAPIVersion) != apiVersion {
		f.writeOAuthError(w, http.StatusForbidden, errInvalidClient, "unknown API key")
		return
	}

	if auth != bearerPrefix+accessToken {
		f.writeOAuthError(w, http.StatusUnauthorized, errInvalidGrant, "invalid token")
		return
	}

	ids := map[string]any{"slug": slug, "trakt": nil, "uuid": traktID}
	if n, err := strconv.ParseInt(traktID, 10, 64); err == nil {
		ids["trakt"], ids["uuid"] = n, "uuid-"+traktID
	}

	f.writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]any{"username": slug, "private": false, "vip": false, "ids": ids},
	})
}

// decodeBody reads a JSON object of strings, the only body shape the client
// sends; it answers 400 and returns false on anything else.
func (f *Fake) decodeBody(w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	var body map[string]string
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&body); err != nil {
		f.writeOAuthError(w, http.StatusBadRequest, errInvalidRequest, "body is not a JSON object of strings")
		return nil, false
	}

	return body, true
}

// clientMatches checks the client id and, when sent, the client secret.
func (f *Fake) clientMatches(body map[string]string) bool {
	secret, sent := body["client_secret"]

	return body["client_id"] == ClientID && (!sent || secret == ClientSecret)
}

// oauthErrorFor names the OAuth error a failing status answers with.
func oauthErrorFor(status int) string {
	if status >= http.StatusInternalServerError {
		return errServerError
	}

	return errInvalidGrant
}

func (f *Fake) writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	f.writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func (f *Fake) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(v); err != nil {
		f.t.Errorf("trakttest: write answer: %v", err)
	}
}
