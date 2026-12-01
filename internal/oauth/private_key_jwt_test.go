package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"

	"github.com/samber/trakt-mcp/internal/store"
)

const (
	// pkClientID is a private_key_jwt client whose keys are inline, so the tests
	// never fetch a document.
	pkClientID = "https://chatgpt.test/oauth/client.json"
	pkKeyID    = "k1"
	// assertionType is the client_assertion_type of RFC 7523.
	assertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	// assertionLifetime is a realistic client assertion lifetime.
	assertionLifetime = time.Minute
	jtiBytes          = 16
	// paramCodeVerifier is the PKCE verifier form field.
	paramCodeVerifier = "code_verifier"
)

// assertionSpec describes one client assertion; zero fields take valid values.
type assertionSpec struct {
	key      *ecdsa.PrivateKey
	alg      jose.SignatureAlgorithm
	kid      string
	iss, sub string
	aud      any
	lifetime time.Duration
	jti      string
	noJTI    bool
	// expired signs an assertion that ended a minute ago.
	expired bool
}

type pkEnv struct {
	*env
	key *ecdsa.PrivateKey
}

func newPKEnv(t *testing.T) *pkEnv {
	t.Helper()

	e := newEnv(t)
	key := ecKey(t)

	err := e.st.SaveClient(context.Background(), &store.OAuthClient{
		ID: pkClientID, Kind: store.ClientKindCIMD, Name: "Signed client",
		RedirectURIs: []string{testRedirect},
		AuthMethod:   store.AuthMethodPrivateKeyJWT, SigningAlg: testAlgES,
		JWKS:      &jose.JSONWebKeySet{Keys: []jose.JSONWebKey{publicJWK(key, pkKeyID)}},
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("SaveClient: %v", err)
	}

	return &pkEnv{env: e, key: key}
}

// ecKey384 is a P-384 key: the only kind that can sign ES384, an algorithm the
// registered client did not choose.
func ecKey384(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	return k
}

func randomJTI(t *testing.T) string {
	t.Helper()

	b := make([]byte, jtiBytes)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand: %v", err)
	}

	return hex.EncodeToString(b)
}

// withDefaults fills every field a test left zero with a valid value.
func (spec assertionSpec) withDefaults(e *pkEnv) assertionSpec {
	if spec.key == nil {
		spec.key = e.key
	}

	if spec.alg == "" {
		spec.alg = jose.ES256
	}

	if spec.kid == "" {
		spec.kid = pkKeyID
	}

	if spec.iss == "" {
		spec.iss = pkClientID
	}

	if spec.sub == "" {
		spec.sub = pkClientID
	}

	if spec.aud == nil {
		spec.aud = testBaseURL + pathToken
	}

	if spec.lifetime == 0 {
		spec.lifetime = assertionLifetime
	}

	if spec.jti == "" && !spec.noJTI {
		spec.jti = randomJTI(e.t)
	}

	return spec
}

// assertion signs a client assertion for the token endpoint.
func (e *pkEnv) assertion(spec assertionSpec) string {
	e.t.Helper()

	spec = spec.withDefaults(e)

	now := time.Now()
	exp := now.Add(spec.lifetime)

	if spec.expired {
		now, exp = now.Add(-2*time.Minute), now.Add(-time.Minute)
	}

	claims := map[string]any{
		"iss": spec.iss, "sub": spec.sub, "aud": spec.aud,
		"iat": now.Unix(), "exp": exp.Unix(),
	}
	if !spec.noJTI {
		claims["jti"] = spec.jti
	}

	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: spec.alg, Key: spec.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", spec.kid),
	)
	if err != nil {
		e.t.Fatalf("signer: %v", err)
	}

	raw, err := jwt.Signed(signer).Claims(claims).CompactSerialize()
	if err != nil {
		e.t.Fatalf("sign: %v", err)
	}

	return raw
}

// authCodeFor runs the browser part of the flow for clientID.
func (e *pkEnv) authCodeFor(clientID string, p pkce) string {
	e.t.Helper()

	params := authorizeParams(p)
	params.Set(paramClientID, clientID)

	cp := e.authorize(params)

	rec := e.callback(e.approve(cp), cp.cookie)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("callback status = %d, body %s", rec.Code, rec.Body)
	}

	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		e.t.Fatalf("parse Location: %v", err)
	}

	code := loc.Query().Get(paramCode)
	if code == "" {
		e.t.Fatalf("no code in %s", loc)
	}

	return code
}

// exchangeForm is a code exchange form; assertion "" sends none.
func (e *pkEnv) exchangeForm(p pkce, assertion string) url.Values {
	e.t.Helper()

	form := url.Values{
		paramGrantType: {grantAuthorizationCode}, paramCode: {e.authCodeFor(pkClientID, p)},
		paramRedirectURI: {testRedirect}, paramClientID: {pkClientID}, paramCodeVerifier: {p.verifier},
	}

	if assertion != "" {
		form.Set("client_assertion_type", assertionType)
		form.Set("client_assertion", assertion)
	}

	return form
}

