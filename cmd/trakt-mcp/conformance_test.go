package main

import (
	"net/http/httptest"
	"testing"

	"github.com/samber/trakt-mcp/internal/mcpauth"
	"github.com/samber/trakt-mcp/internal/mcpauth/conformance"
)

// TestConformanceTR runs the shared authorization suite against the server
// as serve wires it. Each case's upstream is replaced by the server's own
// Trakt sign-in against a fake Trakt, which signs every browser in as one
// Trakt account: the suite then covers the Trakt adapter too.
func TestConformanceTR(t *testing.T) {
	t.Parallel()

	conformance.Run(t, func(t *testing.T, _ mcpauth.Upstream, opts mcpauth.Config) *httptest.Server {
		t.Helper()

		return newTestApp(t, opts).srv
	})
}
