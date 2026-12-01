package store

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"

	"github.com/go-jose/go-jose/v3"
	"github.com/ory/fosite"
)

// Compile-time check that clients can authenticate with a signed assertion.
var _ fosite.OpenIDConnectClient = (*OAuthClient)(nil)

const (
	testJWKSURI = "https://client.example.com/jwks.json"
	testKeyID   = "key-1"
	// testAuthMethodBasic is a method the server never supports.
	testAuthMethodBasic = "client_secret_basic"
	testAlgRS256        = "RS256"
)

func testJWKS(t *testing.T) (*jose.JSONWebKeySet, *ecdsa.PublicKey) {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	return &jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: &priv.PublicKey, KeyID: testKeyID, Algorithm: string(jose.ES256), Use: "sig",
	}}}, &priv.PublicKey
}

func TestOAuthClient_DefaultsToPublicNone(t *testing.T) {
	t.Parallel()

	c := &OAuthClient{ID: "id"}

	if !c.IsPublic() {
		t.Error("IsPublic = false for a client with no auth method")
	}

	if got := c.GetTokenEndpointAuthMethod(); got != AuthMethodNone {
		t.Errorf("GetTokenEndpointAuthMethod = %q, want %q", got, AuthMethodNone)
	}
}

func TestOAuthClient_PrivateKeyJWTIsConfidential(t *testing.T) {
	t.Parallel()

	set, _ := testJWKS(t)
	c := &OAuthClient{
		ID: "id", AuthMethod: AuthMethodPrivateKeyJWT, SigningAlg: "ES256",
		JWKSURI: testJWKSURI, JWKS: set,
	}

	if c.IsPublic() {
		t.Error("IsPublic = true for private_key_jwt: fosite would skip client authentication")
	}

	if got := c.GetTokenEndpointAuthMethod(); got != AuthMethodPrivateKeyJWT {
		t.Errorf("GetTokenEndpointAuthMethod = %q", got)
	}

	if got := c.GetTokenEndpointAuthSigningAlgorithm(); got != "ES256" {
		t.Errorf("GetTokenEndpointAuthSigningAlgorithm = %q", got)
	}

	if got := c.GetJSONWebKeysURI(); got != testJWKSURI {
		t.Errorf("GetJSONWebKeysURI = %q", got)
	}

	if c.GetJSONWebKeys() != set {
		t.Error("GetJSONWebKeys did not return the inline key set")
	}

	if got := c.GetHashedSecret(); len(got) != 0 {
		t.Errorf("GetHashedSecret = %q, want empty", got)
	}
}

func TestOAuthClient_NoRequestObjectSupport(t *testing.T) {
	t.Parallel()

	c := &OAuthClient{ID: "id", AuthMethod: AuthMethodPrivateKeyJWT}

	if got := c.GetRequestURIs(); len(got) != 0 {
		t.Errorf("GetRequestURIs = %v, want none", got)
	}

	if got := c.GetRequestObjectSigningAlgorithm(); got != "" {
		t.Errorf("GetRequestObjectSigningAlgorithm = %q, want empty", got)
	}
}

// roundTripClient saves in, reads it back and checks the fields every
// private_key_jwt client shares.
func roundTripClient(t *testing.T, in *OAuthClient) *OAuthClient {
	t.Helper()

	ctx := context.Background()
	s := openTemp(t)

	if err := s.SaveClient(ctx, in); err != nil {
		t.Fatalf("SaveClient: %v", err)
	}

	got, err := s.ClientByID(ctx, in.ID)
	if err != nil {
		t.Fatalf("ClientByID: %v", err)
	}

	if got.AuthMethod != AuthMethodPrivateKeyJWT || got.SigningAlg != in.SigningAlg || got.JWKSURI != in.JWKSURI {
		t.Errorf("got %+v", got)
	}

	if got.IsPublic() {
		t.Error("round-tripped private_key_jwt client is public")
	}

	return got
}

func TestSaveClient_RoundTripsJWKSURI(t *testing.T) {
	t.Parallel()

	got := roundTripClient(t, &OAuthClient{
		ID: "https://a.example.com/c.json", Kind: ClientKindCIMD, Name: "A",
		RedirectURIs: []string{testRedirectURI},
		AuthMethod:   AuthMethodPrivateKeyJWT, SigningAlg: testAlgRS256, JWKSURI: testJWKSURI,
	})

	if got.JWKS != nil {
		t.Errorf("JWKS = %+v, want nil", got.JWKS)
	}
}

func TestSaveClient_RoundTripsInlineJWKS(t *testing.T) {
	t.Parallel()

	set, pub := testJWKS(t)

	got := roundTripClient(t, &OAuthClient{
		ID: "https://b.example.com/c.json", Kind: ClientKindCIMD, Name: "B",
		RedirectURIs: []string{testRedirectURI},
		AuthMethod:   AuthMethodPrivateKeyJWT, SigningAlg: "ES256", JWKS: set,
	})

	if got.JWKS == nil || len(got.JWKS.Keys) != 1 || got.JWKS.Keys[0].KeyID != testKeyID {
		t.Fatalf("JWKS = %+v", got.JWKS)
	}

	gotKey, ok := got.JWKS.Keys[0].Key.(*ecdsa.PublicKey)
	if !ok || !gotKey.Equal(pub) {
		t.Errorf("round-tripped key differs: %#v", got.JWKS.Keys[0].Key)
	}
}

func TestSaveClient_LegacyRowsStayPublic(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	// A row written before the auth-method fields existed carries none of them.
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO oauth_clients (id, kind, metadata) VALUES (?, 'dcr', ?)`,
		"legacy", `{"name":"Old","redirect_uris":["`+testRedirectURI+`"]}`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	got, err := s.ClientByID(ctx, "legacy")
	if err != nil {
		t.Fatalf("ClientByID: %v", err)
	}

	if !got.IsPublic() || got.GetTokenEndpointAuthMethod() != AuthMethodNone {
		t.Errorf("legacy client: public=%v method=%q", got.IsPublic(), got.GetTokenEndpointAuthMethod())
	}
}

func TestSaveClient_RejectsBadAuthConfig(t *testing.T) {
	t.Parallel()

	set, _ := testJWKS(t)

	tests := map[string]*OAuthClient{
		"unknown method": {
			ID: "x", Kind: ClientKindCIMD, AuthMethod: testAuthMethodBasic,
		},
		"private_key_jwt without key source": {
			ID: "x", Kind: ClientKindCIMD, AuthMethod: AuthMethodPrivateKeyJWT, SigningAlg: testAlgRS256,
		},
		"private_key_jwt with both key sources": {
			ID: "x", Kind: ClientKindCIMD, AuthMethod: AuthMethodPrivateKeyJWT, SigningAlg: testAlgRS256,
			JWKSURI: testJWKSURI, JWKS: set,
		},
		"private_key_jwt without algorithm": {
			ID: "x", Kind: ClientKindCIMD, AuthMethod: AuthMethodPrivateKeyJWT, JWKSURI: testJWKSURI,
		},
		"dcr private_key_jwt": {
			ID: "x", Kind: ClientKindDCR, AuthMethod: AuthMethodPrivateKeyJWT, SigningAlg: testAlgRS256,
			JWKSURI: testJWKSURI,
		},
	}

	for name, c := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := openTemp(t)

			if err := s.SaveClient(context.Background(), c); err == nil {
				t.Error("SaveClient accepted an invalid client auth configuration")
			}
		})
	}
}
