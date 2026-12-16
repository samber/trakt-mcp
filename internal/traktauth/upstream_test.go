package traktauth_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite" // database/sql driver of the mcpauth store

	"github.com/samber/trakt-mcp/internal/crypto"
	"github.com/samber/trakt-mcp/internal/mcpauth"
	"github.com/samber/trakt-mcp/internal/mcpauth/conformance"
	"github.com/samber/trakt-mcp/internal/store"
	"github.com/samber/trakt-mcp/internal/trakt"
	"github.com/samber/trakt-mcp/internal/traktauth"
	"github.com/samber/trakt-mcp/internal/traktauth/trakttest"
)

const (
	testIssuer   = "https://mcp.example.com"
	testCallback = "/oauth/trakt/callback"
	testScope    = "trakt"
	testSecret   = "0123456789abcdef0123456789abcdef"
	// testPendingID is the sign-in id, sent to Trakt as the state.
	testPendingID = "pending-1"
	// testAuthDSN opens the mcpauth store with foreign keys on, as the app's
	// database does.
	testAuthDSN = "?_pragma=foreign_keys(1)"
	// renamedSlug is the account's slug after a rename on Trakt.
	renamedSlug = "ada-byron"

	titleTraktFailed = "Trakt sign-in failed"
	msgTraktFailed   = "Trakt did not complete the sign-in. Start again from your assistant."
	titleInternal    = "Something went wrong"

	titleMissingRights = "Permissions missing on Trakt"
	retryButtonLabel   = "Authorize on Trakt again"
	msgInternal        = "The server could not complete the sign-in. Start again from your assistant."

	// logRevoked and logRevokeFailed report the revoke after a failed sign-in.
	logRevoked      = "traktauth: revoked a failed sign-in's grant at trakt"
	logRevokeFailed = "traktauth: trakt revoke of a failed sign-in's grant failed"
	// pathSettings is the Trakt API path of the profile lookup.
	pathSettings = "/users/settings"
	// rawDSN opens a second connection on the store's file while the store
	// holds its own.
	rawDSN = "?_pragma=busy_timeout(5000)"
	// refuseTokenSaves makes every write of a Trakt token row fail, after the
	// user row is saved.
	refuseTokenSaves = `CREATE TRIGGER refuse_token_save BEFORE INSERT ON trakt_tokens
		BEGIN SELECT RAISE(ABORT, 'token save refused'); END`

	// secondAccess and secondRefresh are the pair of a later consent, so the
	// first sign-in's stored pair stays distinct from it.
	secondAccess  = "trakt-access-second"
	secondRefresh = "trakt-refresh-second"
)

// env is the adapter wired to a fake Trakt, a temporary store and a real
// mcpauth server that renders its pages.
type env struct {
	t       *testing.T
	trakt   *trakttest.Fake
	cfg     trakt.UpstreamConfig
	traktUp *trakt.Upstream
	st      *store.Store
	up      *traktauth.Upstream
	logs    *conformance.LogRecorder
	// browser follows no redirect: each step reads the Location it gets.
	browser *http.Client
	// mux serves the fake at "/"; a test may route one path elsewhere.
	mux *http.ServeMux
	// dbPath is the store's SQLite file.
	dbPath string
}

