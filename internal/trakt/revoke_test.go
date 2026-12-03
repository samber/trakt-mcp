package trakt

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	// revokeToken is the token every revoke test sends; it must reach no
	// error text and no log line.
	revokeToken = "revoke-token-secret"
	// revokeBodyMarker appears only in the fake's answer body.
	revokeBodyMarker = "fake-revoke-body"
	// revokeBody is what the fake answers on a refused revoke: it quotes the
	// token, as an error_description can, so a leak of the body shows.
	revokeBody = `{"error":"invalid_token","error_description":"` + revokeBodyMarker + `: token ` + revokeToken + `"}`
)

// revokeAt returns an Upstream whose revoke endpoint answers status with
// revokeBody, and the endpoint's URL.
func revokeAt(t *testing.T, status int) (*Upstream, string) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", jsonContentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, revokeBody)
	}))
	t.Cleanup(srv.Close)

	return newUpstream(UpstreamConfig{ClientID: upClientID, RevokeURL: srv.URL, HTTP: srv.Client()}, nil), srv.URL
}

// wantRevokeError checks that err is a *Error of status and kind whose text
// holds neither the token, the response body nor the URL.
func wantRevokeError(t *testing.T, err error, status int, kind Kind, url string) {
	t.Helper()

	te, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("Revoke error = %T %v, want a *Error", err, err)
	}

	if te.Status != status || te.Kind != kind {
		t.Errorf("Revoke error = status %d kind %s, want status %d kind %s", te.Status, te.Kind, status, kind)
	}

	for _, leak := range []string{revokeToken, revokeBodyMarker, url} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("Revoke error %q holds %q", err, leak)
		}
	}
}

// TestRevoke_ErrorIsTyped: a refused revoke is a *Error with Trakt's status
// and its kind, a revoke without an answer is KindUnreachable or
// KindCanceled, and none of them quotes the token, the body or the URL. A
// 401 at the revoke endpoint is this client's failed authentication (RFC
// 7009 section 2.2.1), not a user's revoked access, and its message says so.
func TestRevoke_ErrorIsTyped(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status  int
		kind    Kind
		message string
	}{
		{http.StatusBadRequest, KindUnknown, defaultMessages[KindUnknown]},
		{http.StatusUnauthorized, KindUnauthorized, "Trakt refused this application's client credentials"},
		{http.StatusServiceUnavailable, KindServer, defaultMessages[KindServer]},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()

			up, url := revokeAt(t, tc.status)
			err := up.Revoke(context.Background(), revokeToken)
			wantRevokeError(t, err, tc.status, tc.kind, url)

			if te, ok := errors.AsType[*Error](err); ok && te.Message != tc.message {
				t.Errorf("message = %q, want %q", te.Message, tc.message)
			}

			if errors.Is(err, ErrUpstreamAuth) {
				t.Errorf("Revoke error %v wraps ErrUpstreamAuth, which means a user's revoked access", err)
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()

		up := newUpstream(UpstreamConfig{ClientID: upClientID, RevokeURL: url}, nil)
		err := up.Revoke(context.Background(), revokeToken)
		wantRevokeError(t, err, 0, KindUnreachable, url)

		if errors.Unwrap(err) == nil {
			t.Errorf("unreachable revoke error %v has no cause", err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		t.Parallel()

		up, url := revokeAt(t, http.StatusOK)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := up.Revoke(ctx, revokeToken)
		wantRevokeError(t, err, 0, KindCanceled, url)

		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled revoke error %v does not wrap context.Canceled", err)
		}
	})
}
