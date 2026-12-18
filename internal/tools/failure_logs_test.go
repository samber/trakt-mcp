package tools

import (
	"net/http"
	"testing"
)

// Log level names as the JSON handler writes them.
const (
	levelNameInfo  = "INFO"
	levelNameWarn  = "WARN"
	levelNameError = "ERROR"
)

// Every failed call says why in its log line: the class, the Trakt kind and the
// Trakt status. A Trakt 5xx used to log at info with no class.
func TestFailureLogs_EveryFailureHasAClassAndAKind(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		status int
		class  string
		kind   string
		level  string
	}{
		{testCaseServerError, http.StatusInternalServerError, errorClassTraktServer, "server", levelNameError},
		{testCaseBadGateway, http.StatusBadGateway, errorClassTraktServer, "server", levelNameError},
		{msgNotFound, http.StatusNotFound, errorClassNotFound, "not_found", levelNameInfo},
		// A 401 is mapped from ErrUpstreamAuth, after the refresh failed: no kind.
		{testCaseUnauthorized, http.StatusUnauthorized, errorClassUnauthorized, "", levelNameInfo},
		{"vip required", http.StatusUpgradeRequired, errorClassVIPRequired, "vip_required", levelNameInfo},
		{"locked", http.StatusLocked, errorClassLocked, "locked", levelNameInfo},
		{"rejected", http.StatusBadRequest, errorClassTraktRejected, "unknown", levelNameError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withOnlyTools(toolTrending))
			h.trakt.respond(trendingRoute, tc.status, `{"error_description":"`+injectionMarker+`"}`, nil)

			if res := h.call(toolTrending, trendingArgs(nil)); !res.IsError {
				t.Fatal("call did not fail")
			}

			rec := toolLine(t, h.logs, toolTrending)
			if rec[keyErrorClass] != tc.class || rec[keyTraktKind] != nilIfEmpty(tc.kind) || rec["level"] != tc.level ||
				rec["trakt_status"] != float64(tc.status) || rec[keyStatus] != statusError {
				t.Errorf("line = %v, want class %q kind %q level %s status %d", rec, tc.class, tc.kind, tc.level, tc.status)
			}
		})
	}
}

// nilIfEmpty is the value a missing log attribute reads as.
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}

	return s
}
