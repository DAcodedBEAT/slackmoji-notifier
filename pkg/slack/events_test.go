package slack

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slack-go/slack/socketmode"
)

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
			opts:    []ClientOption{WithAPIToken("xoxb-x", "xapp-x"), WithChannel("#general"), WithWorkers(-1)},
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

	c, err = NewClient(WithAPIToken("xoxb-x", "xapp-x"), WithChannel("#general"), WithWorkers(2))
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

func TestWithEventHandlerOption(t *testing.T) {
	var got atomic.Bool
	c, err := NewClient(
		WithAPIToken("xoxb-x", "xapp-x"),
		WithChannel("#general"),
		WithEventHandler(func(context.Context, socketmode.Event) { got.Store(true) }),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.handle(context.Background(), socketmode.Event{})
	if !got.Load() {
		t.Error("handler supplied via WithEventHandler was not invoked")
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

// Keyless events carry no ordering requirement, so they should rotate
// rather than pile onto partition 0.
func TestPartitionForRotatesKeylessEvents(t *testing.T) {
	const partitions = 4
	c := &Client{workers: partitions}
	c.SetPartitionKey(keyed(""))

	seen := map[int]bool{}
	for range partitions * 2 {
		seen[c.partitionFor(socketmode.Event{}, partitions)] = true
	}
	if len(seen) != partitions {
		t.Errorf("keyless events used %d of %d partitions, want all", len(seen), partitions)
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

func TestWithPartitionKeyOption(t *testing.T) {
	c, err := NewClient(
		WithAPIToken("xoxb-x", "xapp-x"),
		WithChannel("#general"),
		WithPartitionKey(keyed("k")),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.partitionKey() == nil {
		t.Error("WithPartitionKey did not install the function")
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