func (e *pkEnv) refreshForm(refreshToken, assertion string) url.Values {
	form := url.Values{paramGrantType: {grantRefreshToken}, grantRefreshToken: {refreshToken}, paramClientID: {pkClientID}}

	if assertion != "" {
		form.Set("client_assertion_type", assertionType)
		form.Set("client_assertion", assertion)
	}

	return form
}

func TestPrivateKeyJWT_ExchangeRefreshAndRevoke(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)
	p := newPKCE()

	code, tr := e.token(e.exchangeForm(p, e.assertion(assertionSpec{})))
	if code != http.StatusOK || tr.AccessToken == "" || tr.RefreshToken == "" {
		t.Fatalf("exchange: status %d, %+v", code, tr)
	}

	code, tr2 := e.token(e.refreshForm(tr.RefreshToken, e.assertion(assertionSpec{})))
	if code != http.StatusOK || tr2.AccessToken == "" {
		t.Fatalf("refresh: status %d, %+v", code, tr2)
	}

	// Revocation authenticates the client the same way.
	rev := url.Values{"token": {tr2.RefreshToken}, paramClientID: {pkClientID}}

	if rec := e.postForm("/oauth/revoke", rev); rec.Code == http.StatusOK {
		t.Errorf("revocation without an assertion succeeded")
	}

	rev.Set("client_assertion_type", assertionType)
	rev.Set("client_assertion", e.assertion(assertionSpec{}))

	if rec := e.postForm("/oauth/revoke", rev); rec.Code != http.StatusOK {
		t.Errorf("revocation with an assertion: status %d, body %s", rec.Code, rec.Body)
	}

	if code, _ := e.token(e.refreshForm(tr2.RefreshToken, e.assertion(assertionSpec{}))); code == http.StatusOK {
		t.Error("refresh token still works after revocation")
	}
}

func TestPrivateKeyJWT_RefusesBadAssertions(t *testing.T) {
	t.Parallel()

	other := ecKey(t)

	tests := []struct {
		name string
		spec assertionSpec
		// raw replaces the signed assertion when set.
		raw string
	}{
		{name: "signed by another key", spec: assertionSpec{key: other}},
		{name: "unknown kid", spec: assertionSpec{kid: "nope"}},
		{name: "algorithm other than the registered one", spec: assertionSpec{alg: jose.ES384, key: ecKey384(t)}},
		{name: "expired", spec: assertionSpec{expired: true}},
		{name: "wrong audience", spec: assertionSpec{aud: testBaseURL + "/oauth/other"}},
		{name: "audience is another server", spec: assertionSpec{aud: "https://evil.example.com/oauth/token"}},
		{name: "issuer is another client", spec: assertionSpec{iss: "https://other.example.com/c.json"}},
		{name: "subject is another client", spec: assertionSpec{sub: "https://other.example.com/c.json"}},
		{name: "no jti", spec: assertionSpec{noJTI: true}},
		{name: "lifetime past the cap", spec: assertionSpec{lifetime: time.Hour}},
		{name: "alg none", raw: "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.e30."},
		{name: "garbage", raw: "not.a.jwt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newPKEnv(t)
			assertion := tt.raw

			if assertion == "" {
				assertion = e.assertion(tt.spec)
			}

			code, tr := e.token(e.exchangeForm(newPKCE(), assertion))
			if code == http.StatusOK || tr.AccessToken != "" || tr.Error == "" {
				t.Errorf("accepted: status %d, %+v", code, tr)
			}
		})
	}
}

func TestPrivateKeyJWT_RefusesMissingAssertion(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)

	code, tr := e.token(e.exchangeForm(newPKCE(), ""))
	if code != http.StatusUnauthorized || tr.Error != "invalid_client" || tr.AccessToken != "" {
		t.Errorf("status %d, %+v, want 401 invalid_client", code, tr)
	}
}

func TestPrivateKeyJWT_RefusesReplayedAssertion(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)
	assertion := e.assertion(assertionSpec{})

	if code, tr := e.token(e.exchangeForm(newPKCE(), assertion)); code != http.StatusOK || tr.AccessToken == "" {
		t.Fatalf("first use: status %d, %+v", code, tr)
	}

	code, tr := e.token(e.exchangeForm(newPKCE(), assertion))
	if code == http.StatusOK || tr.AccessToken != "" {
		t.Errorf("replayed assertion accepted: status %d, %+v", code, tr)
	}
}

// TestPrivateKeyJWT_StillRequiresPKCE: signing proves who the client is, not
// that it started the authorization.
func TestPrivateKeyJWT_StillRequiresPKCE(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)
	form := e.exchangeForm(newPKCE(), e.assertion(assertionSpec{}))
	form.Del(paramCodeVerifier)

	if code, tr := e.token(form); code == http.StatusOK || tr.AccessToken != "" {
		t.Errorf("exchange without a verifier: status %d, %+v", code, tr)
	}
}

