package build

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestGetStringOrNotAvailable(t *testing.T) {
	if got := orDefault("", notAvailable); got != "(n/a)" {
		t.Errorf("orDefault(\"\") = %q, want %q", got, "(n/a)")
	}
	if got := orDefault("1.2.3", notAvailable); got != "1.2.3" {
		t.Errorf("orDefault(\"1.2.3\") = %q, want %q", got, "1.2.3")
	}
}

// Must render for both an ldflags-stamped build and a plain `go build`,
// where Version and Date are empty.
func TestPrintVersionLongRenders(t *testing.T) {
	origVersion, origDate := Version, Date
	t.Cleanup(func() { Version, Date = origVersion, origDate })

	for _, tc := range []struct {
		name, version, date string
		want                []string
	}{
		{"stamped", "1.2.3", "2026-08-26", []string{"1.2.3", "2026-08-26"}},
		{"unstamped", "", "", []string{"(n/a)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			Version, Date = tc.version, tc.date
			out := captureStdout(t, func() { PrintVersion(true) })
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("PrintVersion(true) output %q, want it to contain %q", out, want)
				}
			}
			for _, label := range []string{"Version:", "SHA:", "Built On:"} {
				if !strings.Contains(out, label) {
					t.Errorf("PrintVersion(true) output %q, want it to contain %q", out, label)
				}
			}
		})
	}
}

func TestPrintVersionShort(t *testing.T) {
	origVersion := Version
	t.Cleanup(func() { Version = origVersion })

	short := func() { PrintVersion(false) }

	Version = "9.9.9"
	if out := captureStdout(t, short); !strings.Contains(out, "9.9.9") {
		t.Errorf("PrintVersion(false) output %q, want it to contain the version", out)
	}
	// Short mode is the version alone: no labels from the long block.
	if out := captureStdout(t, short); strings.Contains(out, "Version:") {
		t.Errorf("PrintVersion(false) output %q, want no long-form labels", out)
	}

	Version = ""
	if out := captureStdout(t, short); !strings.Contains(out, "(n/a)") {
		t.Errorf("PrintVersion(false) output %q, want %q for an unstamped build", out, "(n/a)")
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	return string(out)
}

// Under `go test` the binary has no VCS stamp, so this must degrade to
// an empty string rather than panicking.
func TestGetCommitSHADoesNotPanic(t *testing.T) {
	_ = getCommitSHA()
}

// Metric labels must never be empty: an empty label value is
// indistinguishable from a missing series, so an unstamped build has to
// read as "unknown" rather than "".
func TestVersionOrUnknown(t *testing.T) {
	original := Version
	t.Cleanup(func() { Version = original })

	Version = ""
	if got := VersionOrUnknown(); got != "unknown" {
		t.Errorf("VersionOrUnknown() with no version = %q, want %q", got, "unknown")
	}

	Version = "1.2.3"
	if got := VersionOrUnknown(); got != "1.2.3" {
		t.Errorf("VersionOrUnknown() = %q, want %q", got, "1.2.3")
	}
}

// The commit comes from the VCS build stamp, which is absent under
// `go test`. Either way it must be a non-empty label value.
func TestCommitOrUnknownIsNeverEmpty(t *testing.T) {
	if got := CommitOrUnknown(); got == "" {
		t.Error("CommitOrUnknown() = \"\", want a non-empty label value")
	}
}

func TestOrDefault(t *testing.T) {
	if got := orDefault("", unknown); got != "unknown" {
		t.Errorf("orDefault(\"\", unknown) = %q, want %q", got, "unknown")
	}
	if got := orDefault("", notAvailable); got != "(n/a)" {
		t.Errorf("orDefault(\"\", notAvailable) = %q, want %q", got, "(n/a)")
	}
	if got := orDefault("v1", unknown); got != "v1" {
		t.Errorf("orDefault(\"v1\", unknown) = %q, want %q", got, "v1")
	}
}