func newEnv(t *testing.T) *env {
	t.Helper()

	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	kr, err := crypto.ParseKeyring(key)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "db.sqlite")

	st, err := store.Open(t.Context(), dbPath, kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	fake := trakttest.New(t, srv.URL)
	mux.Handle("/", fake.Handler())

	logs := conformance.NewLogRecorder()
	cfg := fake.Config(testIssuer + testCallback)
	cfg.HTTP, cfg.Logger = srv.Client(), logs.Logger()
	traktUp := trakt.NewUpstream(cfg, st)
	up := traktauth.New(st, traktUp, logs.Logger())

	pages, err := mcpauth.New(mcpauth.Config{
		Issuer:        testIssuer,
		Scope:         testScope,
		RefreshTTL:    time.Hour,
		CallbackPath:  testCallback,
		Secret:        []byte(testSecret),
		PageTemplates: traktauth.PageTemplates(),
		Logger:        logs.Logger(),
	}, openAuthStore(t), up)
	if err != nil {
		t.Fatalf("mcpauth.New: %v", err)
	}

	up.UsePages(pages)

	// The browser has its own client: a CheckRedirect set on srv.Client(),
	// which the Trakt client shares, would also stop the API client's
	// redirects.
	browser := &http.Client{
		Transport:     srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	return &env{
		t: t, trakt: fake, cfg: cfg, traktUp: traktUp, st: st, up: up, logs: logs, browser: browser,
		mux: mux, dbPath: dbPath,
	}
}

// openAuthStore opens the mcpauth server's own store on a temporary
// database; the adapter's pages need the server, not its rows.
func openAuthStore(t *testing.T) *mcpauth.Store {
	t.Helper()

	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "auth.db")+testAuthDSN)
	if err != nil {
		t.Fatalf("open auth db: %v", err)
	}

	db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close auth db: %v", err)
		}
	})

	if err := mcpauth.Migrate(t.Context(), db); err != nil {
		t.Fatalf("mcpauth.Migrate: %v", err)
	}

	return mcpauth.OpenStore(db, nil)
}

// recorder is an httptest.ResponseRecorder that also records WriteHeader
// calls: its Code reads 200 both when nothing was written and after an
// explicit WriteHeader(200).
type recorder struct {
	*httptest.ResponseRecorder
	// headerWrites lists the statuses passed to WriteHeader, in order.
	headerWrites []int
}

func (r *recorder) WriteHeader(code int) {
	r.headerWrites = append(r.headerWrites, code)
	r.ResponseRecorder.WriteHeader(code)
}

// wroteNothing reports a response untouched: no WriteHeader, no header, no
// body.
func (r *recorder) wroteNothing() bool {
	return len(r.headerWrites) == 0 && len(r.Header()) == 0 && r.Body.Len() == 0
}

// attempt is one Finish call and what it left.
type attempt struct {
	res mcpauth.FinishResult
	err error
	rec *recorder
	// secrets are the sign-in's Trakt code and PKCE verifier: neither may
	// reach the logs or the page.
	secrets []string
}

// start runs up's Start for a new MCP sign-in named id and returns it with
// the URL it sends the browser to.
func (e *env) start(up *traktauth.Upstream, id string) (*mcpauth.Pending, *url.URL) {
	e.t.Helper()

	p := &mcpauth.Pending{ID: id, Kind: mcpauth.KindMCP}
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, testIssuer+"/oauth/consent", nil)

	if err := up.Start(rec, req, p); err != nil {
		e.t.Fatalf("Start: %v", err)
	}

	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("Start status = %d, want 303", rec.Code)
	}

	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		e.t.Fatalf("parse Location: %v", err)
	}

	return p, loc
}

// callback follows Trakt's sign-in at authURL and returns the callback
// request Trakt sends the browser back with.
func (e *env) callback(authURL *url.URL) *http.Request {
	e.t.Helper()

	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodGet, authURL.String(), nil)
	if err != nil {
		e.t.Fatalf("request: %v", err)
	}

	resp, err := e.browser.Do(req)
	if err != nil {
		e.t.Fatalf("GET authorize: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		e.t.Fatalf("close: %v", err)
	}

	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("fake Trakt answered %d", resp.StatusCode)
	}

	return httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, resp.Header.Get("Location"), nil)
}

// finish runs up's Finish for p on the callback request cb.
func (e *env) finish(up *traktauth.Upstream, p *mcpauth.Pending, cb *http.Request, secrets ...string) attempt {
	e.t.Helper()

	rec := &recorder{ResponseRecorder: httptest.NewRecorder()}
	res, err := up.Finish(rec, cb, p)

	return attempt{res: res, err: err, rec: rec, secrets: append(secrets, cb.URL.Query().Get("code"))}
}

// signInWith runs a whole sign-in through up.
func (e *env) signInWith(up *traktauth.Upstream) attempt {
	e.t.Helper()

	p, authURL := e.start(up, testPendingID)

	return e.finish(up, p, e.callback(authURL), verifierOf(e.t, p))
}

// signIn runs a whole sign-in through the adapter wired to the pages.
func (e *env) signIn() attempt {
	e.t.Helper()

	return e.signInWith(e.up)
}

