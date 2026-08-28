package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// LOG_FORMAT=json must emit one parseable object per line -- the whole
// point is that an aggregator can read it.
func TestNewLoggerJSONIsParseable(t *testing.T) {
	var buf bytes.Buffer
	l := newLogger("json", &buf)
	l.Info().Str("emoji", "tada").Msg("handling new emoji")

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\ngot: %s", err, buf.String())
	}
	if got["message"] != "handling new emoji" {
		t.Errorf("message = %v, want %q", got["message"], "handling new emoji")
	}
	if got["emoji"] != "tada" {
		t.Errorf("emoji field = %v, want %q", got["emoji"], "tada")
	}
	// Without a timestamp, aggregated logs fall back to ingest time.
	if _, ok := got["time"]; !ok {
		t.Errorf("no timestamp in output: %s", buf.String())
	}
}

// Anything other than "json" keeps the console writer, so an unset or
// misspelled value degrades to the readable format rather than breaking.
func TestNewLoggerDefaultsToConsole(t *testing.T) {
	for _, format := range []string{"", "console", "pretty", "jsonl"} {
		var buf bytes.Buffer
		l := newLogger(format, &buf)
		l.Info().Msg("hello")

		if json.Valid(bytes.TrimSpace(buf.Bytes())) {
			t.Errorf("LOG_FORMAT=%q produced JSON, want console output: %s", format, buf.String())
		}
		if !strings.Contains(buf.String(), "hello") {
			t.Errorf("LOG_FORMAT=%q lost the message: %s", format, buf.String())
		}
	}
}

// Operators set env vars inconsistently; JSON should not hinge on case or
// a stray space.
func TestNewLoggerJSONAcceptsMessyValues(t *testing.T) {
	for _, format := range []string{"json", "JSON", "Json", " json "} {
		var buf bytes.Buffer
		l := newLogger(format, &buf)
		l.Info().Msg("hello")

		if !json.Valid(bytes.TrimSpace(buf.Bytes())) {
			t.Errorf("LOG_FORMAT=%q did not produce JSON: %s", format, buf.String())
		}
	}
}
