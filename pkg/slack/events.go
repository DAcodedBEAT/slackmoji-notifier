package slack

import (
	"context"
	"errors"

	"github.com/rs/zerolog/log"
	"github.com/slack-go/slack/socketmode"
)

// EventHandler is a function type for handling Slack events.
type EventHandler func(ctx context.Context, event socketmode.Event)

// ListenForEvents drives the socket mode connection and dispatches events
// through the registered handler until ctx is cancelled or the underlying
// connection fails. It blocks; callers cancel ctx (or wait for the
// returned error) to stop. Returns nil if ctx was cancelled cleanly,
// otherwise the underlying error from socketClient.RunContext.
func (c *Client) ListenForEvents(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer c.connected.Store(false)

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- c.socketClient.RunContext(ctx)
	}()

	for {
		select {
		case <-ctx.Done():
			err := <-runErrCh
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		case evt, ok := <-c.socketClient.Events:
			if !ok {
				// Events channel closed by the SDK; wait for the socket
				// goroutine to surface the reason.
				cancel()
				err := <-runErrCh
				if errors.Is(err, context.Canceled) {
					return nil
				}
				return err
			}
			c.dispatch(ctx, evt)
		}
	}
}

func (c *Client) dispatch(ctx context.Context, evt socketmode.Event) {
	c.trackConnection(evt)
	if c.eventHandler == nil {
		return
	}
	// Recover from panics so one bad event doesn't crash the whole
	// process. Slack retries most events, so a lost event is
	// preferable to a restart-loop that panics on every replay.
	defer func() {
		if r := recover(); r != nil {
			log.Error().
				Interface("panic", r).
				Str("event_type", string(evt.Type)).
				Msg("event handler panicked; dropping this event and continuing")
		}
	}()
	c.eventHandler(ctx, evt)
}

// trackConnection updates the connected flag from socket mode lifecycle
// events. Only the transitions we care about for healthcheck are handled;
// everything else is passed through unchanged.
func (c *Client) trackConnection(evt socketmode.Event) {
	switch evt.Type {
	case socketmode.EventTypeConnected, socketmode.EventTypeHello:
		if c.connected.CompareAndSwap(false, true) {
			log.Info().Msg("slack socket mode connected")
		}
	case socketmode.EventTypeConnecting,
		socketmode.EventTypeDisconnect,
		socketmode.EventTypeConnectionError,
		socketmode.EventTypeInvalidAuth:
		if c.connected.CompareAndSwap(true, false) {
			log.Warn().Str("event", string(evt.Type)).Msg("slack socket mode disconnected")
		}
	}
}
