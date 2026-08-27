package slack

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
)

// Client is the concrete Slack client backed by slack-go's socket mode.
type Client struct {
	api          *slack.Client
	socketClient *socketmode.Client
	channel      string
	// eventHandler is stored atomically because the handler is read by
	// every worker goroutine in ListenForEvents while SetEventHandler
	// may be called from another.
	eventHandler atomic.Pointer[EventHandler]
	// workers is the size of the event handling pool.
	workers int
	// partitionKeyFn routes events to worker queues; see partitionFor.
	partitionKeyFn atomic.Pointer[PartitionKeyFunc]
	// rotate spreads keyless events across partitions.
	rotate atomic.Uint32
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
	if client.workers == 0 {
		client.workers = defaultWorkers
	}
	if client.workers < 0 {
		return nil, fmt.Errorf("workers must be positive, got %d", client.workers)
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
		c.SetEventHandler(handler)
	}
}

// WithWorkers sets how many events are handled concurrently. Zero means
// defaultWorkers. Concurrency also requires a partition key — see
// SetPartitionKey.
func WithWorkers(n int) ClientOption {
	return func(c *Client) {
		c.workers = n
	}
}

// WithPartitionKey sets the event partition key at construction time.
func WithPartitionKey(fn PartitionKeyFunc) ClientOption {
	return func(c *Client) {
		c.SetPartitionKey(fn)
	}
}

// ListEmojis returns the workspace's current custom emojis as a map of
// name -> URL (or alias:target for aliases). Used to reconcile the store
// on startup and after socket reconnect, so we don't notify for emojis
// that already existed during the outage window.
func (c *Client) ListEmojis(ctx context.Context) (map[string]string, error) {
	return c.api.GetEmojiContext(ctx)
}

// SetEventHandler swaps the handler after construction. Safe to call at
// any time, including while ListenForEvents is running; in-flight
// handler invocations are unaffected.
func (c *Client) SetEventHandler(handler EventHandler) {
	if handler == nil {
		c.eventHandler.Store(nil)
		return
	}
	c.eventHandler.Store(&handler)
}

// handler returns the current event handler, or nil if none is set.
func (c *Client) handler() EventHandler {
	if h := c.eventHandler.Load(); h != nil {
		return *h
	}
	return nil
}

// SetPartitionKey installs the function that decides which events must
// be handled in order relative to each other. Without one, events are
// handled by a single worker, because concurrent handling of unrelated
// and related events cannot be told apart.
//
// Must be called before ListenForEvents: the partition count is fixed
// when the worker pool starts.
func (c *Client) SetPartitionKey(fn PartitionKeyFunc) {
	if fn == nil {
		c.partitionKeyFn.Store(nil)
		return
	}
	c.partitionKeyFn.Store(&fn)
}

// partitionKey returns the current partition key function, or nil.
func (c *Client) partitionKey() PartitionKeyFunc {
	if fn := c.partitionKeyFn.Load(); fn != nil {
		return *fn
	}
	return nil
}
