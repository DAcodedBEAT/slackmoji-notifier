package slack

import (
	"context"
	"errors"
	"hash/fnv"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/slack-go/slack/socketmode"

	"github.com/particledecay/slackmoji-notifier/pkg/metrics"
)

// EventHandler is a function type for handling Slack events.
type EventHandler func(ctx context.Context, event socketmode.Event)

// PartitionKeyFunc derives an ordering key from an event. Events sharing
// a key are handled by the same worker, in arrival order; events with
// different keys may be handled concurrently.
//
// Returning "" means "no ordering requirement" — the event is spread
// across partitions freely.
type PartitionKeyFunc func(event socketmode.Event) string

const (
	// defaultWorkers is how many events are handled concurrently.
	//
	// Handling an emoji_changed event costs an LLM round trip plus a
	// Slack post — seconds, not microseconds. Running the handler
	// inline on the receive loop meant a bulk emoji upload was
	// processed strictly serially, and nothing else (including acks)
	// moved until each one finished. A small pool is enough: the work
	// is entirely I/O-bound and Slack rate limits the posts anyway.
	defaultWorkers = 4
	// eventQueueDepth buffers events that have been acked but not yet
	// handled. Deep enough to absorb a burst of an emoji pack upload
	// without making the receive loop wait on a worker.
	eventQueueDepth = 64
	// drainTimeout bounds how long shutdown waits for queued events.
	drainTimeout = 15 * time.Second
)

// ListenForEvents drives the socket mode connection and dispatches events
// through the registered handler until ctx is cancelled or the underlying
// connection fails. It blocks; callers cancel ctx (or wait for the
// returned error) to stop. Returns nil if ctx was cancelled cleanly,
// otherwise the underlying error from socketClient.RunContext.
//
// Events are acknowledged on the receive loop and handled by a pool of
// workers, so a slow handler delays neither the ack nor other events.
// All workers have returned by the time this function does, so it is
// safe for the caller to tear down handler dependencies (the store, for
// instance) once it returns.
func (c *Client) ListenForEvents(parent context.Context) error {
	// Handlers run on a context detached from parent so that SIGTERM does
	// not fail every already-acked event still queued; drainTimeout bounds
	// how long shutdown waits for them.
	handlerCtx, stopHandlers := context.WithCancel(context.WithoutCancel(parent))
	defer stopHandlers()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer func() {
		c.connected.Store(false)
		metrics.SocketConnected.Set(0)
	}()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- c.socketClient.RunContext(ctx)
	}()

	// One queue per worker, rather than one shared queue, so that events
	// routed to the same partition are handled strictly in arrival
	// order. See partitionFor.
	partitions := c.partitionCount()
	metrics.SeedPartitions(partitions)
	queues := make([]chan socketmode.Event, partitions)
	var wg sync.WaitGroup
	for i := range queues {
		queues[i] = make(chan socketmode.Event, eventQueueDepth)
		wg.Go(func() { c.runWorker(handlerCtx, strconv.Itoa(i), queues[i]) })
	}
	// Registered last, so it runs first on return: drain the workers
	// before the deferred cancel() above pulls the context out from
	// under any in-flight handler.
	defer func() {
		for _, q := range queues {
			close(q)
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(drainTimeout):
			log.Warn().Dur("timeout", drainTimeout).Msg("drain timed out; cancelling in-flight handlers")
			stopHandlers()
			<-done
		}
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
			c.receive(ctx, evt, queues)
		}
	}
}

// runWorker drains one partition queue until it is closed. It owns the
// dequeue half of the queue-depth gauge; receive owns the enqueue half.
// Keeping both in this file is deliberate — split across goroutines they
// would drift the moment one path gained an early return.
func (c *Client) runWorker(ctx context.Context, partition string, in <-chan socketmode.Event) {
	for evt := range in {
		metrics.EventQueueDepth.WithLabelValues(partition).Dec()
		c.handle(ctx, evt)
	}
}

// partitionCount is how many independent worker queues to run. Without a
// partition key there is no way to keep related events together, so we
// fall back to a single serial worker rather than silently reordering
// them.
func (c *Client) partitionCount() int {
	if c.partitionKey() == nil {
		return 1
	}
	return c.workers
}