// verifierOf returns the PKCE verifier Start kept in p.
func verifierOf(t *testing.T, p *mcpauth.Pending) string {
	t.Helper()

	var data struct {
		Verifier string `json:"verifier"`
	}
	if err := json.Unmarshal(p.AppData(), &data); err != nil || data.Verifier == "" {
		t.Fatalf("app data %q holds no verifier (%v)", p.AppData(), err)
	}

	return data.Verifier
}

// s256 is the PKCE S256 challenge of verifier (RFC 7636 §4.2).
func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// user returns the stored user of the fake's account.
func (e *env) user() store.User {
	e.t.Helper()

	u, err := e.st.UserBySlugOrTraktID(e.t.Context(), trakttest.DefaultTraktID)
	if err != nil {
		e.t.Fatalf("user not stored: %v", err)
	}

	return u
}

// wantTraktGrant checks that userID's stored Trakt token decrypts to the
// fake's default pair (trakttest.AccessToken and RefreshToken), with an
// expiry.
func (e *env) wantTraktGrant(userID string) {
	e.t.Helper()

	tok, err := e.st.TraktToken(e.t.Context(), userID)
	if err != nil {
		e.t.Fatalf("TraktToken: %v", err)
	}

	if tok.AccessToken != trakttest.AccessToken || tok.RefreshToken != trakttest.RefreshToken || tok.Expiry.IsZero() {
		e.t.Errorf("trakt token = %+v, want the exchanged pair with an expiry", tok)
	}
}

// wantNoUser checks that no sign-in stored the fake's account.
func (e *env) wantNoUser() {
	e.t.Helper()

	if u, err := e.st.UserBySlugOrTraktID(e.t.Context(), trakttest.DefaultTraktID); !errors.Is(err, store.ErrNotFound) {
		e.t.Errorf("refused user stored: %+v, %v", u, err)
	}
}

// wantSecretsKept checks that no Trakt token, code or verifier reached the
// logs or the page.
func (e *env) wantSecretsKept(a attempt) {
	e.t.Helper()

	secrets := append([]string{trakttest.AccessToken, trakttest.RefreshToken}, a.secrets...)

	for _, secret := range secrets {
		if secret == "" {
			continue
		}

		for _, r := range e.logs.Records() {
			if r.Contains(secret) {
				e.t.Errorf("log %q %v holds a Trakt secret", r.Message, r.Attrs)
			}
		}

		if strings.Contains(a.rec.Body.String(), secret) {
			e.t.Errorf("page holds a Trakt secret: %s", a.rec.Body)
		}
	}
}

// wantRefused checks a sign-in refused with a page of status showing title
// and message, that stored no user and kept every secret.
func (e *env) wantRefused(a attempt, status int, title, message string) {
	e.t.Helper()

	e.wantRefusedPage(a, status, title, message)
	e.wantNoUser()
}

// wantRefusedPage checks a sign-in refused with a page of status showing
// title and message, that kept every secret.
func (e *env) wantRefusedPage(a attempt, status int, title, message string) {
	e.t.Helper()

	if a.err == nil {
		e.t.Fatal("Finish accepted the sign-in")
	}

	if a.rec.Code != status {
		e.t.Errorf("status = %d, want %d: %s", a.rec.Code, status, a.rec.Body)
	}

	if !strings.Contains(a.rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		e.t.Errorf("page lacks the pages' security headers: %v", a.rec.Header())
	}

	for _, want := range []string{title, message} {
		if !strings.Contains(a.rec.Body.String(), want) {
			e.t.Errorf("page lacks %q: %s", want, a.rec.Body)
		}
	}

	e.wantSecretsKept(a)
}

// wantRevoked checks the tokens revoked at the fake Trakt, in order.
func (e *env) wantRevoked(want ...string) {
	e.t.Helper()

	if got := e.trakt.Revoked(); !slices.Equal(got, want) {
		e.t.Errorf("revoked at Trakt = %v, want %v", got, want)
	}
}

// wantLog checks that a record at level carries message.
func (e *env) wantLog(level slog.Level, message string) {
	e.t.Helper()

	for _, r := range e.logs.Records() {
		if r.Level == level && r.Message == message {
			return
		}
	}

	e.t.Errorf("no %s log %q in %+v", level, message, e.logs.Records())
}

