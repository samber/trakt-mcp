package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/trakt-mcp/internal/config"
	"github.com/samber/trakt-mcp/internal/crypto"
	"github.com/samber/trakt-mcp/internal/mcpauth"
	"github.com/samber/trakt-mcp/internal/mcpauth/conformance"
	"github.com/samber/trakt-mcp/internal/obs"
	"github.com/samber/trakt-mcp/internal/store"
	"github.com/samber/trakt-mcp/internal/traktauth/trakttest"
)

const (
	testKeys = "A:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	// newerKey is the key a rotation puts before testKeys' key.
	newerKey = "B:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	// fakeTraktPrefix is where the fake Trakt is served, on the app's own
	// origin: the conformance browser follows redirects on that origin only,
	// and Trakt's sign-in is one more redirect in the flow.
	fakeTraktPrefix = "/fake-trakt"
	// testRateLimit is generous: no test here exercises the limits.
	testRateLimit = 1000
	// testClientRedirect is the redirect URI of the client the tests register.
	testClientRedirect = "https://client.example.com/callback"
	// fieldClientID and fieldRefreshToken name OAuth request and response fields.
	fieldClientID     = "client_id"
	fieldRefreshToken = "refresh_token"
	// tokenForm is the media type of token requests.
	tokenForm = "application/x-www-form-urlencoded"
	// toolUserStats is a read tool whose one Trakt call needs the user's grant.
	toolUserStats = "get_user_stats"
	// userStatsBody is a non-zero /users/me/stats answer, so the tool needs no
	// second call to tell a VIP account from a free one.
	userStatsBody = `{"movies":{"plays":3,"watched":2,"minutes":240},"ratings":{"total":1,"distribution":{"8":1}}}`
)

// testApp is the server as serve wires it, with Trakt faked.
type testApp struct {
	srv   *httptest.Server
	trakt *trakttest.Fake
	st    *store.Store
	// outer serves the fake Trakt under fakeTraktPrefix and the app
	// elsewhere; a test adds the Trakt API routes its tools call.
	outer *http.ServeMux
	// app serves every path but the fake Trakt's.
	app atomic.Pointer[http.Handler]
	// endStreams closes the built app's draining channel: it ends the
	// long-lived MCP streams and refuses new token refreshes.
	endStreams func()
}

// newTestApp builds the server serve builds, at a new httptest URL, with the
// fake Trakt behind its Trakt sign-in. opts goes to mcpauth.New as given,
// apart from Issuer and Resource, which name the test server.
func newTestApp(t *testing.T, opts mcpauth.Config) *testApp {
	t.Helper()

	a := &testApp{outer: http.NewServeMux()}
	a.srv = httptest.NewServer(a.outer)
	t.Cleanup(a.srv.Close)

	a.trakt = trakttest.New(t, a.srv.URL+fakeTraktPrefix)
	a.outer.Handle(fakeTraktPrefix+"/", http.StripPrefix(fakeTraktPrefix, a.trakt.Handler()))
	a.outer.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*a.app.Load()).ServeHTTP(w, r)
	}))

	a.st = openTestStore(t)

	opts.Issuer = a.srv.URL
	opts.Resource = a.srv.URL + "/mcp"

	base, err := url.Parse(a.srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}

	site, err := url.Parse(testSiteURL)
	if err != nil {
		t.Fatalf("parse site URL: %v", err)
	}

	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	draining, endStreams := newDraining()
	a.endStreams = endStreams

	built, err := newApp(appDeps{
		cfg: config.Config{
			BaseURL: base, SiteURL: site, TraktClientID: trakttest.ClientID, TraktClientSecret: trakttest.ClientSecret,
			EnableDCR: opts.EnableDCR, RateLimitReads: testRateLimit, RateLimitWrites: testRateLimit,
			RateLimitGlobal: testRateLimit,
		},
		auth:      opts,
		st:        a.st,
		authStore: a.st.AuthStore(opts.Now),
		trakt:     a.trakt.Config(""),
		log:       log,
		metrics:   obs.NewMetrics(prometheus.NewRegistry()),
		draining:  draining,
	})
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}

	a.app.Store(&built.handler)

	return a
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()

	kr, err := crypto.ParseKeyring(testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db.sqlite"), kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	return st
}

