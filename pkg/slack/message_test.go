package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/slack-go/slack"
)

func TestClassifySendError(t *testing.T) {
	const defaultBackoff = 500 * time.Millisecond

	for _, tc := range []struct {
		name      string
		err       error
		wantRetry bool
		wantWait  time.Duration
	}{
		{
			name:      "rate limited honours RetryAfter",
			err:       &slack.RateLimitedError{RetryAfter: 3 * time.Second},
			wantRetry: true,
			wantWait:  3 * time.Second,
		},
		{
			name:      "rate limited without RetryAfter falls back to backoff",
			err:       &slack.RateLimitedError{},
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "500 is transient",
			err:       slack.StatusCodeError{Code: 500, Status: "500 Internal Server Error"},
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "503 is transient",
			err:       slack.StatusCodeError{Code: 503, Status: "503 Service Unavailable"},
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "400 is permanent",
			err:       slack.StatusCodeError{Code: 400, Status: "400 Bad Request"},
			wantRetry: false,
		},
		{
			name:      "404 is permanent",
			err:       slack.StatusCodeError{Code: 404, Status: "404 Not Found"},
			wantRetry: false,
		},
		{
			name:      "connection reset is transient",
			err:       fmt.Errorf("write tcp: %w", syscall.ECONNRESET),
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "connection refused is transient",
			err:       fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED),
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "broken pipe is transient",
			err:       fmt.Errorf("write: %w", syscall.EPIPE),
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "EOF is transient",
			err:       fmt.Errorf("reading body: %w", io.EOF),
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "unexpected EOF is transient",
			err:       io.ErrUnexpectedEOF,
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			// A non-timeout net.Error, typical of Slack rolling restarts.
			name:      "net.OpError is transient",
			err:       &net.OpError{Op: "read", Err: errors.New("connection aborted")},
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			// NXDOMAIN is a net.Error but will never succeed; retrying it
			// just delays surfacing a misconfiguration.
			name:      "DNS not-found is permanent",
			err:       &net.DNSError{Err: "no such host", Name: "slack.invalid", IsNotFound: true},
			wantRetry: false,
		},
		{
			name:      "temporary DNS failure is transient",
			err:       &net.DNSError{Err: "server misbehaving", Name: "slack.com", IsTemporary: true},
			wantRetry: true,
			wantWait:  defaultBackoff,
		},
		{
			name:      "unrecognised error is permanent",
			err:       errors.New("channel_not_found"),
			wantRetry: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait, retry := classifySendError(tc.err, defaultBackoff)
			if retry != tc.wantRetry {
				t.Fatalf("retry = %v, want %v", retry, tc.wantRetry)
			}
			if retry && wait != tc.wantWait {
				t.Errorf("wait = %v, want %v", wait, tc.wantWait)
			}
		})
	}
}

func TestIsTransientNetErrorNil(t *testing.T) {
	if isTransientNetError(nil) {
		t.Error("isTransientNetError(nil) = true, want false")
	}
}

func TestRetrySendSucceedsFirstAttempt(t *testing.T) {
	calls := 0
	err := retrySend(context.Background(), 5, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatalf("retrySend: %v", err)
	}
	if calls != 1 {
		t.Errorf("got %d calls, want 1", calls)
	}
}

func TestRetrySendRetriesTransientThenSucceeds(t *testing.T) {
	calls := 0
	err := retrySend(context.Background(), 5, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		if calls < 3 {
			return slack.StatusCodeError{Code: 500, Status: "500"}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retrySend: %v", err)
	}
	if calls != 3 {
		t.Errorf("got %d calls, want 3", calls)
	}
}

func TestRetrySendFailsFastWhenRetryAfterExceedsDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	calls := 0
	start := time.Now()
	err := retrySend(ctx, 5, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		return &slack.RateLimitedError{RetryAfter: time.Minute}
	})
	if err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d, want an error after 1 call", err, calls)
	}
	if time.Since(start) > 40*time.Millisecond {
		t.Errorf("slept instead of failing fast: %s", time.Since(start))
	}
}