func TestStart_RedirectsToTraktWithS256(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	p, loc := e.start(e.up, testPendingID)
	verifier := verifierOf(t, p)

	if !strings.HasPrefix(loc.String(), e.cfg.AuthURL+"?") {
		t.Errorf("Start sends the browser to %s, want Trakt's consent page %s", loc, e.cfg.AuthURL)
	}

	q := loc.Query()
	for key, want := range map[string]string{
		"state":                 p.ID,
		"response_type":         "code",
		"client_id":             trakttest.ClientID,
		"redirect_uri":          testIssuer + testCallback,
		"code_challenge_method": "S256",
		"code_challenge":        s256(verifier),
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	// A second sign-in gets its own state and verifier.
	other, again := e.start(e.up, "pending-2")
	if again.Query().Get("state") != other.ID || verifierOf(t, other) == verifier ||
		again.Query().Get("code_challenge") == q.Get("code_challenge") {
		t.Errorf("second sign-in: state %q, challenge %q; want its own", again.Query().Get("state"),
			again.Query().Get("code_challenge"))
	}
}

func TestFinish_StoresUserAndTraktGrant(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	a := e.signIn()

	if a.err != nil {
		t.Fatalf("Finish: %v", a.err)
	}

	// The server writes the redirect with its code: Finish writes nothing.
	if !a.rec.wroteNothing() {
		t.Errorf("Finish wrote statuses %v, header %v, body %q", a.rec.headerWrites, a.rec.Header(), a.rec.Body)
	}

	u := e.user()
	if a.res.UserID != u.ID || a.res.AppStep {
		t.Errorf("result = %+v, want user %s", a.res, u.ID)
	}

	if u.TraktID != trakttest.DefaultTraktID || u.TraktSlug != trakttest.DefaultSlug {
		t.Errorf("user = %+v, want Trakt id %s and slug %s", u, trakttest.DefaultTraktID, trakttest.DefaultSlug)
	}

	if bySlug, err := e.st.UserBySlugOrTraktID(t.Context(), trakttest.DefaultSlug); err != nil || bySlug.ID != u.ID {
		t.Errorf("user by slug = %+v, %v; want %s", bySlug, err, u.ID)
	}

	e.wantTraktGrant(u.ID)
	e.wantSecretsKept(a)
	e.wantRevoked()
}

// TestFinish_SlugChangeKeepsUser: an account renamed on Trakt since its last
// sign-in keeps its user id, and its slug follows the rename.
func TestFinish_SlugChangeKeepsUser(t *testing.T) {
	t.Parallel()

	e := newEnv(t)

	first := e.signIn()
	if first.err != nil {
		t.Fatalf("first Finish: %v", first.err)
	}

	e.trakt.SetAccount(trakttest.DefaultTraktID, renamedSlug)

	second := e.signIn()
	if second.err != nil {
		t.Fatalf("second Finish: %v", second.err)
	}

	if second.res.UserID != first.res.UserID {
		t.Errorf("user id = %s after the rename, want %s", second.res.UserID, first.res.UserID)
	}

	if u := e.user(); u.ID != first.res.UserID || u.TraktSlug != renamedSlug {
		t.Errorf("user = %+v, want id %s with slug %s", u, first.res.UserID, renamedSlug)
	}

	if _, err := e.st.UserBySlugOrTraktID(t.Context(), trakttest.DefaultSlug); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old slug still finds a user: %v", err)
	}
}

// TestFinish_ExchangeFailureShowsPage: Trakt's token endpoint refusing the
// code (expired, replayed) or failing ends in the failed-sign-in page, with
// no user stored, the code kept out of the logs and nothing to revoke.
func TestFinish_ExchangeFailureShowsPage(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			e.trakt.FailExchange(status)

			e.wantRefused(e.signIn(), http.StatusBadGateway, titleTraktFailed, msgTraktFailed)
			e.wantLog(slog.LevelWarn, "traktauth: trakt code exchange failed")
			e.wantRevoked()
		})
	}
}