// servedConfig is the configuration serve loads, for authConfig.
func servedConfig(t *testing.T) config.Config {
	t.Helper()

	site, err := url.Parse(testSiteURL)
	if err != nil {
		t.Fatalf("parse site URL: %v", err)
	}

	return config.Config{BaseURL: &url.URL{Scheme: "https", Host: "trakt-mcp.example.com", Path: "/"}, SiteURL: site, EnableDCR: true}
}

// servedAuthConfig is the authorization config serve builds.
func servedAuthConfig(t *testing.T, log *slog.Logger) mcpauth.Config {
	t.Helper()

	kr, err := crypto.ParseKeyring(testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	return authConfig(servedConfig(t), kr, log, obs.NewMetrics(prometheus.NewRegistry()))
}

// TestAuthConfig_SecretsFromKeyring: the authorization server signs with the
// HKDF secret of the active key and still verifies with the older keys', in
// keyring order, and gets trakt-mcp's scope, callback and refresh lifetime.
func TestAuthConfig_SecretsFromKeyring(t *testing.T) {
	t.Parallel()

	kr, err := crypto.ParseKeyring(newerKey + "," + testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	cfg := authConfig(servedConfig(t), kr, nil, obs.NewMetrics(prometheus.NewRegistry()))

	secret, rotated := kr.HMACSecrets("mcpauth-secret")
	if !slices.Equal(cfg.Secret, secret) || len(cfg.RotatedSecrets) != 1 || !slices.Equal(cfg.RotatedSecrets[0], rotated[0]) {
		t.Errorf("secrets = %x, %x; want the keyring's mcpauth-secret derivations", cfg.Secret, cfg.RotatedSecrets)
	}

	if cfg.CallbackPath != "/oauth/trakt/callback" || cfg.Scope != "trakt" || cfg.RefreshTTL != 180*24*time.Hour {
		t.Errorf("callback %q, scope %q, refresh %v; want /oauth/trakt/callback, trakt, 180 days",
			cfg.CallbackPath, cfg.Scope, cfg.RefreshTTL)
	}

	if cfg.Issuer != "https://trakt-mcp.example.com" || !cfg.EnableDCR {
		t.Errorf("issuer %q, DCR %v; want the base URL without its slash, DCR on", cfg.Issuer, cfg.EnableDCR)
	}

	if cfg.ScopeSentence != authScopeSentence || cfg.NextStep != authNextStep || cfg.Branding.SiteURL != testSiteURL {
		t.Errorf("consent lines %q, %q, site %q", cfg.ScopeSentence, cfg.NextStep, cfg.Branding.SiteURL)
	}
}

// connectClient runs an MCP client's whole sign-in against a and returns its
// access token: registration, consent, Trakt, code exchange.
func connectClient(t *testing.T, a *testApp) string {
	t.Helper()

	clientID := registerClient(t, a.srv.URL)

	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	b := conformance.NewBrowser(t, a.srv.URL)
	back := b.Follow(b.Consent(b.Get("/oauth/authorize?"+authorizeQuery(a, clientID, sum[:]).Encode()), conformance.ActionApprove))

	loc := back.Location()
	if loc == nil || !strings.HasPrefix(loc.String(), testClientRedirect) || loc.Query().Get("code") == "" {
		t.Fatalf("sign-in ended with %d %v, want a code for the client: %s", back.Status, loc, back.Body)
	}

	tok := send(t, http.MethodPost, a.srv.URL+"/oauth/token", tokenForm, url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {testClientRedirect},
		fieldClientID: {clientID}, "code_verifier": {verifier}, "resource": {a.srv.URL + "/mcp"},
	}.Encode(), http.StatusOK)

	access, ok := tok["access_token"].(string)
	if !ok || access == "" {
		t.Fatalf("token response without an access token: %v", tok)
	}

	if refresh, ok := tok[fieldRefreshToken].(string); !ok || refresh == "" {
		t.Fatalf("token response without a refresh token: %v", tok)
	}

	return access
}

// authorizeQuery is the client's authorization request with the PKCE
// challenge sum.
func authorizeQuery(a *testApp, clientID string, sum []byte) url.Values {
	return url.Values{
		"response_type": {"code"}, fieldClientID: {clientID}, "redirect_uri": {testClientRedirect},
		"state": {"client-state-1"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum)},
		"code_challenge_method": {"S256"}, "resource": {a.srv.URL + "/mcp"},
	}
}

