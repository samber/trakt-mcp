package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/go-jose/go-jose/v3"

	"github.com/samber/trakt-mcp/internal/store"
)

const (
	// defaultFetchTimeout keeps a cold fetch well under the 10 s budget MCP
	// clients give the whole discovery-and-authorize round trip.
	defaultFetchTimeout = 5 * time.Second
	// defaultMaxBytes bounds a metadata document; real ones are under 2 KiB.
	defaultMaxBytes int64 = 64 << 10
	// defaultMaxCache caps Cache-Control so a client's metadata changes are
	// seen within a day.
	defaultMaxCache = 24 * time.Hour
	// defaultCacheTTL applies when the server sends no usable max-age: an hour
	// avoids a refetch on every token refresh without pinning stale data long.
	defaultCacheTTL = time.Hour
	// maxRedirects bounds hops; each hop is re-checked by the SSRF guard.
	maxRedirects = 3
	// maxResponseHeaderBytes bounds headers, which MaxBytes does not cover.
	maxResponseHeaderBytes = 16 << 10
	// schemeHTTPS is the only scheme a metadata document is fetched over.
	schemeHTTPS = "https"
	// mediaTypeJSON is the only accepted document Content-Type.
	mediaTypeJSON = "application/json"
	// authMethodNone and authMethodPrivateKeyJWT are the two token endpoint
	// auth methods a client may use: PKCE alone, or PKCE plus a signed JWT
	// assertion. Shared secret methods are never supported.
	authMethodNone          = store.AuthMethodNone
	authMethodPrivateKeyJWT = store.AuthMethodPrivateKeyJWT
	// maxJWKSKeys bounds an inline key set: real clients publish one or two
	// keys (a current key plus one in rotation).
	maxJWKSKeys = 10
	// minRSAKeyBits is the weakest RSA modulus accepted for client assertions.
	minRSAKeyBits = 2048
	// cacheControlMaxAge is the Cache-Control directive honored for expiry.
	cacheControlMaxAge = "max-age"
	// jsonNull is how an explicit null field reaches a json.RawMessage.
	jsonNull = "null"
)

// allowedSigningAlgs are the JWS algorithms a client may sign its assertions
// with: one per key family, all with SHA-256. HMAC algorithms are excluded
// (they need a shared secret) and so is "none".
var allowedSigningAlgs = []string{string(jose.RS256), string(jose.PS256), string(jose.ES256)}

// ErrForbiddenAddress reports a metadata URL or redirect that resolves to a
// non-public address (SSRF guard).
var ErrForbiddenAddress = errors.New("oauth: client metadata host resolves to a non-public address")

// fetchStatusError reports a metadata document answered with a non-200 status.
type fetchStatusError struct{ status int }

func (e *fetchStatusError) Error() string {
	return fmt.Sprintf("oauth: fetch client metadata: status %d", e.status)
}

// definitive reports a status meaning the document is gone or the request is
// wrong, not a passing outage: retrying later will not bring it back.
func (e *fetchStatusError) definitive() bool {
	return e.status == http.StatusNotFound || e.status == http.StatusGone || e.status == http.StatusBadRequest
}

// documentError reports a document answered with 200 whose content this
// server refuses: a wrong media type, an oversize body, invalid JSON, or a
// client metadata document that fails validation. The owner's host gave a
// final answer, unlike an outage, so a cached client must not outlive it. Its
// text can quote the document.
type documentError struct{ err error }

func (e *documentError) Error() string { return e.err.Error() }

func (e *documentError) Unwrap() error { return e.err }

// nonPublicPrefixes lists ranges netip's Is* predicates do not cover.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT shared address space
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, includes broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 can map to private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("fec0::/10"),       // deprecated site-local
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2002::/16"),       // 6to4 can embed private IPv4
	netip.MustParsePrefix("2001::/32"),       // Teredo can embed private IPv4
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated
}