// TestNoneClientCannotSendAssertion: a public client that adds an assertion is
// refused, so an assertion never downgrades or upgrades a client's method.
func TestNoneClientCannotSendAssertion(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)
	p := newPKCE()

	form := url.Values{
		paramGrantType: {grantAuthorizationCode}, paramCode: {e.authCodeFor(testClientID, p)},
		paramRedirectURI: {testRedirect}, paramClientID: {testClientID}, paramCodeVerifier: {p.verifier},
		"client_assertion_type": {assertionType},
		"client_assertion":      {e.assertion(assertionSpec{iss: testClientID, sub: testClientID})},
	}

	if code, tr := e.token(form); code == http.StatusOK || tr.AccessToken != "" {
		t.Errorf("none client with an assertion accepted: status %d, %+v", code, tr)
	}
}

// TestNoneClientStillWorks keeps the public path intact next to the new one.
func TestNoneClientStillWorks(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)

	if tr := e.exchange(newPKCE()); tr.AccessToken == "" {
		t.Errorf("public client exchange: %+v", tr)
	}
}

// TestPrivateKeyJWT_KeyFetchUsesTheGuardedFetcher: fosite's own fetcher would
// happily read keys over plain http from loopback. The server must never fetch
// from there, so a client pointing jwks_uri at it cannot get signed in.
func TestPrivateKeyJWT_KeyFetchUsesTheGuardedFetcher(t *testing.T) {
	t.Parallel()

	e := newPKEnv(t)

	if _, ok := e.srv.fositeConfig.JWKSFetcherStrategy.(*jwksFetcher); !ok {
		t.Fatalf("fosite key fetcher is %T, want the guarded *jwksFetcher", e.srv.fositeConfig.JWKSFetcherStrategy)
	}

	js := newJWKSServer(t, publicJWK(e.key, pkKeyID))
	// Same keys, but on a plain http listener the guarded fetcher refuses.
	plain := httptest.NewServer(js.srv.Config.Handler)
	t.Cleanup(plain.Close)

	const clientID = "https://http-keys.test/oauth/client.json"

	err := e.st.SaveClient(context.Background(), &store.OAuthClient{
		ID: clientID, Kind: store.ClientKindCIMD, Name: "Plain http keys",
		RedirectURIs: []string{testRedirect},
		AuthMethod:   store.AuthMethodPrivateKeyJWT, SigningAlg: testAlgES,
		JWKSURI:   plain.URL + testJWKSPath,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("SaveClient: %v", err)
	}

	p := newPKCE()
	form := url.Values{
		paramGrantType: {grantAuthorizationCode}, paramCode: {e.authCodeFor(clientID, p)},
		paramRedirectURI: {testRedirect}, paramClientID: {clientID}, paramCodeVerifier: {p.verifier},
		"client_assertion_type": {assertionType},
		"client_assertion":      {e.assertion(assertionSpec{iss: clientID, sub: clientID})},
	}

	if code, tr := e.token(form); code == http.StatusOK || tr.AccessToken != "" {
		t.Errorf("exchange accepted: status %d, %+v", code, tr)
	}

	if got := js.hits.Load(); got != 0 {
		t.Errorf("key server reached %d times", got)
	}
}

// TestPrivateKeyJWT_KeyWithoutUse signs in a client whose key omits "use",
// which RFC 7517 allows, published inline and behind a jwks_uri.
func TestPrivateKeyJWT_KeyWithoutUse(t *testing.T) {
	t.Parallel()

	const keysPath = "/jwks.json"

	for _, inline := range []bool{true, false} {
		name := "jwks_uri"
		if inline {
			name = "inline jwks"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			key := ecKey(t)
			noUse := jose.JSONWebKey{Key: &key.PublicKey, KeyID: pkKeyID, Algorithm: testAlgES}

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == keysPath {
					writeJSON(t, w, jwksJSON(t, noUse))
					return
				}

				doc := docFor(r)
				doc["redirect_uris"] = []string{testRedirect}
				doc[fieldAuthMethod] = store.AuthMethodPrivateKeyJWT
				doc[fieldSigningAlg] = testAlgES

				if inline {
					doc[fieldJWKS] = jwksJSON(t, noUse)
				} else {
					doc[fieldJWKSURI] = "https://" + r.Host + keysPath
				}

				writeJSON(t, w, doc)
			}))
			defer srv.Close()

			e := &pkEnv{env: newEnv(t), key: key}
			e.fetcher = newTestFetcher(t, srv, CIMDOptions{AllowPrivate: true})
			e.srv, e.mux = e.newServer(testBaseURL)

			clientID := srv.URL + testDocPath
			p := newPKCE()
			form := url.Values{
				paramGrantType: {grantAuthorizationCode}, paramCode: {e.authCodeFor(clientID, p)},
				paramRedirectURI: {testRedirect}, paramClientID: {clientID}, paramCodeVerifier: {p.verifier},
				"client_assertion_type": {assertionType},
				"client_assertion":      {e.assertion(assertionSpec{iss: clientID, sub: clientID})},
			}

			status, tr := e.token(form)
			if status != http.StatusOK || tr.AccessToken == "" {
				t.Errorf("exchange: status %d, %+v", status, tr)
			}
		})
	}
}
