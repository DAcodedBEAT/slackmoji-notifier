package build

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestGetStringOrNotAvailable(t *testing.T) {
	if got := getStringOrNotAvailable(""); got != "(n/a)" {
		t.Errorf("getStringOrNotAvailable(\"\") = %q, want %q", got, "(n/a)")
	}
	if got := getStringOrNotAvailable("1.2.3"); got != "1.2.3" {
		t.Errorf("getStringOrNotAvailable(\"1.2.3\") = %q, want %q", got, "1.2.3")
	}
}

// Must render for both an ldflags-stamped build and a plain `go build`,
// where Version and Date are empty.
func TestPrintLongVersionRenders(t *testing.T) {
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
			out := captureStdout(t, PrintLongVersion)
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("PrintLongVersion output %q, want it to contain %q", out, want)
				}
			}
			for _, label := range []string{"Version:", "SHA:", "Built On:"} {
				if !strings.Contains(out, label) {
					t.Errorf("PrintLongVersion output %q, want it to contain %q", out, label)
				}
			}
		})
	}
}

func TestPrintVersion(t *testing.T) {
	origVersion := Version
	t.Cleanup(func() { Version = origVersion })

	Version = "9.9.9"
	if out := captureStdout(t, PrintVersion); !strings.Contains(out, "9.9.9") {
		t.Errorf("PrintVersion output %q, want it to contain the version", out)
	}

	Version = ""
	if out := captureStdout(t, PrintVersion); !strings.Contains(out, "(n/a)") {
		t.Errorf("PrintVersion output %q, want %q for an unstamped build", out, "(n/a)")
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