// TestFinish_ProfileFailureShowsPage: a users/settings failure, or a profile
// without a slug, ends in the failed-sign-in page with no user stored, and
// revokes the grant the exchange created.
func TestFinish_ProfileFailureShowsPage(t *testing.T) {
	t.Parallel()

	cases := map[string]func(f *trakttest.Fake){
		"status 401": func(f *trakttest.Fake) { f.FailProfile(http.StatusUnauthorized) },
		"status 500": func(f *trakttest.Fake) { f.FailProfile(http.StatusInternalServerError) },
		"no slug":    func(f *trakttest.Fake) { f.SetAccount(trakttest.DefaultTraktID, "") },
	}

	for name, configure := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			configure(e.trakt)

			e.wantRefused(e.signIn(), http.StatusBadGateway, titleTraktFailed, msgTraktFailed)
			e.wantLog(slog.LevelWarn, "traktauth: trakt profile lookup failed")
			e.wantRevoked(trakttest.AccessToken)
			e.wantLog(slog.LevelInfo, logRevoked)
		})
	}
}

// TestFinish_ProfileForbiddenShowsMissingPermissions: a 403 on the first
// profile read says the permissions are missing, in bold, and revokes the new
// grant. A sign-in built by hand has no authorization request to replay, so
// its page has no retry button.
func TestFinish_ProfileForbiddenShowsMissingPermissions(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.trakt.FailProfile(http.StatusForbidden)

	a := e.signIn()
	e.wantRefused(a, http.StatusForbidden, titleMissingRights, "<strong>access to your Trakt account</strong>")
	e.wantLog(slog.LevelWarn, "traktauth: trakt profile lookup failed")
	e.wantRevoked(trakttest.AccessToken)

	if strings.Contains(a.rec.Body.String(), retryButtonLabel) {
		t.Errorf("page offers a retry without an authorization request: %s", a.rec.Body)
	}
}

// TestFinish_WithoutStartDataFails: a sign-in whose app data lost Start's
// verifier cannot exchange the code; it ends in the internal error page,
// logged at error with the sign-in's kind.
func TestFinish_WithoutStartDataFails(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	started, authURL := e.start(e.up, testPendingID)
	bare := &mcpauth.Pending{ID: started.ID, Kind: mcpauth.KindMCP}

	e.wantRefused(e.finish(e.up, bare, e.callback(authURL), verifierOf(t, started)),
		http.StatusInternalServerError, titleInternal, msgInternal)

	for _, r := range e.logs.Records() {
		if r.Level == slog.LevelError && strings.HasPrefix(r.Message, "traktauth: ") && r.Attrs["kind"] == mcpauth.KindMCP {
			return
		}
	}

	t.Errorf("no traktauth error log with kind %q in %+v", mcpauth.KindMCP, e.logs.Records())
}

// TestFinish_NoPagesWritesNothing: before UsePages, a refused sign-in writes
// nothing, so the server shows its generic page.
func TestFinish_NoPagesWritesNothing(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	bare := traktauth.New(e.st, e.traktUp, e.logs.Logger())
	e.trakt.FailExchange(http.StatusUnauthorized)

	a := e.signInWith(bare)
	if a.err == nil || !a.rec.wroteNothing() {
		t.Errorf("Finish = %v, wrote statuses %v, header %v, body %q; want an error and nothing written",
			a.err, a.rec.headerWrites, a.rec.Header(), a.rec.Body)
	}

	e.wantNoUser()
	e.wantSecretsKept(a)
}

// TestFinish_StoreFailureRevokesGrant: a store failure after the exchange,
// saving the user or the Trakt token, ends in the internal error page and
// revokes the grant the exchange created.
func TestFinish_StoreFailureRevokesGrant(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		breakStore func(e *env)
		log        string
	}{
		"user save": {
			breakStore: func(e *env) {
				if err := e.st.Close(); err != nil {
					e.t.Fatalf("store.Close: %v", err)
				}
			},
			log: "traktauth: upsert user",
		},
		"token save": {
			breakStore: func(e *env) { e.execRaw(refuseTokenSaves) },
			log:        "traktauth: save trakt token",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)
			tc.breakStore(e)

			e.wantRefusedPage(e.signIn(), http.StatusInternalServerError, titleInternal, msgInternal)
			e.wantLog(slog.LevelError, tc.log)
			e.wantRevoked(trakttest.AccessToken)
		})
	}
}

