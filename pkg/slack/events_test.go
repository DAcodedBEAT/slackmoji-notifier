package slack

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/slack-go/slack/socketmode"

	"github.com/particledecay/slackmoji-notifier/pkg/metrics"
)

// delta snapshots a counter or gauge and reports how far it has moved
// since. The metrics are package-level and client_golang has no reset,
// so every assertion here is a delta rather than an absolute value.
func delta(c prometheus.Collector) func() float64 {
	before := testutil.ToFloat64(c)
	return func() float64 { return testutil.ToFloat64(c) - before }
}

func TestNewClientValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    []ClientOption
		wantErr bool
	}{
		{
			name:    "no api client",
			opts:    []ClientOption{WithChannel("#general")},
			wantErr: true,
		},
		{
			name:    "no channel",
			opts:    []ClientOption{WithAPIToken("xoxb-x", "xapp-x")},
			wantErr: true,
		},
		{
			name: "valid",
			opts: []ClientOption{WithAPIToken("xoxb-x", "xapp-x"), WithChannel("#general")},
		},
		{
			name:    "negative workers",
			opts:    []ClientOption{WithAPIToken("xoxb-x", "xapp-x"), WithChannel("#general"), func(c *Client) { c.workers = -1 }},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewClient(tc.opts...)
			if tc.wantErr && err == nil {
				t.Error("NewClient: got nil error, want failure")
			}
			if !tc.wantErr && err != nil {
				t.Errorf("NewClient: %v", err)
			}
		})
	}
}

func TestNewClientDefaultsWorkers(t *testing.T) {
	c, err := NewClient(WithAPIToken("xoxb-x", "xapp-x"), WithChannel("#general"))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.workers != defaultWorkers {
		t.Errorf("workers = %d, want %d", c.workers, defaultWorkers)
	}

	c, err = NewClient(WithAPIToken("xoxb-x", "xapp-x"), WithChannel("#general"), func(c *Client) { c.workers = 2 })
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.workers != 2 {
		t.Errorf("workers = %d, want 2", c.workers)
	}
}

func TestSetEventHandlerRoundTrip(t *testing.T) {
	c := &Client{}
	if c.handler() != nil {
		t.Error("handler() on a fresh client: want nil")
	}

	called := false
	c.SetEventHandler(func(context.Context, socketmode.Event) { called = true })
	h := c.handler()
	if h == nil {
		t.Fatal("handler() after SetEventHandler: want non-nil")
	}
	h(context.Background(), socketmode.Event{})
	if !called {
		t.Error("stored handler was not the one invoked")
	}

	c.SetEventHandler(nil)
	if c.handler() != nil {
		t.Error("handler() after SetEventHandler(nil): want nil")
	}
}

// The ack guard is observable here: socketClient is nil, so an
// unguarded c.socketClient.Ack would panic. Requests without an
// envelope ID (`hello`, `disconnect`) must be skipped.
func TestAckSkipsEnvelopelessRequests(t *testing.T) {
	c := &Client{}
	for _, tc := range []struct {
		name string
		evt  socketmode.Event
	}{
		{"no request at all", socketmode.Event{Type: socketmode.EventTypeConnected}},
		{"request without envelope id", socketmode.Event{
			Type:    socketmode.EventTypeHello,
			Request: &socketmode.Request{Type: "hello"},
		}},
		{"disconnect request", socketmode.Event{
			Type:    socketmode.EventTypeDisconnect,
			Request: &socketmode.Request{Type: "disconnect", Reason: "refresh_requested"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ack panicked, so it tried to ack an envelopeless request: %v", r)
				}
			}()
			c.ack(tc.evt)
		})
	}
}

func TestHandleRecoversFromPanickingHandler(t *testing.T) {
	c := &Client{}
	c.SetEventHandler(func(context.Context, socketmode.Event) {
		panic("handler exploded")
	})

	// No panic escapes: one bad event must not take the process down.
	c.handle(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI})

	// The client is still usable afterwards.
	var ran bool
	c.SetEventHandler(func(context.Context, socketmode.Event) { ran = true })
	c.handle(context.Background(), socketmode.Event{})
	if !ran {
		t.Error("client unusable after recovering from a panicking handler")
	}
}

func TestHandleWithNoHandlerIsInert(t *testing.T) {
	c := &Client{}
	c.handle(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI})
}

func TestReceiveEnqueuesEvent(t *testing.T) {
	c := &Client{}
	queue := make(chan socketmode.Event, 1)

	evt := socketmode.Event{Type: socketmode.EventTypeEventsAPI}
	c.receive(context.Background(), evt, []chan socketmode.Event{queue})

	select {
	case got := <-queue:
		if got.Type != evt.Type {
			t.Errorf("queued event type = %q, want %q", got.Type, evt.Type)
		}
	default:
		t.Error("receive did not enqueue the event")
	}
}

