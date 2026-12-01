package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v3"

	"github.com/samber/trakt-mcp/internal/store"
)

const (
	testJWKSURL = "https://client.example.com/jwks.json"
	testAlgRS   = "RS256"
	testAlgES   = "ES256"
	// testAuthMethodBasic is a method the server never supports.
	testAuthMethodBasic = "client_secret_basic"
	// Document field names read by the auth method logic.
	fieldAuthMethod  = "token_endpoint_auth_method"
	fieldAuthMethods = "token_endpoint_auth_methods_supported"
	fieldSigningAlg  = "token_endpoint_auth_signing_alg"
	fieldJWKSURI     = "jwks_uri"
	fieldJWKS        = "jwks"
)

// chatgptDoc mirrors the document ChatGPT serves at
// https://chatgpt.com/oauth/client.json, with client_id swapped for the test
// server's URL (the fetcher requires client_id to equal the fetch URL).
func chatgptDoc(r *http.Request) map[string]any {
	return map[string]any{
		paramClientID:   "https://" + r.Host + r.URL.Path,
		"client_uri":    "https://chatgpt.com/",
		"redirect_uris": []string{"https://chatgpt.com/connector_platform_oauth_redirect"},
		fieldAuthMethod: store.AuthMethodPrivateKeyJWT,
		fieldAuthMethods: []string{
			store.AuthMethodNone, store.AuthMethodPrivateKeyJWT,
		},
		"grant_types": []string{
			grantAuthorizationCode, grantRefreshToken, "urn:ietf:params:oauth:grant-type:jwt-bearer",
		},
		"response_types":  []string{"code"},
		"client_name":     "ChatGPT",
		fieldSigningAlg:   testAlgRS,
		fieldJWKSURI:      "https://chatgpt.com/oauth/jwks.json",
		"logo_uri":        "https://persistent.oaistatic.com/sonic/misc/openai-logo.png",
		"unknown_ignored": true,
	}
}

// fetchAuth serves the document built by base (then changed by mutate) and
// fetches it. Only loopback addresses are reachable, so a private jwks_uri
// literal is still refused.
func fetchAuth(
	t *testing.T,
	base func(*http.Request) map[string]any,
	mutate func(map[string]any),
) (*store.OAuthClient, error) {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := base(r)
		if mutate != nil {
			mutate(doc)
		}

		writeJSON(t, w, doc)
	}))
	t.Cleanup(srv.Close)

	f := newTestFetcher(t, srv, CIMDOptions{})
	f.allowAddr = func(a netip.Addr) bool { return a.IsLoopback() }

	c, _, err := f.Fetch(context.Background(), srv.URL+testDocPath)

	return c, err
}

// jwksJSON returns a key set as the generic JSON value a document embeds.
func jwksJSON(t *testing.T, keys ...jose.JSONWebKey) any {
	t.Helper()

	raw, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}

	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("unmarshal jwks: %v", err)
	}

	return v
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	return k
}

func publicJWK(k *ecdsa.PrivateKey, kid string) jose.JSONWebKey {
	return jose.JSONWebKey{Key: &k.PublicKey, KeyID: kid, Algorithm: testAlgES, Use: "sig"}
}

func TestFetch_ChatGPTDocument(t *testing.T) {
	t.Parallel()

	c, err := fetchAuth(t, chatgptDoc, nil)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if c.AuthMethod != store.AuthMethodPrivateKeyJWT || c.SigningAlg != testAlgRS ||
		c.JWKSURI != "https://chatgpt.com/oauth/jwks.json" || c.JWKS != nil {
		t.Errorf("client = %+v", c)
	}

	if c.IsPublic() {
		t.Error("ChatGPT client is public: its assertion would never be checked")
	}

	if c.Name != "ChatGPT" || len(c.RedirectURIs) != 1 {
		t.Errorf("name/redirects = %q %v", c.Name, c.RedirectURIs)
	}
}