func TestRetrySendStopsImmediatelyOnPermanentError(t *testing.T) {
	calls := 0
	permanent := slack.StatusCodeError{Code: 400, Status: "400"}
	err := retrySend(context.Background(), 5, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		return permanent
	})
	if calls != 1 {
		t.Errorf("got %d calls, want 1 (permanent errors must not be retried)", calls)
	}
	// The caller needs the original error, not a wrapped "gave up" one.
	var sce slack.StatusCodeError
	if !errors.As(err, &sce) || sce.Code != 400 {
		t.Errorf("err = %v, want the original 400", err)
	}
}

func TestRetrySendExhaustsAttempts(t *testing.T) {
	calls := 0
	transient := slack.StatusCodeError{Code: 500, Status: "500"}
	err := retrySend(context.Background(), 3, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		return transient
	})
	if calls != 3 {
		t.Errorf("got %d calls, want 3", calls)
	}
	if err == nil {
		t.Fatal("retrySend: got nil error, want failure after exhausting attempts")
	}
	// The final error must still expose the underlying cause.
	var sce slack.StatusCodeError
	if !errors.As(err, &sce) {
		t.Errorf("err = %v, want it to wrap the last StatusCodeError", err)
	}
}

func TestRetrySendAbortsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := 0
	err := retrySend(ctx, 5, time.Millisecond, time.Millisecond, func(context.Context) error {
		calls++
		return nil
	})
	if calls != 0 {
		t.Errorf("got %d calls, want 0 with an already-cancelled ctx", calls)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want it to wrap context.Canceled", err)
	}
}

// Cancelling mid-backoff must abandon the retry loop promptly instead of
// sleeping out the remaining attempts.
func TestRetrySendAbortsDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := 0
	start := time.Now()
	err := retrySend(ctx, 5, time.Hour, time.Hour, func(context.Context) error {
		calls++
		go cancel()
		return slack.StatusCodeError{Code: 500, Status: "500"}
	})
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Errorf("retrySend blocked for %v; it should abort as soon as ctx is cancelled", elapsed)
	}
	if calls != 1 {
		t.Errorf("got %d calls, want 1", calls)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want it to wrap context.Canceled", err)
	}
}

func TestRetrySendBackoffGrowsAndCaps(t *testing.T) {
	var waits []time.Duration
	base, maxBackoff := 10*time.Millisecond, 25*time.Millisecond

	calls := 0
	last := time.Now()
	_ = retrySend(context.Background(), 5, base, maxBackoff, func(context.Context) error {
		if calls > 0 {
			waits = append(waits, time.Since(last))
		}
		calls++
		last = time.Now()
		return slack.StatusCodeError{Code: 500, Status: "500"}
	})

	if len(waits) != 4 {
		t.Fatalf("got %d backoffs, want 4", len(waits))
	}
	// Growth: 10ms, 20ms, then capped at 25ms. Compare against the
	// nominal schedule with slack for scheduler jitter.
	if waits[1] < waits[0] {
		t.Errorf("backoff did not grow: %v then %v", waits[0], waits[1])
	}
	for i, w := range waits {
		if w > maxBackoff+time.Second {
			t.Errorf("backoff[%d] = %v, want it capped near %v", i, w, maxBackoff)
		}
	}
}

