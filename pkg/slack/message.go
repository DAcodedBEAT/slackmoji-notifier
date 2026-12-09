package slack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/slack-go/slack"

	"github.com/particledecay/slackmoji-notifier/pkg/metrics"
)

// Block is slack-go's Block Kit block interface, re-exported so callers
// can build layouts without importing slack-go themselves.
type Block = slack.Block

// MessageContent is one outbound Slack message.
//
// Blocks carry the layout. Text is the notification and accessibility
// fallback -- Slack shows it in push notifications and screen readers
// render it instead of the blocks, so it must summarise them rather than
// being left empty.
type MessageContent struct {
	Text   string
	Blocks []Block
}

// Retry policy for SendMessage.
const (
	sendMessageMaxAttempts = 5
	sendMessageBaseBackoff = 500 * time.Millisecond
	sendMessageMaxBackoff  = 8 * time.Second
)

// SendMessage sends a message to the configured Slack channel, retrying on
// transient failures (rate limits, 5xx, temporary network errors) with
// exponential backoff. Permanent 4xx client errors return immediately.
func (c *Client) SendMessage(ctx context.Context, content MessageContent) error {
	opts := buildMessageOptions(content)

	err := retrySend(ctx, sendMessageMaxAttempts, sendMessageBaseBackoff, sendMessageMaxBackoff, func(ctx context.Context) error {
		_, _, err := c.api.PostMessageContext(ctx, c.channel, opts...)
		return err
	})
	// Counted here rather than inside retrySend so one message is one
	// observation regardless of how many attempts it took.
	if err != nil {
		metrics.SlackMessages.WithLabelValues("failed").Inc()
		return err
	}
	metrics.SlackMessages.WithLabelValues("sent").Inc()
	return nil
}

// buildMessageOptions translates our MessageContent into slack-go
// options. MsgOptionText supplies the fallback that accompanies the
// blocks; it is not rendered in the channel when blocks are present.
func buildMessageOptions(content MessageContent) []slack.MsgOption {
	opts := []slack.MsgOption{slack.MsgOptionText(content.Text, false)}
	if len(content.Blocks) == 0 {
		return opts
	}
	return append(opts, slack.MsgOptionBlocks(content.Blocks...))
}

// retrySend runs fn with exponential backoff. It retries on rate-limit,
// 5xx and temporary network errors; returns immediately on permanent
// errors (4xx) or when ctx is cancelled.
func retrySend(ctx context.Context, maxAttempts int, baseBackoff, maxBackoff time.Duration, fn func(context.Context) error) error {
	var lastErr error
	backoff := baseBackoff

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return contextErr(ctx, lastErr)
		}

		err := fn(ctx)
		if err == nil {
			return nil
		}
		lastErr = err

		wait, retry := classifySendError(err, backoff)
		if !retry {
			return err
		}
		if attempt == maxAttempts {
			break
		}
		// Waiting past the deadline only burns the budget; fail now.
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < wait {
			return fmt.Errorf("slack SendMessage: retry wait %s exceeds remaining deadline: %w", wait, err)
		}

		log.Warn().Err(err).Int("attempt", attempt).Int("max_attempts", maxAttempts).Dur("backoff", wait).Msg("transient slack error, retrying")

		if err := sleepCtx(ctx, wait); err != nil {
			return contextErr(ctx, lastErr)
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}

	return fmt.Errorf("slack SendMessage failed after %d attempts: %w", maxAttempts, lastErr)
}

// classifySendError decides whether err should be retried and, if so,
// how long to wait before the next attempt.
func classifySendError(err error, defaultBackoff time.Duration) (time.Duration, bool) {
	var rle *slack.RateLimitedError
	if errors.As(err, &rle) {
		wait := rle.RetryAfter
		if wait <= 0 {
			wait = defaultBackoff
		}
		return wait, true
	}

	var sce slack.StatusCodeError
	if errors.As(err, &sce) {
		if sce.Code >= 500 && sce.Code < 600 {
			return defaultBackoff, true
		}
		return 0, false
	}

	// Network-level failures: any net.Error, io.EOF/UnexpectedEOF, or a
	// wrapped ECONNRESET/ECONNREFUSED/EPIPE. Non-timeout net.Errors
	// (typical during Slack rolling restarts) must be retried too, not
	// just timeouts.
	if isTransientNetError(err) {
		return defaultBackoff, true
	}

	return 0, false
}

func isTransientNetError(err error) bool {
	if err == nil {
		return false
	}
	// Permanent DNS resolution failures (NXDOMAIN, "no such host") are
	// net.Errors but not transient. Fail fast so misconfig surfaces
	// immediately instead of burning the retry budget.
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return false
	}
	// Any other net.Error (timeout, non-timeout OpError, temporary DNS)
	// is treated as transient.
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func contextErr(ctx context.Context, lastErr error) error {
	cause := context.Cause(ctx)
	if lastErr != nil {
		return fmt.Errorf("slack SendMessage aborted (%w): last error: %v", cause, lastErr)
	}
	return fmt.Errorf("slack SendMessage aborted: %w", cause)
}
