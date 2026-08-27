package build

import (
	"fmt"
	"runtime/debug"
)

var (
	Version = ""
	Date    = ""
)

func getStringOrNotAvailable(value string) string {
	if value != "" {
		return value
	}
	return "(n/a)"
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

// PrintVersion outputs the short version info
func PrintVersion() {
	fmt.Println(getStringOrNotAvailable(Version))
}

// PrintLongVersion outputs the full version info
func PrintLongVersion() {
	fmt.Printf("\nVersion:    %s\nSHA:        %s\nBuilt On:   %s\n",
		getStringOrNotAvailable(Version),
		getStringOrNotAvailable(getCommitSHA()),
		getStringOrNotAvailable(Date),
	)
}