// CIMDOptions configures a CIMDFetcher. Zero values take the defaults.
type CIMDOptions struct {
	// Timeout bounds the whole fetch, redirects included (default 5 s).
	Timeout time.Duration
	// MaxBytes bounds the document body (default 64 KiB).
	MaxBytes int64
	// MaxCache caps the Cache-Control max-age honored (default 24 h).
	MaxCache time.Duration
	// AllowPrivate disables the SSRF address guard. Tests only.
	AllowPrivate bool
}

// CIMDFetcher fetches and validates Client ID Metadata Documents.
type CIMDFetcher struct {
	opts   CIMDOptions
	client *http.Client
	// allowAddr decides which resolved addresses may be dialed; replaced in tests.
	allowAddr func(netip.Addr) bool
	// now is replaced in tests.
	now func() time.Time
}

// clientMetadataDocument holds the CIMD fields this server reads.
type clientMetadataDocument struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
	// TokenEndpointAuthMethod is the legacy singular preference;
	// TokenEndpointAuthMethods is the list of methods the client can use.
	TokenEndpointAuthMethod     string          `json:"token_endpoint_auth_method"`
	TokenEndpointAuthMethods    []string        `json:"token_endpoint_auth_methods_supported"`
	TokenEndpointAuthSigningAlg string          `json:"token_endpoint_auth_signing_alg"`
	JWKSURI                     string          `json:"jwks_uri"`
	JWKS                        json.RawMessage `json:"jwks"`
}

// clientAuth is the token endpoint authentication a document selects.
type clientAuth struct {
	method     string
	signingAlg string
	// jwksURI and jwks hold the key source; exactly one is set for
	// private_key_jwt, none for none.
	jwksURI string
	jwks    *jose.JSONWebKeySet
}

// NewCIMDFetcher returns a fetcher with an SSRF-guarded HTTP client.
func NewCIMDFetcher(opts CIMDOptions) *CIMDFetcher {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultFetchTimeout
	}

	if opts.MaxBytes <= 0 {
		opts.MaxBytes = defaultMaxBytes
	}

	if opts.MaxCache <= 0 {
		opts.MaxCache = defaultMaxCache
	}

	f := &CIMDFetcher{opts: opts, allowAddr: isPublicAddr, now: time.Now}
	if opts.AllowPrivate {
		f.allowAddr = func(netip.Addr) bool { return true }
	}

	dialer := &net.Dialer{Timeout: opts.Timeout, Control: f.dialControl}
	f.client = &http.Client{
		Timeout: opts.Timeout,
		Transport: &http.Transport{
			// No proxy: a proxy would dial on our behalf and bypass the guard.
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			ForceAttemptHTTP2:      true,
			TLSHandshakeTimeout:    opts.Timeout,
			ResponseHeaderTimeout:  opts.Timeout,
			MaxResponseHeaderBytes: maxResponseHeaderBytes,
		},
		CheckRedirect: f.checkRedirect,
	}

	return f
}

// dialControl runs after DNS resolution, on the exact address about to be
// dialed, so DNS rebinding cannot slip a private address past a name check.
func (f *CIMDFetcher) dialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparsable address %q", ErrForbiddenAddress, address)
	}

	if !f.allowAddr(ap.Addr().Unmap()) {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, ap.Addr())
	}

	return nil
}

func (f *CIMDFetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("oauth: client metadata: more than %d redirects", maxRedirects)
	}

	if req.URL.Scheme != schemeHTTPS {
		return fmt.Errorf("oauth: client metadata: redirect to non-https scheme %q", req.URL.Scheme)
	}

	return f.checkLiteralHost(req.URL)
}

// checkLiteralHost rejects IP-literal hosts early; names are checked at dial.
func (f *CIMDFetcher) checkLiteralHost(u *url.URL) error {
	// A parse error means a DNS name, which dialControl checks once resolved.
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !f.allowAddr(addr.Unmap()) {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, addr)
	}

	return nil
}

