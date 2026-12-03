package trakttest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/samber/trakt-mcp/internal/traktauth/trakttest"
)

const (
	// redirectURI is where the fake sends the browser back; nothing serves it.
	redirectURI = "https://mcp.example.com/oauth/trakt/callback"
	// state is the sign-in id the fake must send back unchanged.
	state = "state-1"
	// challenge is RFC 7636 appendix B's S256 challenge; the fake checks it only at
	// the exchange.
	challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	// firstToken and secondToken are revoked in this order.
	firstToken  = "token-1"
	secondToken = "token-2"

	// Request fields the fake reads (RFC 6749, RFC 7009).
	fieldClientID     = "client_id"
	fieldClientSecret = "client_secret"
	fieldToken        = "token"
)

// newFake serves a fake Trakt on a test server and returns it with a client
// that follows no redirect, so each answer's Location can be read.
func newFake(t *testing.T) (*trakttest.Fake, *http.Client) {
	t.Helper()

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	fake := trakttest.New(t, srv.URL)
	mux.Handle("/", fake.Handler())

	client := &http.Client{
		Transport:     srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	return fake, client
}

// authorize sends a valid authorization request and returns the query of
// the URL the fake sends the browser back to.
func authorize(t *testing.T, fake *trakttest.Fake, client *http.Client) url.Values {
	t.Helper()

	q := url.Values{
		"response_type":         {"code"},
		fieldClientID:           {trakttest.ClientID},
		"redirect_uri":          {redirectURI},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}

	status, header := do(t, client, http.MethodGet, fake.Config(redirectURI).AuthURL+"?"+q.Encode(), nil)
	if status != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", status)
	}

	loc, err := url.Parse(header.Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}

	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != redirectURI {
		t.Fatalf("authorize redirects to %s, want %s", got, redirectURI)
	}

	return loc.Query()
}

// revoke posts body to the fake's revoke endpoint and returns the status.
func revoke(t *testing.T, fake *trakttest.Fake, client *http.Client, body map[string]string) int {
	t.Helper()

	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}

	status, _ := do(t, client, http.MethodPost, fake.Config(redirectURI).RevokeURL, b)

	return status
}

// do sends one request, closes the answer's body and returns its status and
// header.
func do(t *testing.T, client *http.Client, method, target string, body []byte) (int, http.Header) {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	return resp.StatusCode, resp.Header
}

// TestDenyNext: DenyNext ends the next authorization alone in access_denied,
// with the state and no code; the one after it gets a code again.
func TestDenyNext(t *testing.T) {
	t.Parallel()

	fake, client := newFake(t)

	fake.DenyNext()

	denied := authorize(t, fake, client)
	if denied.Get("error") != "access_denied" || denied.Get("state") != state || denied.Has("code") {
		t.Errorf("denied answer = %v, want error=access_denied with the state and no code", denied)
	}

	granted := authorize(t, fake, client)
	if granted.Get("code") == "" || granted.Get("state") != state || granted.Has("error") {
		t.Errorf("next answer = %v, want a code with the state and no error", granted)
	}
}

// TestRevoke: the revoke endpoint records the tokens a known client revokes,
// in order, and refuses an unknown client, a missing token or a revoke
// failed by FailRevoke without recording anything. Revoked returns a copy.
func TestRevoke(t *testing.T) {
	t.Parallel()

	fake, client := newFake(t)

	if got := fake.Revoked(); len(got) != 0 {
		t.Fatalf("Revoked before any call = %v, want none", got)
	}

	refused := map[string]map[string]string{
		"unknown client": {fieldClientID: "other", fieldToken: firstToken},
		"wrong secret":   {fieldClientID: trakttest.ClientID, fieldClientSecret: "wrong", fieldToken: firstToken},
		"no token":       {fieldClientID: trakttest.ClientID},
	}
	for name, body := range refused {
		if status := revoke(t, fake, client, body); status != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, status)
		}
	}

	fake.FailRevoke(http.StatusServiceUnavailable)

	failing := map[string]string{fieldClientID: trakttest.ClientID, fieldToken: firstToken}
	if status := revoke(t, fake, client, failing); status != http.StatusServiceUnavailable {
		t.Errorf("FailRevoke: status = %d, want 503", status)
	}

	fake.FailRevoke(0)

	if got := fake.Revoked(); len(got) != 0 {
		t.Fatalf("Revoked after refused calls = %v, want none", got)
	}

	// The client secret is optional, as at Trakt.
	for _, body := range []map[string]string{
		{fieldClientID: trakttest.ClientID, fieldClientSecret: trakttest.ClientSecret, fieldToken: firstToken},
		{fieldClientID: trakttest.ClientID, fieldToken: secondToken},
	} {
		if status := revoke(t, fake, client, body); status != http.StatusOK {
			t.Fatalf("revoke %s: status = %d, want 200", body[fieldToken], status)
		}
	}

	got := fake.Revoked()
	if want := []string{firstToken, secondToken}; !slices.Equal(got, want) {
		t.Fatalf("Revoked = %v, want %v", got, want)
	}

	got[0] = "changed"

	if again := fake.Revoked(); again[0] != firstToken {
		t.Errorf("Revoked shares its slice: %v", again)
	}
}
