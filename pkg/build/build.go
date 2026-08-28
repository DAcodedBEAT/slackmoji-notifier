package build

import (
	"fmt"
	"runtime/debug"
)

var (
	Version = ""
	Date    = ""
)

// Fallbacks for an unstamped build.
const (
	notAvailable = "(n/a)"
	unknown      = "unknown"
)

// orDefault returns value, or fallback when value is empty. Callers pick
// their own fallback: humans reading `version --long` get "(n/a)", while
// metric labels get "unknown", because an empty label value is
// indistinguishable from a missing series.
func orDefault(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func getCommitSHA() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && setting.Value != "" {
				return setting.Value
			}
		}
	}

	return ""
}

// PrintVersion outputs the version info: just the version, or the full
// Version/SHA/Built On block when long is set.
func PrintVersion(long bool) {
	if !long {
		fmt.Println(orDefault(Version, notAvailable))
		return
	}
	fmt.Printf("\nVersion:    %s\nSHA:        %s\nBuilt On:   %s\n",
		orDefault(Version, notAvailable),
		orDefault(getCommitSHA(), notAvailable),
		orDefault(Date, notAvailable),
	)
}

// VersionOrUnknown returns the build version, or "unknown" when the
// binary was built without version ldflags. Suited to metric labels,
// where an empty value is indistinguishable from a missing series.
func VersionOrUnknown() string {
	return orDefault(Version, unknown)
}

// CommitOrUnknown returns the VCS revision the binary was built from, or
// "unknown" if the build carries no VCS stamp.
func CommitOrUnknown() string {
	return orDefault(getCommitSHA(), unknown)
}