// Fetch downloads and validates the metadata document at clientID. It returns
// the client and when its cached copy expires.
func (f *CIMDFetcher) Fetch(ctx context.Context, clientID string) (*store.OAuthClient, time.Time, error) {
	if err := validateClientIDURL(clientID); err != nil {
		return nil, time.Time{}, err
	}

	u, err := url.Parse(clientID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("oauth: client_id: %w", err)
	}

	if err := f.checkLiteralHost(u); err != nil {
		return nil, time.Time{}, err
	}

	body, header, err := f.getBody(ctx, clientID, mediaTypeJSON)
	if err != nil {
		return nil, time.Time{}, err
	}

	var doc clientMetadataDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, time.Time{}, &documentError{fmt.Errorf("oauth: decode client metadata: %w", err)}
	}

	if err := validateDocument(clientID, &doc); err != nil {
		return nil, time.Time{}, &documentError{err}
	}

	auth, err := f.resolveClientAuth(&doc)
	if err != nil {
		return nil, time.Time{}, &documentError{err}
	}

	name := strings.TrimSpace(doc.ClientName)
	if name == "" {
		name = u.Hostname()
	}

	expires := f.now().Add(cacheTTL(header.Get("Cache-Control"), f.opts.MaxCache))

	return &store.OAuthClient{
		ID:           clientID,
		Kind:         store.ClientKindCIMD,
		Name:         name,
		RedirectURIs: doc.RedirectURIs,
		ExpiresAt:    expires,
		AuthMethod:   auth.method,
		SigningAlg:   auth.signingAlg,
		JWKSURI:      auth.jwksURI,
		JWKS:         auth.jwks,
	}, expires, nil
}

// getBody GETs rawURL through the guarded client and returns the response
// headers and body. It insists on a 200 status, one of mediaTypes and a body
// no larger than MaxBytes. The caller must have validated rawURL's shape;
// the dial-time address guard applies to every hop.
func (f *CIMDFetcher) getBody(ctx context.Context, rawURL string, mediaTypes ...string) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("oauth: client metadata: %w", err)
	}

	req.Header.Set("Accept", strings.Join(mediaTypes, ", "))

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("oauth: fetch client metadata: %w", err)
	}

	defer func() { _ = resp.Body.Close() }() // read-only body; a close error changes nothing

	if resp.StatusCode != http.StatusOK {
		return nil, nil, &fetchStatusError{status: resp.StatusCode}
	}

	body, err := readMetadataBody(resp, f.opts.MaxBytes, mediaTypes...)
	if err != nil {
		return nil, nil, err
	}

	return body, resp.Header, nil
}

// readMetadataBody checks that resp carries one of mediaTypes (JSON when none
// are given) no larger than maxBytes and returns its body. A wrong media type
// or an oversize body is a documentError: the owner's final answer, not an
// outage.
func readMetadataBody(resp *http.Response, maxBytes int64, mediaTypes ...string) ([]byte, error) {
	if len(mediaTypes) == 0 {
		mediaTypes = []string{mediaTypeJSON}
	}

	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !slices.Contains(mediaTypes, mt) {
		return nil, &documentError{fmt.Errorf("oauth: client metadata: content-type %q is not %s",
			resp.Header.Get("Content-Type"), strings.Join(mediaTypes, " or "))}
	}

	if resp.ContentLength > maxBytes {
		return nil, &documentError{fmt.Errorf("oauth: client metadata: larger than %d bytes", maxBytes)}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("oauth: read client metadata: %w", err)
	}

	if int64(len(body)) > maxBytes {
		return nil, &documentError{fmt.Errorf("oauth: client metadata: larger than %d bytes", maxBytes)}
	}

	return body, nil
}

// validateClientIDURL enforces the CIMD client_id URL rules: https, a host,
// a path other than "/", no dot segments, no fragment and no userinfo.
func validateClientIDURL(id string) error {
	_, err := parseHTTPSURL(id, "client_id URL")

	return err
}

