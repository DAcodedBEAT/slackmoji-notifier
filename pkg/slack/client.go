package slack

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
)

// Client is the concrete Slack client backed by slack-go's socket mode.
type Client struct {
	api          *slack.Client
	socketClient *socketmode.Client
	channel      string
	eventHandler EventHandler
	// connected reflects the last observed socket mode connection state.
	// Updated from the event loop; read from health probes.
	connected atomic.Bool
}

// IsConnected reports whether the socket mode connection is currently up.
// Safe to call from any goroutine.
func (c *Client) IsConnected() bool {
	return c.connected.Load()
}

type ClientOption func(*Client)

func NewClient(options ...ClientOption) (*Client, error) {
	client := &Client{}

	for _, option := range options {
		option(client)
	}

	if client.api == nil {
		return nil, errors.New("slack API client must be provided")
	}
	if client.socketClient == nil {
		return nil, errors.New("slack socket mode client must be provided")
	}
	if client.channel == "" {
		return nil, errors.New("channel name must be provided")
	}

	return client, nil
}

func WithAPIToken(botToken, appToken string) ClientOption {
	return func(c *Client) {
		c.api = slack.New(botToken, slack.OptionAppLevelToken(appToken))
		c.socketClient = socketmode.New(
			c.api,
			socketmode.OptionDebug(false),
			socketmode.OptionLog(nil),
		)
	}
}

func WithChannel(channel string) ClientOption {
	return func(c *Client) {
		c.channel = channel
	}
}

func WithEventHandler(handler EventHandler) ClientOption {
	return func(c *Client) {
		c.eventHandler = handler
	}
}

// ListEmojis returns the workspace's current custom emojis as a map of
// name -> URL (or alias:target for aliases). Used to reconcile the store
// on startup and after socket reconnect, so we don't notify for emojis
// that already existed during the outage window.
func (c *Client) ListEmojis(ctx context.Context) (map[string]string, error) {
	return c.api.GetEmojiContext(ctx)
}

// SetEventHandler swaps the handler after construction. Safe to call
// before ListenForEvents; concurrent calls during dispatch are the
// caller's responsibility to serialize.
func (c *Client) SetEventHandler(handler EventHandler) {
	c.eventHandler = handler
}