func TestFetch_AuthMethodSelection(t *testing.T) {
	t.Parallel()

	withKey := func(d map[string]any) {
		d[fieldSigningAlg] = testAlgRS
		d[fieldJWKSURI] = testJWKSURL
	}

	tests := []struct {
		name    string
		mutate  func(map[string]any)
		want    string
		wantErr bool
	}{
		{"singular none", func(d map[string]any) { d[fieldAuthMethod] = store.AuthMethodNone }, store.AuthMethodNone, false},
		{"no method fields", func(d map[string]any) { delete(d, fieldAuthMethod) }, store.AuthMethodNone, false},
		{"array with both, no singular prefers none", func(d map[string]any) {
			delete(d, fieldAuthMethod)
			d[fieldAuthMethods] = []string{store.AuthMethodPrivateKeyJWT, store.AuthMethodNone}
		}, store.AuthMethodNone, false},
		{"array private_key_jwt only", func(d map[string]any) {
			delete(d, fieldAuthMethod)
			d[fieldAuthMethods] = []string{store.AuthMethodPrivateKeyJWT}
			withKey(d)
		}, store.AuthMethodPrivateKeyJWT, false},
		{"unsupported singular falls back to array", func(d map[string]any) {
			d[fieldAuthMethod] = testAuthMethodBasic
			d[fieldAuthMethods] = []string{testAuthMethodBasic, store.AuthMethodNone}
		}, store.AuthMethodNone, false},
		{"unsupported singular, no array", func(d map[string]any) {
			d[fieldAuthMethod] = testAuthMethodBasic
			delete(d, fieldAuthMethods)
		}, "", true},
		{"array without any supported method", func(d map[string]any) {
			delete(d, fieldAuthMethod)
			d[fieldAuthMethods] = []string{testAuthMethodBasic, "client_secret_post"}
		}, "", true},
		{"empty array and unsupported singular", func(d map[string]any) {
			d[fieldAuthMethod] = testAuthMethodBasic
			d[fieldAuthMethods] = []string{}
		}, "", true},
		{"singular private_key_jwt missing from array", func(d map[string]any) {
			d[fieldAuthMethod] = store.AuthMethodPrivateKeyJWT
			d[fieldAuthMethods] = []string{store.AuthMethodNone}
			withKey(d)
		}, "", true},
		{"singular none missing from array", func(d map[string]any) {
			d[fieldAuthMethod] = store.AuthMethodNone
			d[fieldAuthMethods] = []string{store.AuthMethodPrivateKeyJWT}
			withKey(d)
		}, "", true},
		{"client_secret_jwt singular, no array", func(d map[string]any) {
			d[fieldAuthMethod] = "client_secret_jwt"
			delete(d, fieldAuthMethods)
		}, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := fetchAuth(t, chatgptDoc, tt.mutate)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}

			if err == nil && c.GetTokenEndpointAuthMethod() != tt.want {
				t.Errorf("method = %q, want %q", c.GetTokenEndpointAuthMethod(), tt.want)
			}
		})
	}
}