// parseHTTPSURL parses raw and applies the URL rules shared by client_id and
// jwks_uri: what names the field in error messages.
func parseHTTPSURL(raw, what string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("oauth: %s is not a URL: %w", what, err)
	}

	switch {
	case u.Scheme != schemeHTTPS:
		return nil, fmt.Errorf("oauth: %s must use https", what)
	case u.Host == "" || u.Hostname() == "":
		return nil, fmt.Errorf("oauth: %s has no host", what)
	case u.User != nil:
		return nil, fmt.Errorf("oauth: %s must not contain userinfo", what)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, fmt.Errorf("oauth: %s must not contain a fragment", what)
	case u.Path == "" || u.Path == "/":
		return nil, fmt.Errorf("oauth: %s must have a path", what)
	}

	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == "." || seg == ".." {
			return nil, fmt.Errorf("oauth: %s must not contain dot segments", what)
		}
	}

	return u, nil
}

// resolveClientAuth decides how the client authenticates at the token endpoint
// and validates the key material that method needs. A none client keeps no
// key fields, even when its document lists some.
func (f *CIMDFetcher) resolveClientAuth(doc *clientMetadataDocument) (clientAuth, error) {
	method, err := selectAuthMethod(doc.TokenEndpointAuthMethod, doc.TokenEndpointAuthMethods)
	if err != nil {
		return clientAuth{}, err
	}

	if method == authMethodNone {
		return clientAuth{method: authMethodNone}, nil
	}

	if !slices.Contains(allowedSigningAlgs, doc.TokenEndpointAuthSigningAlg) {
		return clientAuth{}, fmt.Errorf("oauth: client metadata: token_endpoint_auth_signing_alg %q not supported, use one of %s",
			doc.TokenEndpointAuthSigningAlg, strings.Join(allowedSigningAlgs, ", "))
	}

	auth := clientAuth{method: method, signingAlg: doc.TokenEndpointAuthSigningAlg}

	hasInline := len(doc.JWKS) > 0 && string(doc.JWKS) != jsonNull

	switch {
	case hasInline == (doc.JWKSURI != ""):
		return clientAuth{}, errors.New("oauth: client metadata: private_key_jwt needs exactly one of jwks_uri and jwks")
	case hasInline:
		auth.jwks, err = parseInlineJWKS(doc.JWKS)
	default:
		err = f.validateJWKSURI(doc.JWKSURI)
		auth.jwksURI = doc.JWKSURI
	}

	if err != nil {
		return clientAuth{}, err
	}

	return auth, nil
}

// validateJWKSURI applies the client_id URL rules to raw, bounds its length
// and refuses an IP-literal host that is not public. A DNS name is checked
// when the key set is fetched.
func (f *CIMDFetcher) validateJWKSURI(raw string) error {
	if len(raw) > maxRedirectURIBytes {
		return fmt.Errorf("oauth: client metadata: jwks_uri is longer than %d bytes", maxRedirectURIBytes)
	}

	u, err := parseHTTPSURL(raw, "jwks_uri")
	if err != nil {
		return err
	}

	return f.checkLiteralHost(u)
}

// selectAuthMethod picks the auth method from a document's singular
// preference and its list of usable methods, following the CIMD transition
// rules: the singular field wins when this server supports it, otherwise the
// list decides. Without a preference, none is chosen over private_key_jwt so
// a client that lists both is not forced to hold a key.
func selectAuthMethod(singular string, listed []string) (string, error) {
	supported := func(m string) bool { return m == authMethodNone || m == authMethodPrivateKeyJWT }

	if len(listed) == 0 {
		switch {
		case singular == "":
			return authMethodNone, nil
		case supported(singular):
			return singular, nil
		default:
			return "", fmt.Errorf("oauth: client metadata: token_endpoint_auth_method %q not supported, use %q or %q",
				singular, authMethodNone, authMethodPrivateKeyJWT)
		}
	}

	if supported(singular) {
		if !slices.Contains(listed, singular) {
			return "", fmt.Errorf("oauth: client metadata: token_endpoint_auth_method %q is missing from token_endpoint_auth_methods_supported",
				singular)
		}

		return singular, nil
	}

	for _, m := range []string{authMethodNone, authMethodPrivateKeyJWT} {
		if slices.Contains(listed, m) {
			return m, nil
		}
	}

	return "", fmt.Errorf("oauth: client metadata: token_endpoint_auth_methods_supported lists no supported method, use %q or %q",
		authMethodNone, authMethodPrivateKeyJWT)
}