// TestFinish_FailedReSignInKeepsStoredGrant: a user who signs in again and
// fails after the exchange keeps their user row and their stored Trakt
// grant, and only the new consent's grant is revoked. Whether Trakt's revoke
// spares the stored grant is Trakt's half of the contract, which the fake
// cannot model (design spec section 17).
func TestFinish_FailedReSignInKeepsStoredGrant(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		breakStep           func(e *env)
		status              int
		title, message, log string
		level               slog.Level
	}{
		"profile lookup": {
			breakStep: func(e *env) { e.trakt.FailProfile(http.StatusInternalServerError) },
			status:    http.StatusBadGateway, title: titleTraktFailed, message: msgTraktFailed,
			log: "traktauth: trakt profile lookup failed", level: slog.LevelWarn,
		},
		"token save": {
			breakStep: func(e *env) { e.execRaw(refuseTokenSaves) },
			status:    http.StatusInternalServerError, title: titleInternal, message: msgInternal,
			log: "traktauth: save trakt token", level: slog.LevelError,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t)

			first := e.signIn()
			if first.err != nil {
				t.Fatalf("first Finish: %v", first.err)
			}

			e.trakt.SetTokens(secondAccess, secondRefresh)
			tc.breakStep(e)

			again := e.signIn()
			again.secrets = append(again.secrets, secondAccess, secondRefresh)

			e.wantRefusedPage(again, tc.status, tc.title, tc.message)
			e.wantLog(tc.level, tc.log)

			if u := e.user(); u.ID != first.res.UserID {
				t.Errorf("user = %+v, want the first sign-in's %s", u, first.res.UserID)
			}

			e.wantTraktGrant(first.res.UserID)
			e.wantRevoked(secondAccess)
		})
	}
}

// TestFinish_RevokeFailureKeepsPage: a revoke Trakt refuses after a failed
// sign-in is logged at warn without the token, and the page stays the one
// the sign-in's own failure chose.
func TestFinish_RevokeFailureKeepsPage(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	e.trakt.FailProfile(http.StatusInternalServerError)
	e.trakt.FailRevoke(http.StatusServiceUnavailable)

	e.wantRefused(e.signIn(), http.StatusBadGateway, titleTraktFailed, msgTraktFailed)
	e.wantRevoked()

	// The warning carries Trakt's status and the error's kind as attributes;
	// wantRefused checked that it holds no token.
	for _, r := range e.logs.Records() {
		if r.Level == slog.LevelWarn && r.Message == logRevokeFailed {
			if r.Attrs["error.status"] != strconv.Itoa(http.StatusServiceUnavailable) || r.Attrs["error.kind"] != trakt.KindServer.String() {
				t.Errorf("revoke warning %v, want error.status 503 and error.kind %s", r.Attrs, trakt.KindServer)
			}

			return
		}
	}

	t.Errorf("no warning %q in %+v", logRevokeFailed, e.logs.Records())
}

// TestFinish_RevokeOutlivesRequest: a browser that leaves after the exchange
// cancels the request, and with it the profile lookup; the revoke still runs
// and reaches Trakt.
func TestFinish_RevokeOutlivesRequest(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	p, authURL := e.start(e.up, testPendingID)
	ctx, cancel := context.WithCancel(t.Context())

	t.Cleanup(cancel)

	// The profile lookup cancels the callback request, as a closed browser
	// would, and answers once the client has given up.
	e.mux.HandleFunc("GET "+pathSettings, func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	cb := e.callback(authURL).WithContext(ctx)

	e.wantRefused(e.finish(e.up, p, cb, verifierOf(t, p)), http.StatusBadGateway, titleTraktFailed, msgTraktFailed)
	e.wantRevoked(trakttest.AccessToken)
}

// execRaw runs query on the store's file through a connection of its own.
func (e *env) execRaw(query string) {
	e.t.Helper()

	db, err := sql.Open("sqlite", e.dbPath+rawDSN)
	if err != nil {
		e.t.Fatalf("open store file: %v", err)
	}

	defer func() {
		if err := db.Close(); err != nil {
			e.t.Errorf("close store file: %v", err)
		}
	}()

	if _, err := db.ExecContext(e.t.Context(), query); err != nil {
		e.t.Fatalf("exec on store file: %v", err)
	}
}