func registerClient(t *testing.T, base string) string {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"client_name": "Test client", "redirect_uris": []string{testClientRedirect}, "token_endpoint_auth_method": "none",
	})
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}

	doc := send(t, http.MethodPost, base+"/oauth/register", "application/json", string(body), http.StatusCreated)

	id, ok := doc[fieldClientID].(string)
	if !ok || id == "" {
		t.Fatalf("registration without a client_id: %v", doc)
	}

	return id
}

func send(t *testing.T, method, target, contentType, body string, want int) map[string]any {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Content-Type", contentType)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}

	if resp.StatusCode != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, target, resp.StatusCode, want, raw)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}

	return doc
}

// bearer adds an access token to every request.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)

	return http.DefaultTransport.RoundTrip(r)
}

// callTool opens an MCP session on a with token and calls the tool name
// without arguments; it returns why either failed.
func callTool(t *testing.T, a *testApp, token, name string) error {
	t.Helper()

	return callToolAt(t, a.srv.URL+"/mcp", token, name)
}

// callToolAt is callTool against the MCP endpoint at endpoint.
func callToolAt(t *testing.T, endpoint, token, name string) error {
	t.Helper()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)

	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearer{token: token}},
		MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	defer func() { _ = cs.Close() }()

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}

	if res.IsError {
		return fmt.Errorf("%s answered an error: %+v", name, res.Content)
	}

	return nil
}

// statsAPI is Trakt's /users/me/stats on the fake's prefix; it records the
// Authorization and User-Agent headers of every call.
type statsAPI struct {
	mu     sync.Mutex
	auths  []string
	agents []string
}

func (s *statsAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.auths = append(s.auths, r.Header.Get("Authorization"))
	s.agents = append(s.agents, r.Header.Get("User-Agent"))
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, userStatsBody)
}

func (s *statsAPI) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.auths)
}

func (s *statsAPI) userAgents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.agents)
}

// TestApp_UserAgentOnTraktCalls: a Trakt API call made for a tool names this
// binary and its version, as Trakt asks every application to.
func TestApp_UserAgentOnTraktCalls(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, slog.New(slog.DiscardHandler)))

	stats := &statsAPI{}
	a.outer.Handle("GET "+fakeTraktPrefix+"/users/me/stats", stats)

	if err := callTool(t, a, connectClient(t, a), toolUserStats); err != nil {
		t.Fatal(err)
	}

	want := "trakt-mcp/" + appVersion()
	if got := stats.userAgents(); !slices.Equal(got, []string{want}) {
		t.Errorf("Trakt API calls carried User-Agent %q, want [%q]", got, want)
	}
}

// TestApp_UserIDReachesTools: the user id Trakt's sign-in returned travels in
// the access token to the tool handler, which calls Trakt as that user.
func TestApp_UserIDReachesTools(t *testing.T) {
	t.Parallel()

	logs := conformance.NewLogRecorder()
	a := newTestApp(t, servedAuthConfig(t, logs.Logger()))

	stats := &statsAPI{}
	a.outer.Handle("GET "+fakeTraktPrefix+"/users/me/stats", stats)

	if err := callTool(t, a, connectClient(t, a), toolUserStats); err != nil {
		t.Fatal(err)
	}

	user, err := a.st.UserBySlugOrTraktID(context.Background(), trakttest.DefaultTraktID)
	if err != nil {
		t.Fatalf("signed-in user not stored: %v", err)
	}

	if got := stats.authorizations(); !slices.Equal(got, []string{"Bearer " + trakttest.AccessToken}) {
		t.Errorf("Trakt API calls carried %v, want the user's Trakt access token once", got)
	}

	var logged, statuses []string

	for _, r := range logs.Records() {
		if r.Message == "tool call" {
			logged = append(logged, r.Attrs["user_id"])
			statuses = append(statuses, r.Attrs["trakt_status"])
		}
	}

	if !slices.Equal(logged, []string{user.ID}) {
		t.Errorf("tool call logged user ids %v, want [%s]", logged, user.ID)
	}

	// Trakt's status reaches the log line only through the metrics transport
	// newApp puts on the Trakt client.
	if !slices.Equal(statuses, []string{"200"}) {
		t.Errorf("tool call logged Trakt statuses %v, want [200]", statuses)
	}
}