// A full queue during shutdown must not wedge the receive loop.
func TestReceiveDropsEventWhenContextCancelled(t *testing.T) {
	c := &Client{}
	queue := make(chan socketmode.Event) // unbuffered, nobody reading

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})
	go func() {
		c.receive(ctx, socketmode.Event{Type: socketmode.EventTypeEventsAPI}, []chan socketmode.Event{queue})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("receive blocked on a full queue with a cancelled ctx")
	}
}

// Connection state must update on the receive loop, not from a worker,
// so /readyz reflects reality immediately.
func TestReceiveTracksConnectionBeforeQueueing(t *testing.T) {
	c := &Client{}
	queue := make(chan socketmode.Event, 1)

	c.receive(context.Background(), socketmode.Event{Type: socketmode.EventTypeConnected}, []chan socketmode.Event{queue})
	if !c.IsConnected() {
		t.Error("IsConnected() = false immediately after receiving Connected")
	}
}

func TestTrackConnectionTransitions(t *testing.T) {
	c := &Client{}
	if c.IsConnected() {
		t.Error("IsConnected() on a fresh client: want false")
	}

	for _, up := range []socketmode.EventType{socketmode.EventTypeConnected, socketmode.EventTypeHello} {
		c := &Client{}
		c.trackConnection(socketmode.Event{Type: up})
		if !c.IsConnected() {
			t.Errorf("IsConnected() after %q: want true", up)
		}
	}

	for _, down := range []socketmode.EventType{
		socketmode.EventTypeConnecting,
		socketmode.EventTypeDisconnect,
		socketmode.EventTypeConnectionError,
		socketmode.EventTypeInvalidAuth,
	} {
		c := &Client{}
		c.trackConnection(socketmode.Event{Type: socketmode.EventTypeConnected})
		c.trackConnection(socketmode.Event{Type: down})
		if c.IsConnected() {
			t.Errorf("IsConnected() after %q: want false", down)
		}
	}
}

func TestTrackConnectionIgnoresUnrelatedEvents(t *testing.T) {
	c := &Client{}
	c.trackConnection(socketmode.Event{Type: socketmode.EventTypeConnected})
	c.trackConnection(socketmode.Event{Type: socketmode.EventTypeEventsAPI})
	if !c.IsConnected() {
		t.Error("an events_api event changed the connection state")
	}
}

// The point of the pool: a slow handler must not serialize the others.
// With workers=4 and four handlers that each block until all four have
// started, this only completes if they run concurrently.
func TestHandlersRunConcurrently(t *testing.T) {
	const workers = 4
	c := &Client{workers: workers}

	var wg sync.WaitGroup
	wg.Add(workers)
	entered := make(chan struct{}, workers)
	release := make(chan struct{})

	c.SetEventHandler(func(context.Context, socketmode.Event) {
		entered <- struct{}{}
		<-release
	})

	queue := make(chan socketmode.Event, workers)
	for range workers {
		go func() {
			defer wg.Done()
			for evt := range queue {
				c.handle(context.Background(), evt)
			}
		}()
	}
	for range workers {
		queue <- socketmode.Event{Type: socketmode.EventTypeEventsAPI}
	}

	for range workers {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("handlers did not run concurrently")
		}
	}
	close(release)
	close(queue)
	wg.Wait()
}

// --- partitioning --------------------------------------------------------

func keyed(key string) PartitionKeyFunc {
	return func(socketmode.Event) string { return key }
}

// Without a partition key there is no way to tell which events must stay
// ordered, so the pool must collapse to a single serial worker rather
// than reorder them.
func TestPartitionCountFallsBackToSerialWithoutKey(t *testing.T) {
	c := &Client{workers: 4}
	if got := c.partitionCount(); got != 1 {
		t.Errorf("partitionCount() without a key = %d, want 1", got)
	}

	c.SetPartitionKey(keyed("x"))
	if got := c.partitionCount(); got != 4 {
		t.Errorf("partitionCount() with a key = %d, want 4", got)
	}
}

// The core guarantee: one key always maps to one partition.
func TestPartitionForIsStableForSameKey(t *testing.T) {
	c := &Client{workers: 8}
	c.SetPartitionKey(func(evt socketmode.Event) string { return string(evt.Type) })

	first := c.partitionFor(socketmode.Event{Type: "party_parrot"}, 8)
	for range 100 {
		if got := c.partitionFor(socketmode.Event{Type: "party_parrot"}, 8); got != first {
			t.Fatalf("partitionFor returned %d then %d for the same key", first, got)
		}
	}
	if first < 0 || first >= 8 {
		t.Errorf("partition %d out of range [0,8)", first)
	}
}

