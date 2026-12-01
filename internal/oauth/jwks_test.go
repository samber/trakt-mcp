package oauth

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v3"
)

const testJWKSPath = "/jwks.json"

// jwksServer serves a swappable key set and counts requests.
type jwksServer struct {
	srv  *httptest.Server
	hits atomic.Int32

	mu     sync.Mutex
	body   []byte
	ctype  string
	status int
	cache  string
}

func newJWKSServer(t *testing.T, keys ...jose.JSONWebKey) *jwksServer {
	t.Helper()

	js := &jwksServer{ctype: "application/json", status: http.StatusOK}
	js.setKeys(t, keys...)

	js.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		js.hits.Add(1)

		js.mu.Lock()
		defer js.mu.Unlock()

		w.Header().Set("Content-Type", js.ctype)

		if js.cache != "" {
			w.Header().Set("Cache-Control", js.cache)
		}

		w.WriteHeader(js.status)

		if _, err := w.Write(js.body); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	t.Cleanup(js.srv.Close)

	return js
}

func (js *jwksServer) setKeys(t *testing.T, keys ...jose.JSONWebKey) {
	t.Helper()

	raw, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	js.mu.Lock()
	js.body = raw
	js.mu.Unlock()
}

func (js *jwksServer) set(fn func(*jwksServer)) {
	js.mu.Lock()
	defer js.mu.Unlock()

	fn(js)
}

func (js *jwksServer) url() string { return js.srv.URL + testJWKSPath }

// newTestJWKSFetcher builds a fetcher on a fake clock that may reach loopback.
func newTestJWKSFetcher(t *testing.T, js *jwksServer, opts CIMDOptions) (*jwksFetcher, *time.Time) {
	t.Helper()

	j := newJWKSFetcher(newTestFetcher(t, js.srv, opts))
	clock := fetchNow
	j.now = func() time.Time { return clock }
	j.f.now = j.now

	return j, &clock
}

func TestJWKS_FetchesAndCaches(t *testing.T) {
	t.Parallel()

	k := ecKey(t)
	js := newJWKSServer(t, publicJWK(k, "k1"))
	j, clock := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	for range 3 {
		set, err := j.Resolve(context.Background(), js.url(), false)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}

		pub, ok := set.Keys[0].Key.(*ecdsa.PublicKey)
		if len(set.Keys) != 1 || !ok || !pub.Equal(&k.PublicKey) {
			t.Fatalf("key set = %+v", set)
		}
	}

	if got := js.hits.Load(); got != 1 {
		t.Errorf("server hit %d times, want 1 (cache)", got)
	}

	// Pivot: the entry is fresh until its TTL, then refetched.
	*clock = fetchNow.Add(defaultCacheTTL)

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Fatalf("Resolve after TTL: %v", err)
	}

	if got := js.hits.Load(); got != 2 {
		t.Errorf("server hit %d times after TTL, want 2", got)
	}
}

func TestJWKS_ForcedRefreshIsRateLimitedPerURL(t *testing.T) {
	t.Parallel()

	oldKey, newKey := ecKey(t), ecKey(t)
	js := newJWKSServer(t, publicJWK(oldKey, "old"))
	j, clock := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Fatalf("first Resolve: %v", err)
	}

	js.setKeys(t, publicJWK(newKey, "new"))

	// fosite asks for a forced refresh on every unknown kid: unauthenticated
	// callers can trigger that, so it must not turn into one fetch each.
	for range 5 {
		set, err := j.Resolve(context.Background(), js.url(), true)
		if err != nil {
			t.Fatalf("forced Resolve: %v", err)
		}

		if set.Keys[0].KeyID != "old" {
			t.Fatalf("forced refresh inside the cooldown returned %q", set.Keys[0].KeyID)
		}
	}

	if got := js.hits.Load(); got != 1 {
		t.Errorf("server hit %d times inside the cooldown, want 1", got)
	}

	// Pivot: the cooldown ends exactly jwksRefreshCooldown after the fetch.
	*clock = fetchNow.Add(jwksRefreshCooldown - time.Second)

	if set, err := j.Resolve(context.Background(), js.url(), true); err != nil || set.Keys[0].KeyID != "old" {
		t.Fatalf("one second early: set=%v err=%v", set, err)
	}

	*clock = fetchNow.Add(jwksRefreshCooldown)

	set, err := j.Resolve(context.Background(), js.url(), true)
	if err != nil {
		t.Fatalf("forced Resolve after cooldown: %v", err)
	}

	if set.Keys[0].KeyID != "new" {
		t.Errorf("rotated key not picked up: %q", set.Keys[0].KeyID)
	}
}

