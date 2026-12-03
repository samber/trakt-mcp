package main

import "runtime/debug"

// version is set at build time with -ldflags "-X main.version=<v>"; make
// build stamps the output of git describe. When empty, appVersion falls back
// to the build info Go embeds.
var version string

const (
	// binaryName starts the User-Agent sent to Trakt, which asks every
	// application to identify itself.
	binaryName = "trakt-mcp"
	// develVersion is the main module version Go records when it found no
	// module or VCS version for the build.
	develVersion = "(devel)"
	// devVersion names a build with neither a stamped version nor VCS data,
	// such as a test binary or `go run`.
	devVersion = "dev"
	// settingRevision and settingModified are the build settings go build
	// records from the git checkout.
	settingRevision = "vcs.revision"
	settingModified = "vcs.modified"
	// modifiedTrue is settingModified's value for a checkout with uncommitted changes.
	modifiedTrue = "true"
	// revisionLength is how many hex digits of the commit hash a version
	// keeps, as Go pseudo-versions do.
	revisionLength = 12
	// dirtySuffix marks a build from a modified checkout, as git describe --dirty does.
	dirtySuffix = "-dirty"
)

// appVersion is the version `version` prints, the MCP server advertises and
// the User-Agent carries.
func appVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return resolveVersion(version, nil)
	}

	return resolveVersion(version, info)
}

// resolveVersion picks, in order: the stamped version; the main module
// version unless it is (devel), as `go install ...@vX.Y.Z` records it; the
// VCS revision, shortened, with -dirty for a modified checkout; else dev.
// info is nil when the binary carries no build info.
func resolveVersion(stamped string, info *debug.BuildInfo) string {
	if stamped != "" {
		return stamped
	}

	if info == nil {
		return devVersion
	}

	if v := info.Main.Version; v != "" && v != develVersion {
		return v
	}

	var (
		revision string
		modified bool
	)

	for _, s := range info.Settings {
		switch s.Key {
		case settingRevision:
			revision = s.Value
		case settingModified:
			modified = s.Value == modifiedTrue
		}
	}

	if revision == "" {
		return devVersion
	}

	if len(revision) > revisionLength {
		revision = revision[:revisionLength]
	}

	if modified {
		revision += dirtySuffix
	}

	return revision
}

// userAgent identifies this project and build to Trakt, never a user.
func userAgent() string {
	return binaryName + "/" + appVersion()
}
