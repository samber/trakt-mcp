package trakt

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// TestErrorAttr: a *Error is logged under "error" by status, kind and cause,
// never by its message, which can quote Trakt's response body; another error
// is logged as it is.
func TestErrorAttr(t *testing.T) {
	t.Parallel()

	log := func(err error) string {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("m", ErrorAttr(err))

		return buf.String()
	}

	typed := &Error{Status: http.StatusServiceUnavailable, Kind: KindServer, Message: "token " + revokeToken + " refused"}
	if got := log(typed); !strings.Contains(got, `"error":{"status":503,"kind":"server"}`) || strings.Contains(got, revokeToken) {
		t.Errorf("typed error logged as %s, want status and kind only", got)
	}

	if got := log(errors.Join(errors.New("wrapped"), typed)); !strings.Contains(got, `"error":{"status":503,"kind":"server"}`) {
		t.Errorf("wrapped typed error logged as %s, want status and kind", got)
	}

	unreachable := &Error{Kind: KindUnreachable, Message: defaultMessages[KindUnreachable], cause: errors.New("connection refused")}
	if got := log(unreachable); !strings.Contains(got, `"error":{"status":0,"kind":"unreachable","cause":"connection refused"}`) {
		t.Errorf("unreachable error logged as %s, want status, kind and cause", got)
	}

	if got := log(errors.New("store: closed")); !strings.Contains(got, `"error":"store: closed"`) {
		t.Errorf("plain error logged as %s, want its text", got)
	}
}