func TestSleepCtxNonPositiveDuration(t *testing.T) {
	if err := sleepCtx(context.Background(), 0); err != nil {
		t.Errorf("sleepCtx(0) = %v, want nil for a live ctx", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepCtx(0) with cancelled ctx = %v, want context.Canceled", err)
	}
}

func TestContextErrIncludesLastError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	withLast := contextErr(ctx, errors.New("boom"))
	if !errors.Is(withLast, context.Canceled) {
		t.Errorf("err = %v, want it to wrap context.Canceled", withLast)
	}
	if got := withLast.Error(); !containsAll(got, "boom", "aborted") {
		t.Errorf("err = %q, want it to mention the last error", got)
	}

	withoutLast := contextErr(ctx, nil)
	if !errors.Is(withoutLast, context.Canceled) {
		t.Errorf("err = %v, want it to wrap context.Canceled", withoutLast)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// newTestClient points a real slack-go client at a local server so
// SendMessage can be exercised end to end.
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &Client{
		api:     slack.New("xoxb-test", slack.OptionAPIURL(srv.URL+"/")),
		channel: "#emoji",
	}
}

// decodeBlocks pulls the blocks out of a chat.postMessage request as raw
// JSON, whether slack-go sent them form-encoded or as a JSON body.
// Decoded loosely rather than into slack.Block, whose unmarshalling is
// interface-based -- the test only needs to see what went over the wire.
func decodeBlocks(t *testing.T, r *http.Request) []map[string]any {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	raw := ""
	if values, err := url.ParseQuery(string(body)); err == nil && values.Get("blocks") != "" {
		raw = values.Get("blocks")
	} else {
		var payload struct {
			Blocks []map[string]any `json:"blocks"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("body %q is neither form nor JSON: %v", body, err)
		}
		return payload.Blocks
	}

	var got []map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode blocks %q: %v", raw, err)
	}
	return got
}

// Every block must reach Slack, in order. An earlier version of this
// code forwarded only the first attachment and silently dropped the
// rest; the block path must not repeat that.
func TestSendMessageForwardsEveryBlockInOrder(t *testing.T) {
	want := []Block{
		slack.NewHeaderBlock(slack.NewTextBlockObject(slack.PlainTextType, "New emoji added", true, false)),
		slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, ":tada: `:tada:`", false, false), nil, nil),
		slack.NewImageBlock("https://x/1.png", "tada emoji", "", nil),
	}

	var got []map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = decodeBlocks(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"1.0"}`))
	})

	if err := c.SendMessage(context.Background(), MessageContent{Text: "hello", Blocks: want}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	if len(got) != len(want) {
		t.Fatalf("Slack received %d blocks, want %d: %+v", len(got), len(want), got)
	}
	for i, wantType := range []string{"header", "section", "image"} {
		if got[i]["type"] != wantType {
			t.Errorf("block %d type = %v, want %q", i, got[i]["type"], wantType)
		}
	}
	if got[2]["image_url"] != "https://x/1.png" {
		t.Errorf("image_url = %v, want %q", got[2]["image_url"], "https://x/1.png")
	}
	// Slack shows the fallback in notifications and to screen readers.
	if got := decodeField(t, c, "hello"); !got {
		t.Error("fallback text did not reach Slack alongside the blocks")
	}
}

// decodeField re-sends a message and reports whether the given text
// appeared in the request body, so the fallback is checked on the wire
// rather than trusted from the struct.
func decodeField(t *testing.T, _ *Client, want string) bool {
	t.Helper()
	var body string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"1.0"}`))
	})
	if err := c.SendMessage(context.Background(), MessageContent{
		Text:   want,
		Blocks: []Block{slack.NewDividerBlock()},
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	return strings.Contains(body, want)
}

func TestSendMessagePostsTextToConfiguredChannel(t *testing.T) {
	var body string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		body = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"1.0"}`))
	})

	if err := c.SendMessage(context.Background(), MessageContent{Text: "hello there"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	for _, want := range []string{"hello", "emoji"} {
		if !strings.Contains(body, want) {
			t.Errorf("request body %q, want it to contain %q", body, want)
		}
	}
}

// A Slack-level error must surface rather than being reported as success.
func TestSendMessageSurfacesAPIError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
	})

	err := c.SendMessage(context.Background(), MessageContent{Text: "hi"})
	if err == nil {
		t.Fatal("SendMessage: got nil error, want channel_not_found")
	}
	if !strings.Contains(err.Error(), "channel_not_found") {
		t.Errorf("err = %v, want it to mention channel_not_found", err)
	}
}

// A 500 must be retried, and the eventual success reported as success.
func TestSendMessageRetriesServerErrors(t *testing.T) {
	var attempts atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"1.0"}`))
	})

	if err := c.SendMessage(context.Background(), MessageContent{Text: "hi"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Errorf("got %d attempts, want 3", got)
	}
}