func TestJWKS_RefusesPrivateAddresses(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	// No AllowPrivate: the loopback test server is out of bounds.
	j, _ := newTestJWKSFetcher(t, js, CIMDOptions{})

	for name, loc := range map[string]string{
		"loopback server":  js.url(),
		"private literal":  "https://10.0.0.1/jwks.json",
		"metadata service": "https://169.254.169.254/jwks.json",
		"resolved name":    strings.Replace(js.url(), "127.0.0.1", "localhost", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := j.Resolve(context.Background(), loc, false); !errors.Is(err, ErrForbiddenAddress) {
				t.Errorf("err = %v, want ErrForbiddenAddress", err)
			}
		})
	}

	if got := js.hits.Load(); got != 0 {
		t.Errorf("server reached %d times", got)
	}
}

func TestJWKS_RefusesBadLocations(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	j, _ := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	for _, loc := range []string{
		"", "jwks.json", "http://client.example.com/jwks.json", "https://u:p@client.example.com/jwks.json",
		"https://client.example.com/jwks.json#k", "https://client.example.com", "file:///etc/passwd",
		"https://client.example.com/a/../jwks.json",
		"https://client.example.com/" + strings.Repeat("a", maxRedirectURIBytes),
	} {
		if _, err := j.Resolve(context.Background(), loc, false); err == nil {
			t.Errorf("Resolve(%.40q) accepted a bad location", loc)
		}
	}
}

func TestJWKS_RefusesBadResponses(t *testing.T) {
	t.Parallel()

	priv := ecKey(t)

	tooMany := make([]jose.JSONWebKey, maxJWKSKeys+1)
	for i := range tooMany {
		tooMany[i] = publicJWK(ecKey(t), fmt.Sprintf("k%d", i))
	}

	tests := []struct {
		name string
		set  func(*jwksServer)
	}{
		{"html content type", func(s *jwksServer) { s.ctype = "text/html" }},
		{"404", func(s *jwksServer) { s.status = http.StatusNotFound }},
		{"500", func(s *jwksServer) { s.status = http.StatusInternalServerError }},
		{"not json", func(s *jwksServer) { s.body = []byte("<html>") }},
		{"no keys", func(s *jwksServer) { s.body = []byte(`{"keys":[]}`) }},
		{"oversize", func(s *jwksServer) {
			s.body = []byte(`{"keys":[],"pad":"` + strings.Repeat("x", int(defaultMaxBytes)) + `"}`)
		}},
		{"private key published", func(s *jwksServer) {
			raw, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: priv, KeyID: "p", Algorithm: testAlgES}}})
			s.body = raw
		}},
		{"too many keys", func(s *jwksServer) {
			raw, _ := json.Marshal(jose.JSONWebKeySet{Keys: tooMany})
			s.body = raw
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			js := newJWKSServer(t, publicJWK(priv, "k1"))
			js.set(tt.set)

			j, _ := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

			if set, err := j.Resolve(context.Background(), js.url(), false); err == nil {
				t.Errorf("accepted: %+v", set)
			}
		})
	}
}

func TestJWKS_AcceptsJWKSetMediaType(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	js.set(func(s *jwksServer) { s.ctype = "application/jwk-set+json; charset=utf-8" })

	j, _ := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Errorf("Resolve: %v", err)
	}
}

func TestJWKS_ServesStaleKeysOnOutageOnlyBriefly(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	js.set(func(s *jwksServer) { s.cache = "max-age=60" })

	j, clock := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Fatalf("warm-up: %v", err)
	}

	js.set(func(s *jwksServer) { s.status = http.StatusInternalServerError })

	// Expired, host down, still inside the stale window: keys keep working.
	*clock = fetchNow.Add(time.Minute + jwksMaxStaleness - time.Second)

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Errorf("stale keys refused inside the window: %v", err)
	}

	// Pivot: past the window a revoked key must not linger.
	*clock = fetchNow.Add(time.Minute + jwksMaxStaleness)

	if _, err := j.Resolve(context.Background(), js.url(), false); err == nil {
		t.Error("stale keys served past the window")
	}
}

func TestJWKS_FetchBudget(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	j, clock := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})
	// One token that refills far slower than the test clock moves.
	j.limit = newBucket(0.00001, 1)

	other := js.srv.URL + "/other.json"

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Fatalf("first fetch: %v", err)
	}

	if _, err := j.Resolve(context.Background(), other, false); !errors.Is(err, ErrClientRateLimited) {
		t.Errorf("fetch over budget: err = %v, want ErrClientRateLimited", err)
	}

	// A cached entry keeps working while the budget is spent, even when
	// expired and a refresh is wanted.
	*clock = fetchNow.Add(defaultCacheTTL)

	if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
		t.Errorf("cached keys refused while budget spent: %v", err)
	}
}