func TestPartitionForSpreadsDistinctKeys(t *testing.T) {
	const partitions = 4
	c := &Client{workers: partitions}
	c.SetPartitionKey(func(evt socketmode.Event) string { return string(evt.Type) })

	seen := map[int]bool{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		seen[c.partitionFor(socketmode.Event{Type: socketmode.EventType(name)}, partitions)] = true
	}
	if len(seen) < 2 {
		t.Errorf("all %d distinct keys landed on one partition; hashing is not spreading", len(seen))
	}
}

// Keyless events (socket-mode lifecycle only) all go to one partition.
func TestPartitionForSendsKeylessEventsToOnePartition(t *testing.T) {
	const partitions = 4
	c := &Client{workers: partitions}
	c.SetPartitionKey(keyed(""))

	for range partitions * 2 {
		if got := c.partitionFor(socketmode.Event{}, partitions); got != 0 {
			t.Fatalf("keyless event routed to partition %d, want 0", got)
		}
	}
}

func TestPartitionForSinglePartition(t *testing.T) {
	c := &Client{workers: 1}
	c.SetPartitionKey(keyed("anything"))
	if got := c.partitionFor(socketmode.Event{}, 1); got != 0 {
		t.Errorf("partitionFor with 1 partition = %d, want 0", got)
	}
}

func TestSetPartitionKeyRoundTrip(t *testing.T) {
	c := &Client{}
	if c.partitionKey() != nil {
		t.Error("partitionKey() on a fresh client: want nil")
	}
	c.SetPartitionKey(keyed("k"))
	fn := c.partitionKey()
	if fn == nil {
		t.Fatal("partitionKey() after SetPartitionKey: want non-nil")
	}
	if got := fn(socketmode.Event{}); got != "k" {
		t.Errorf("stored key function returned %q, want %q", got, "k")
	}
	c.SetPartitionKey(nil)
	if c.partitionKey() != nil {
		t.Error("partitionKey() after SetPartitionKey(nil): want nil")
	}
}

// Regression for the reordering window the worker pool opened: two
// events for the same emoji must reach the handler in arrival order even
// though the pool is concurrent. Every event here shares a key, so they
// must all land on one queue and run sequentially.
func TestSameKeyEventsAreHandledInOrder(t *testing.T) {
	const partitions = 4
	const events = 25

	c := &Client{workers: partitions}
	c.SetPartitionKey(keyed("same_emoji"))

	var mu sync.Mutex
	var order []string
	c.SetEventHandler(func(_ context.Context, evt socketmode.Event) {
		mu.Lock()
		order = append(order, string(evt.Type))
		mu.Unlock()
		// Give a competing worker every chance to interleave.
		time.Sleep(time.Millisecond)
	})

	queues := make([]chan socketmode.Event, partitions)
	var wg sync.WaitGroup
	for i := range queues {
		queues[i] = make(chan socketmode.Event, events)
		wg.Add(1)
		go func(in <-chan socketmode.Event) {
			defer wg.Done()
			for evt := range in {
				c.handle(context.Background(), evt)
			}
		}(queues[i])
	}

	want := make([]string, 0, events)
	for i := range events {
		name := fmt.Sprintf("evt-%02d", i)
		want = append(want, name)
		c.receive(context.Background(), socketmode.Event{Type: socketmode.EventType(name)}, queues)
	}
	for _, q := range queues {
		close(q)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(order) != len(want) {
		t.Fatalf("handled %d events, want %d", len(order), len(want))
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("event %d handled out of order: got %q, want %q (full order: %v)", i, order[i], want[i], order)
		}
	}
}

// --- backpressure and instrumentation -----------------------------------

// A full partition is the one case where the receive loop stops making
// progress, and therefore stops acking, and therefore makes Slack
// redeliver. Blocking is the right behaviour — dropping would lose a
// notification and diverting would reorder — but it has to be reported.
func TestReceiveSurfacesQueueBackpressureWithoutDropping(t *testing.T) {
	full := delta(metrics.EventQueueFull.WithLabelValues("0"))
	dropped := delta(metrics.EventsDropped)

	c := &Client{}
	queue := make(chan socketmode.Event, 1)
	queue <- socketmode.Event{Type: socketmode.EventType("already-queued")}

	// Free a slot shortly after receive starts blocking, so the event is
	// delivered rather than dropped.
	go func() {
		time.Sleep(20 * time.Millisecond)
		<-queue
	}()

	done := make(chan struct{})
	go func() {
		c.receive(context.Background(), socketmode.Event{Type: socketmode.EventType("blocked")}, []chan socketmode.Event{queue})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("receive never completed after the queue drained")
	}

	if got := full(); got != 1 {
		t.Errorf("event_queue_full_total = %v, want 1", got)
	}
	if got := dropped(); got != 0 {
		t.Errorf("events_dropped_total = %v, want 0: a full queue must block, not drop", got)
	}
	select {
	case got := <-queue:
		if got.Type != socketmode.EventType("blocked") {
			t.Errorf("queued event = %q, want %q", got.Type, "blocked")
		}
	default:
		t.Error("event was neither queued nor dropped")
	}
}

