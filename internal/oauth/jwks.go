package oauth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v3"
	"golang.org/x/sync/singleflight"

	"github.com/ory/fosite"
)

const (
	// jwksRefreshCooldown is the shortest gap between two network fetches of
	// one key set. fosite asks for a forced refresh whenever a signature names
	// an unknown kid, and anyone can send such a request: without a cooldown
	// each one would hit the client's host. A rotated key shows up within this
	// delay, which is longer than a real rotation needs to propagate.
	jwksRefreshCooldown = time.Minute
	// jwksMaxStaleness is how long past its expiry a cached key set still
	// verifies assertions when the client's host is down. It is short on
	// purpose: a key that was revoked must stop working soon.
	jwksMaxStaleness = time.Hour
	// maxJWKSCacheEntries bounds the cache. Any CIMD client can name its own
	// jwks_uri, so the number of distinct locations is attacker-controlled.
	maxJWKSCacheEntries = 256
	// mediaTypeJWKSet is the registered media type of a JWK Set (RFC 7517).
	mediaTypeJWKSet = "application/jwk-set+json"
	// jwkUseSig is the JWK use of a signature key: fosite verifies assertions
	// only with keys that declare it.
	jwkUseSig = "sig"
)

// jwksEntry is a cached key set.
type jwksEntry struct {
	set       *jose.JSONWebKeySet
	fetchedAt time.Time
	expires   time.Time
}

// jwksFetcher resolves the public keys that verify a private_key_jwt client's
// assertions. It replaces fosite's default fetcher, which has no address
// guard, no size cap, and a bounded-by-nothing cache.
type jwksFetcher struct {
	f *CIMDFetcher
	// limit is the global budget of network fetches.
	limit  *bucket
	flight singleflight.Group

	mu         sync.Mutex
	cache      map[string]*jwksEntry
	maxEntries int

	// now is replaced in tests.
	now func() time.Time
}

var _ fosite.JWKSFetcherStrategy = (*jwksFetcher)(nil)

// newJWKSFetcher returns a fetcher that reuses f's guarded HTTP client. A nil
// f makes every Resolve fail, so a miswired server never falls back to an
// unguarded fetch.
func newJWKSFetcher(f *CIMDFetcher) *jwksFetcher {
	return &jwksFetcher{
		f:          f,
		limit:      newBucket(clientCreateRate, clientCreateBurst),
		cache:      make(map[string]*jwksEntry),
		maxEntries: maxJWKSCacheEntries,
		now:        time.Now,
	}
}

// Resolve implements fosite.JWKSFetcherStrategy.
func (j *jwksFetcher) Resolve(ctx context.Context, location string, ignoreCache bool) (*jose.JSONWebKeySet, error) {
	if j.f == nil {
		return nil, errors.New("oauth: no key set fetcher configured")
	}

	if err := j.f.validateJWKSURI(location); err != nil {
		return nil, err
	}

	now := j.now()
	cached := j.lookup(location)

	switch {
	case cached == nil:
	case ignoreCache && now.Before(cached.fetchedAt.Add(jwksRefreshCooldown)):
		return cached.set, nil
	case !ignoreCache && now.Before(cached.expires):
		return cached.set, nil
	}

	// Concurrent lookups of one location share a single fetch. The shared fetch
	// must not die with whichever caller started it; the fetcher's own timeout
	// still bounds it.
	v, err, _ := j.flight.Do(location, func() (any, error) {
		if ok, _ := j.limit.take(j.now()); !ok {
			return nil, ErrClientRateLimited
		}

		return j.fetch(context.WithoutCancel(ctx), location)
	})
	if err != nil {
		if cached != nil && now.Before(cached.expires.Add(jwksMaxStaleness)) {
			return cached.set, nil
		}

		return nil, err
	}

	entry, ok := v.(*jwksEntry)
	if !ok {
		return nil, fmt.Errorf("oauth: resolve key set %q: unexpected %T", location, v)
	}

	return entry.set, nil
}

func (j *jwksFetcher) lookup(location string) *jwksEntry {
	j.mu.Lock()
	defer j.mu.Unlock()

	return j.cache[location]
}

// fetch downloads, validates and caches the key set at location.
func (j *jwksFetcher) fetch(ctx context.Context, location string) (*jwksEntry, error) {
	body, header, err := j.f.getBody(ctx, location, mediaTypeJSON, mediaTypeJWKSet)
	if err != nil {
		return nil, fmt.Errorf("oauth: fetch key set: %w", err)
	}

	set, err := parseInlineJWKS(body)
	if err != nil {
		return nil, err
	}

	now := j.now()
	entry := &jwksEntry{
		set:       set,
		fetchedAt: now,
		expires:   now.Add(cacheTTL(header.Get("Cache-Control"), j.f.opts.MaxCache)),
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	j.evictLocked(location, now)
	j.cache[location] = entry

	return entry, nil
}

// evictLocked makes room for location: it drops entries that are past their
// stale window, then, while still full, the entry expiring soonest.
func (j *jwksFetcher) evictLocked(location string, now time.Time) {
	if _, replacing := j.cache[location]; replacing {
		return
	}

	for k, e := range j.cache {
		if !now.Before(e.expires.Add(jwksMaxStaleness)) {
			delete(j.cache, k)
		}
	}

	for len(j.cache) > 0 && len(j.cache) >= j.maxEntries {
		var (
			oldestKey string
			oldest    time.Time
		)

		for k, e := range j.cache {
			if oldestKey == "" || e.expires.Before(oldest) {
				oldestKey, oldest = k, e.expires
			}
		}

		delete(j.cache, oldestKey)
	}
}

// keepSignatureKeys drops the keys of set meant for another use than
// signatures and rewrites an omitted use to "sig": RFC 7517 makes use
// optional, but fosite ignores every key whose use is not "sig". A set with
// no signature key left is refused.
func keepSignatureKeys(set *jose.JSONWebKeySet) error {
	kept := make([]jose.JSONWebKey, 0, len(set.Keys))

	for _, k := range set.Keys {
		if k.Use != "" && k.Use != jwkUseSig {
			continue
		}

		k.Use = jwkUseSig
		kept = append(kept, k)
	}

	if len(kept) == 0 {
		return errors.New("oauth: client metadata: jwks holds no signature key")
	}

	set.Keys = kept

	return nil
}