// TestApp_MCPChallengeOnEveryMethod: an unauthenticated request to /mcp gets
// the RFC 9728 challenge whatever its method, so a client that opens with GET
// still discovers the authorization server.
func TestApp_MCPChallengeOnEveryMethod(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, nil))

	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		req, err := http.NewRequestWithContext(t.Context(), method, a.srv.URL+"/mcp", nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s /mcp: %v", method, err)
		}

		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "resource_metadata=") {
			t.Errorf("%s /mcp = %d %q, want 401 with resource_metadata", method, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
}

// TestApp_MissingPermissionsOffersAuthorizeAgain: a 403 on the profile read
// after the code exchange shows the missing-permissions page, whose button
// replays the client's authorization request.
func TestApp_MissingPermissionsOffersAuthorizeAgain(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, nil))
	a.trakt.FailProfile(http.StatusForbidden)

	clientID := registerClient(t, a.srv.URL)
	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	query := authorizeQuery(a, clientID, sum[:]).Encode()
	b := conformance.NewBrowser(t, a.srv.URL)
	end := b.Follow(b.Consent(b.Get("/oauth/authorize?"+query), conformance.ActionApprove))

	if end.Status != http.StatusForbidden || !strings.Contains(end.Body, "Permissions missing on Trakt") {
		t.Fatalf("callback after a 403 = %d, want 403 with the missing permissions page: %s", end.Status, end.Body)
	}

	m := retryHref.FindStringSubmatch(end.Body)
	if m == nil {
		t.Fatalf("page has no retry button: %s", end.Body)
	}

	// The button replays the client's request: following it reaches the consent page again.
	href := html.UnescapeString(m[1])
	if !strings.HasPrefix(href, a.srv.URL+"/oauth/authorize?") || !strings.Contains(href, fieldClientID+"="+clientID) {
		t.Fatalf("retry link = %q, want the authorization request of %s", href, clientID)
	}

	if again := b.Get(href); again.Status != http.StatusOK || !strings.Contains(again.Body, "consent") {
		t.Fatalf("retry link answered %d, want the consent page: %s", again.Status, again.Body)
	}
}

// retryHref matches the retry button's link in an error page.
var retryHref = regexp.MustCompile(`<a class="button" href="([^"]+)">Authorize on Trakt again`)

// TestApp_TraktAccessDeniedShowsPage: a user who refuses the app on Trakt's
// page gets the authorization server's "Access declined" page, and nothing
// is stored for them.
func TestApp_TraktAccessDeniedShowsPage(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, servedAuthConfig(t, nil))
	a.trakt.DenyNext()

	clientID := registerClient(t, a.srv.URL)
	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	b := conformance.NewBrowser(t, a.srv.URL)
	end := b.Follow(b.Consent(b.Get("/oauth/authorize?"+authorizeQuery(a, clientID, sum[:]).Encode()), conformance.ActionApprove))

	if end.Status != http.StatusForbidden || !strings.Contains(end.Body, "Access declined") {
		t.Fatalf("callback after access_denied = %d, want 403 with the Access declined page: %s", end.Status, end.Body)
	}

	if _, err := a.st.UserBySlugOrTraktID(context.Background(), trakttest.DefaultTraktID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("user lookup after a refusal: err = %v, want ErrNotFound", err)
	}
}