// The uncontended path must not report backpressure.
func TestReceiveDoesNotReportBackpressureWhenQueueHasRoom(t *testing.T) {
	full := delta(metrics.EventQueueFull.WithLabelValues("0"))

	c := &Client{}
	queue := make(chan socketmode.Event, 4)
	c.receive(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI}, []chan socketmode.Event{queue})

	if got := full(); got != 0 {
		t.Errorf("event_queue_full_total = %v, want 0", got)
	}
}

// Depth is tracked with explicit Inc/Dec rather than len(chan), so the
// two halves have to agree: what receive adds, runWorker must remove.
func TestQueueDepthReturnsToZeroAfterDraining(t *testing.T) {
	depth := delta(metrics.EventQueueDepth.WithLabelValues("0"))

	c := &Client{}
	c.SetEventHandler(func(context.Context, socketmode.Event) {})
	queue := make(chan socketmode.Event, 8)
	queues := []chan socketmode.Event{queue}

	const events = 5
	for range events {
		c.receive(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI}, queues)
	}
	if got := depth(); got != events {
		t.Errorf("queue depth after %d enqueues = %v, want %d", events, got, events)
	}

	close(queue)
	c.runWorker(context.Background(), "0", queue)

	if got := depth(); got != 0 {
		t.Errorf("queue depth after draining = %v, want 0", got)
	}
}

// An event dropped at shutdown was already acked, so it is a lost
// notification and must be counted as one.
func TestDroppedEventsAreCounted(t *testing.T) {
	dropped := delta(metrics.EventsDropped)

	c := &Client{}
	queue := make(chan socketmode.Event) // unbuffered, nobody reading
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	c.receive(ctx, socketmode.Event{Type: socketmode.EventTypeEventsAPI}, []chan socketmode.Event{queue})

	if got := dropped(); got != 1 {
		t.Errorf("events_dropped_total = %v, want 1", got)
	}
}

func TestReceiveCountsEventsByType(t *testing.T) {
	eventsAPI := delta(metrics.SocketEventsReceived.WithLabelValues(string(socketmode.EventTypeEventsAPI)))
	hello := delta(metrics.SocketEventsReceived.WithLabelValues(string(socketmode.EventTypeHello)))

	c := &Client{}
	queue := make(chan socketmode.Event, 4)
	queues := []chan socketmode.Event{queue}

	c.receive(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI}, queues)
	c.receive(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI}, queues)
	c.receive(context.Background(), socketmode.Event{Type: socketmode.EventTypeHello}, queues)

	if got := eventsAPI(); got != 2 {
		t.Errorf("events_api count = %v, want 2", got)
	}
	if got := hello(); got != 1 {
		t.Errorf("hello count = %v, want 1", got)
	}
}

// The gauge behind /readyz and the disconnect counter must move with the
// connection, and only on an actual transition.
func TestConnectionMetricsFollowTransitions(t *testing.T) {
	disconnects := delta(metrics.SocketDisconnects)

	c := &Client{}
	c.trackConnection(socketmode.Event{Type: socketmode.EventTypeConnected})
	if got := testutil.ToFloat64(metrics.SocketConnected); got != 1 {
		t.Errorf("socket_connected after connect = %v, want 1", got)
	}

	// A repeat Connected is not a new transition.
	c.trackConnection(socketmode.Event{Type: socketmode.EventTypeHello})
	if got := disconnects(); got != 0 {
		t.Errorf("disconnects_total = %v, want 0", got)
	}

	c.trackConnection(socketmode.Event{Type: socketmode.EventTypeDisconnect})
	if got := testutil.ToFloat64(metrics.SocketConnected); got != 0 {
		t.Errorf("socket_connected after disconnect = %v, want 0", got)
	}
	if got := disconnects(); got != 1 {
		t.Errorf("disconnects_total = %v, want 1", got)
	}

	// And a repeat Disconnect must not double-count.
	c.trackConnection(socketmode.Event{Type: socketmode.EventTypeConnectionError})
	if got := disconnects(); got != 1 {
		t.Errorf("disconnects_total after a repeat disconnect = %v, want 1", got)
	}
}

func TestHandlerPanicsAreCounted(t *testing.T) {
	panics := delta(metrics.HandlerPanics)

	c := &Client{}
	c.SetEventHandler(func(context.Context, socketmode.Event) { panic("boom") })
	c.handle(context.Background(), socketmode.Event{Type: socketmode.EventTypeEventsAPI})

	if got := panics(); got != 1 {
		t.Errorf("handler_panics_total = %v, want 1", got)
	}
}
