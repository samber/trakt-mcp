package main

import (
	"runtime/debug"
	"testing"
)

// testRevision is a full 40-digit commit hash, as go build records it.
const testRevision = "0123456789abcdef0123456789abcdef01234567"

// buildInfo returns build info with the main module version mainVersion and
// the given VCS settings (key, value pairs).
func buildInfo(mainVersion string, settings ...string) *debug.BuildInfo {
	info := &debug.BuildInfo{Main: debug.Module{Path: "github.com/samber/trakt-mcp", Version: mainVersion}}
	for i := 0; i+1 < len(settings); i += 2 {
		info.Settings = append(info.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
	}

	return info
}

// TestResolveVersion pins the fallback order: the stamped version, then the
// main module version unless it is (devel), then the shortened VCS revision
// with -dirty for a modified checkout, then dev.
func TestResolveVersion(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		stamped string
		info    *debug.BuildInfo
		want    string
	}{
		{"stamped wins", "v1.2.3-4-gabcdef1", buildInfo("v9.9.9", "vcs.revision", testRevision), "v1.2.3-4-gabcdef1"},
		{"module version", "", buildInfo("v1.4.0", "vcs.revision", testRevision), "v1.4.0"},
		{"revision when devel", "", buildInfo("(devel)", "vcs.revision", testRevision, "vcs.modified", "false"), "0123456789ab"},
		{"dirty revision", "", buildInfo("(devel)", "vcs.revision", testRevision, "vcs.modified", "true"), "0123456789ab-dirty"},
		{"revision when no module version", "", buildInfo("", "vcs.revision", testRevision), "0123456789ab"},
		{"short revision kept whole", "", buildInfo("(devel)", "vcs.revision", "abc123"), "abc123"},
		{"devel without revision", "", buildInfo("(devel)", "vcs.modified", "true"), "dev"},
		{"no build info", "", nil, "dev"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := resolveVersion(tc.stamped, tc.info); got != tc.want {
				t.Errorf("resolveVersion = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestUserAgentNamesBinaryAndVersion pins the User-Agent format sent to Trakt.
func TestUserAgentNamesBinaryAndVersion(t *testing.T) {
	t.Parallel()

	if got, want := userAgent(), "trakt-mcp/"+appVersion(); got != want {
		t.Errorf("userAgent = %q, want %q", got, want)
	}
}