// TestFetch_NoneClientDropsKeyMaterial keeps a public client's row free of
// key fields even when its document lists some.
func TestFetch_NoneClientDropsKeyMaterial(t *testing.T) {
	t.Parallel()

	c, err := fetchAuth(t, chatgptDoc, func(d map[string]any) {
		d[fieldAuthMethod] = store.AuthMethodNone
		d[fieldJWKSURI] = "http://not-even-https.example.com/jwks.json"
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if !c.IsPublic() || c.JWKSURI != "" || c.JWKS != nil || c.SigningAlg != "" || c.AuthMethod != store.AuthMethodNone {
		t.Errorf("client = %+v", c)
	}
}

func TestFetch_PrivateKeyJWTKeySource(t *testing.T) {
	t.Parallel()

	k := ecKey(t)
	good := jwksJSON(t, publicJWK(k, "k1"))

	tooMany := make([]jose.JSONWebKey, maxJWKSKeys+1)
	for i := range tooMany {
		tooMany[i] = publicJWK(ecKey(t), "k")
	}

	tests := []struct {
		name    string
		mutate  func(map[string]any)
		wantErr bool
		check   func(t *testing.T, c *store.OAuthClient)
	}{
		{"jwks_uri only", func(map[string]any) {}, false, func(t *testing.T, c *store.OAuthClient) {
			t.Helper()

			if c.JWKSURI == "" || c.JWKS != nil {
				t.Errorf("client = %+v", c)
			}
		}},
		{"inline jwks only", func(d map[string]any) {
			delete(d, fieldJWKSURI)
			d[fieldJWKS] = good
			d[fieldSigningAlg] = testAlgES
		}, false, func(t *testing.T, c *store.OAuthClient) {
			t.Helper()

			if c.JWKSURI != "" || c.JWKS == nil || len(c.JWKS.Keys) != 1 || c.JWKS.Keys[0].KeyID != "k1" {
				t.Errorf("client = %+v", c)
			}
		}},
		{"no key source", func(d map[string]any) { delete(d, fieldJWKSURI) }, true, nil},
		{"both key sources", func(d map[string]any) { d[fieldJWKS] = good }, true, nil},
		{"inline jwks with a private key", func(d map[string]any) {
			delete(d, fieldJWKSURI)
			d[fieldJWKS] = jwksJSON(t, jose.JSONWebKey{Key: k, KeyID: "k1", Algorithm: testAlgES})
		}, true, nil},
		{"inline jwks with a symmetric key", func(d map[string]any) {
			delete(d, fieldJWKSURI)
			d[fieldJWKS] = jwksJSON(t, jose.JSONWebKey{Key: []byte("0123456789abcdef0123456789abcdef"), KeyID: "k1", Algorithm: "HS256"})
		}, true, nil},
		{"inline jwks with no keys", func(d map[string]any) {
			delete(d, fieldJWKSURI)
			d[fieldJWKS] = map[string]any{"keys": []any{}}
		}, true, nil},
		{"inline jwks with too many keys", func(d map[string]any) {
			delete(d, fieldJWKSURI)
			d[fieldJWKS] = jwksJSON(t, tooMany...)
		}, true, nil},
		{"inline jwks not a key set", func(d map[string]any) {
			delete(d, fieldJWKSURI)
			d[fieldJWKS] = "nope"
		}, true, nil},
		{"jwks_uri http", func(d map[string]any) { d[fieldJWKSURI] = "http://client.example.com/jwks.json" }, true, nil},
		{"jwks_uri userinfo", func(d map[string]any) { d[fieldJWKSURI] = "https://u:p@client.example.com/jwks.json" }, true, nil},
		{"jwks_uri fragment", func(d map[string]any) { d[fieldJWKSURI] = "https://client.example.com/jwks.json#k" }, true, nil},
		{"jwks_uri without path", func(d map[string]any) { d[fieldJWKSURI] = "https://client.example.com" }, true, nil},
		{"jwks_uri dot segments", func(d map[string]any) { d[fieldJWKSURI] = "https://client.example.com/a/../jwks.json" }, true, nil},
		{"jwks_uri private literal", func(d map[string]any) { d[fieldJWKSURI] = "https://10.0.0.1/jwks.json" }, true, nil},
		{"jwks_uri metadata service", func(d map[string]any) { d[fieldJWKSURI] = "https://169.254.169.254/jwks.json" }, true, nil},
		{"jwks_uri too long", func(d map[string]any) {
			d[fieldJWKSURI] = "https://client.example.com/" + strings.Repeat("a", maxRedirectURIBytes)
		}, true, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := fetchAuth(t, chatgptDoc, tt.mutate)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}

			if err == nil && tt.check != nil {
				tt.check(t, c)
			}
		})
	}
}

func TestFetch_PrivateKeyJWTAlgorithm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		alg     string
		present bool
		ok      bool
	}{
		{"RS256", true, true},
		{"PS256", true, true},
		{"ES256", true, true},
		{"", false, false},
		{"", true, false},
		{"none", true, false},
		{"HS256", true, false},
		{"HS512", true, false},
		{"RS1", true, false},
		{"rs256", true, false},
		{"RS384", true, false},
	}

	for _, tt := range tests {
		t.Run(tt.alg+"/"+map[bool]string{true: "set", false: "absent"}[tt.present], func(t *testing.T) {
			t.Parallel()

			_, err := fetchAuth(t, chatgptDoc, func(d map[string]any) {
				if tt.present {
					d[fieldSigningAlg] = tt.alg
				} else {
					delete(d, fieldSigningAlg)
				}
			})
			if (err == nil) != tt.ok {
				t.Errorf("alg %q: err = %v, want ok=%v", tt.alg, err, tt.ok)
			}
		})
	}
}