// parseInlineJWKS decodes an inline key set and keeps it only if every key is
// a usable public RSA or EC key: private or symmetric key material in a
// public document is refused, as the CIMD draft requires. Of those keys it
// keeps only the signature keys (keepSignatureKeys).
func parseInlineJWKS(raw json.RawMessage) (*jose.JSONWebKeySet, error) {
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(raw, &set); err != nil {
		return nil, fmt.Errorf("oauth: client metadata: jwks is not a key set: %w", err)
	}

	if len(set.Keys) == 0 || len(set.Keys) > maxJWKSKeys {
		return nil, fmt.Errorf("oauth: client metadata: jwks must hold 1 to %d keys", maxJWKSKeys)
	}

	for i := range set.Keys {
		k := &set.Keys[i]

		if !k.Valid() || !k.IsPublic() {
			return nil, errors.New("oauth: client metadata: jwks holds an invalid key, or key material that is not public")
		}

		switch pub := k.Key.(type) {
		case *rsa.PublicKey:
			if pub.N.BitLen() < minRSAKeyBits {
				return nil, fmt.Errorf("oauth: client metadata: jwks holds an RSA key under %d bits", minRSAKeyBits)
			}
		case *ecdsa.PublicKey:
		default:
			return nil, errors.New("oauth: client metadata: jwks keys must be RSA or EC")
		}
	}

	if err := keepSignatureKeys(&set); err != nil {
		return nil, err
	}

	return &set, nil
}

func validateDocument(clientID string, doc *clientMetadataDocument) error {
	if doc.ClientID != clientID {
		return fmt.Errorf("oauth: client metadata client_id %q does not match its URL", doc.ClientID)
	}

	if utf8.RuneCountInString(strings.TrimSpace(doc.ClientName)) > maxClientNameRunes {
		return fmt.Errorf("oauth: client metadata: client_name longer than %d characters", maxClientNameRunes)
	}

	if len(doc.RedirectURIs) == 0 {
		return errors.New("oauth: client metadata: redirect_uris is empty")
	}

	if len(doc.RedirectURIs) > maxRedirectURIs {
		return fmt.Errorf("oauth: client metadata: more than %d redirect_uris", maxRedirectURIs)
	}

	for _, r := range doc.RedirectURIs {
		if len(r) > maxRedirectURIBytes {
			return fmt.Errorf("oauth: client metadata: a redirect_uri is longer than %d bytes", maxRedirectURIBytes)
		}

		u, err := url.Parse(r)
		if err != nil || !u.IsAbs() || u.Fragment != "" {
			return fmt.Errorf("oauth: client metadata: redirect_uri %q is not an absolute URI without fragment", r)
		}
	}

	return nil
}

// cacheTTL reads max-age from a Cache-Control header, capped at maxCache.
// A missing, zero, negative or unparsable max-age yields defaultCacheTTL,
// itself capped at maxCache.
func cacheTTL(header string, maxCache time.Duration) time.Duration {
	fallback := min(defaultCacheTTL, maxCache)

	for directive := range strings.SplitSeq(header, ",") {
		key, val, ok := strings.Cut(strings.TrimSpace(directive), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), cacheControlMaxAge) {
			continue
		}

		secs, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(val), `"`), 10, 64)
		if errors.Is(err, strconv.ErrRange) && secs > 0 {
			return maxCache
		}

		if err != nil || secs <= 0 {
			return fallback
		}

		if secs >= int64(maxCache/time.Second) {
			return maxCache
		}

		return time.Duration(secs) * time.Second
	}

	return fallback
}

// isPublicAddr reports whether addr is a globally routable unicast address.
func isPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return false
	}

	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}

	return true
}