func TestJWKS_CacheIsBounded(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	j, _ := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})
	j.maxEntries = 3
	j.limit = newBucket(1000, 1000)

	for i := range 10 {
		if _, err := j.Resolve(context.Background(), fmt.Sprintf("%s/k%d.json", js.srv.URL, i), false); err != nil {
			t.Fatalf("Resolve %d: %v", i, err)
		}
	}

	j.mu.Lock()
	n := len(j.cache)
	j.mu.Unlock()

	if n > j.maxEntries {
		t.Errorf("cache holds %d entries, cap %d", n, j.maxEntries)
	}
}

func TestJWKS_ConcurrentColdResolvesShareOneFetch(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	j, _ := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	var wg sync.WaitGroup

	start := make(chan struct{})

	for range 12 {
		wg.Go(func() {
			<-start

			if _, err := j.Resolve(context.Background(), js.url(), false); err != nil {
				t.Errorf("Resolve: %v", err)
			}
		})
	}

	close(start)
	wg.Wait()

	if got := js.hits.Load(); got != 1 {
		t.Errorf("server hit %d times, want 1", got)
	}
}

func TestJWKS_NilFetcherFailsClosed(t *testing.T) {
	t.Parallel()

	j := newJWKSFetcher(nil)

	if _, err := j.Resolve(context.Background(), "https://client.example.com/jwks.json", false); err == nil {
		t.Error("Resolve without a fetcher succeeded")
	}
}

// TestJWKS_NeverFetchesOverPlainHTTP runs with the address guard off, so only
// the location checks stand between a client's jwks_uri and a cleartext fetch.
func TestJWKS_NeverFetchesOverPlainHTTP(t *testing.T) {
	t.Parallel()

	js := newJWKSServer(t, publicJWK(ecKey(t), "k1"))
	plain := httptest.NewServer(js.srv.Config.Handler)
	t.Cleanup(plain.Close)

	j, _ := newTestJWKSFetcher(t, js, CIMDOptions{AllowPrivate: true})

	for name, loc := range map[string]string{
		"http":              plain.URL + testJWKSPath,
		"userinfo":          strings.Replace(js.url(), "https://", "https://user:pw@", 1),
		"fragment":          js.url() + "#frag",
		"dot segments":      js.srv.URL + "/a/../jwks.json",
		"scheme-less":       strings.TrimPrefix(js.url(), "https://"),
		"unsupported ftp":   "ftp://127.0.0.1/jwks.json",
		"https without key": js.srv.URL,
	} {
		if set, err := j.Resolve(context.Background(), loc, false); err == nil {
			t.Errorf("%s: accepted %q: %+v", name, loc, set)
		}
	}

	if got := js.hits.Load(); got != 0 {
		t.Errorf("key server reached %d times", got)
	}
}

func TestKeepSignatureKeys(t *testing.T) {
	t.Parallel()

	k1, k2 := ecKey(t), ecKey(t)

	tests := []struct {
		name     string
		keys     []jose.JSONWebKey
		wantKIDs []string
		wantErr  bool
	}{
		{"use sig kept", []jose.JSONWebKey{{Key: &k1.PublicKey, KeyID: "k1", Use: jwkUseSig}}, []string{"k1"}, false},
		{"use omitted becomes sig", []jose.JSONWebKey{{Key: &k1.PublicKey, KeyID: "k1"}}, []string{"k1"}, false},
		{"encryption key dropped", []jose.JSONWebKey{
			{Key: &k1.PublicKey, KeyID: "k1", Use: "enc"},
			{Key: &k2.PublicKey, KeyID: "k2"},
		}, []string{"k2"}, false},
		{"no signature key left", []jose.JSONWebKey{{Key: &k1.PublicKey, KeyID: "k1", Use: "enc"}}, nil, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			set := &jose.JSONWebKeySet{Keys: tt.keys}

			err := keepSignatureKeys(set)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}

			if err != nil {
				return
			}

			if len(set.Keys) != len(tt.wantKIDs) {
				t.Fatalf("kept %d keys, want %v", len(set.Keys), tt.wantKIDs)
			}

			for i, k := range set.Keys {
				if k.KeyID != tt.wantKIDs[i] || k.Use != jwkUseSig {
					t.Errorf("key %d = kid %q use %q, want kid %q use %q", i, k.KeyID, k.Use, tt.wantKIDs[i], jwkUseSig)
				}
			}
		})
	}
}