// receive runs on the socket receive loop for every inbound event. It
// does only work that must be immediate and ordered — connection
// bookkeeping and the ack — then routes the event to a worker.
func (c *Client) receive(ctx context.Context, evt socketmode.Event, queues []chan socketmode.Event) {
	c.trackConnection(evt)
	c.ack(evt)
	metrics.SocketEventsReceived.WithLabelValues(string(evt.Type)).Inc()

	partition := c.partitionFor(evt, len(queues))
	queue := queues[partition]
	label := strconv.Itoa(partition)

	// Inc before the send: the worker's Dec can otherwise run first and
	// push the gauge negative.
	gauge := metrics.EventQueueDepth.WithLabelValues(label)
	gauge.Inc()
	select {
	case queue <- evt:
		return
	default:
		// Queue full; fall through to the blocking path below.
	}

	// A full partition means this loop is about to block, which stops
	// acking, which makes Slack redeliver everything in flight. Blocking
	// is still the least-bad response — dropping the event would lose a
	// notification, and diverting it to another partition would reorder
	// events for one emoji — but it used to happen silently, so a
	// backlog looked like nothing at all from the outside.
	metrics.EventQueueFull.WithLabelValues(label).Inc()
	log.Warn().
		Str("event_type", string(evt.Type)).
		Str("partition", label).
		Int("capacity", cap(queue)).
		Msg("event queue full; receive loop blocking, acks paused and Slack may redeliver")

	select {
	case queue <- evt:
		metrics.EventQueueDepth.WithLabelValues(label).Inc()
	case <-ctx.Done():
		metrics.EventsDropped.Inc()
		log.Warn().Str("event_type", string(evt.Type)).Msg("dropping event; shutting down")
	}
}

// partitionFor picks the worker queue for an event. Events that share a
// partition key land on the same queue and are therefore handled in
// arrival order, which matters because Slack can emit an add and a
// remove for one emoji back to back: handling those out of order would
// announce an emoji that no longer exists.
//
// Events with no key (lifecycle events, and anything the key function
// doesn't recognise) all land on partition 0. There is a handful of them
// per connection and handling one is trivial, so spreading them was
// bookkeeping for no gain.
func (c *Client) partitionFor(evt socketmode.Event, partitions int) int {
	if partitions <= 1 {
		return 0
	}
	keyFn := c.partitionKey()
	if keyFn == nil {
		return 0
	}
	key := keyFn(evt)
	if key == "" {
		return 0
	}
	h := fnv.New32a()
	// Hash32a.Write never returns an error.
	_, _ = h.Write([]byte(key))
	return int(h.Sum32() % uint32(partitions))
}

// ack acknowledges the request envelope. slack-go does not do this for
// us, and Slack redelivers any envelope it hasn't seen an ack for within
// a few seconds — which an LLM round trip always exceeds. Unacked
// events therefore arrived two or three times each and counted against
// the app's Slack-side failure rate.
//
// Acking here, before the handler runs, is the point: the ack means
// "received", not "processed". Duplicate suppression is the store's job
// (see notifier's MarkSeen), so an ack we send and then fail to act on
// costs a missed notification, not a duplicate one.
//
// Only request-bearing envelopes carry an ID; `hello` and `disconnect`
// arrive as Requests with an empty EnvelopeID and must not be acked.
func (c *Client) ack(evt socketmode.Event) {
	if evt.Request == nil || evt.Request.EnvelopeID == "" {
		return
	}
	if err := c.socketClient.Ack(*evt.Request); err != nil {
		metrics.SocketAckFailures.Inc()
		log.Warn().Err(err).
			Str("event_type", string(evt.Type)).
			Msg("failed to ack socket mode request; Slack will redeliver")
	}
}

// handle invokes the registered event handler. Runs on a worker
// goroutine, so it must not assume it is the only one in flight.
func (c *Client) handle(ctx context.Context, evt socketmode.Event) {
	handler := c.handler()
	if handler == nil {
		return
	}
	// Recover from panics so one bad event doesn't crash the whole
	// process. Slack retries most events, so a lost event is
	// preferable to a restart-loop that panics on every replay.
	defer func() {
		if r := recover(); r != nil {
			metrics.HandlerPanics.Inc()
			log.Error().
				Interface("panic", r).
				Str("event_type", string(evt.Type)).
				Msg("event handler panicked; dropping this event and continuing")
		}
	}()
	handler(ctx, evt)
}

// trackConnection updates the connected flag from socket mode lifecycle
// events. Only the transitions we care about for healthcheck are handled;
// everything else is passed through unchanged.
func (c *Client) trackConnection(evt socketmode.Event) {
	switch evt.Type {
	case socketmode.EventTypeConnected, socketmode.EventTypeHello:
		if c.connected.CompareAndSwap(false, true) {
			metrics.SocketConnected.Set(1)
			log.Info().Msg("slack socket mode connected")
		}
	case socketmode.EventTypeConnecting,
		socketmode.EventTypeDisconnect,
		socketmode.EventTypeConnectionError,
		socketmode.EventTypeInvalidAuth:
		if c.connected.CompareAndSwap(true, false) {
			metrics.SocketConnected.Set(0)
			metrics.SocketDisconnects.Inc()
			log.Warn().Str("event", string(evt.Type)).Msg("slack socket mode disconnected")
		}
	}
}
