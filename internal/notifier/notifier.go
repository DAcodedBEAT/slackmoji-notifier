package notifier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"

	"github.com/particledecay/slackmoji-notifier/pkg/llm"
	"github.com/particledecay/slackmoji-notifier/pkg/slack"
	"github.com/particledecay/slackmoji-notifier/pkg/store"
)

const (
	// eventThreshold discards events whose Slack-reported timestamp is
	// this far in the past; the socket layer re-sends emoji_changed
	// callbacks aggressively.
	eventThreshold = 1 * time.Minute
	// eventTimeout bounds a single LLM+Slack round trip so a stalled
	// provider can't wedge the event dispatcher.
	eventTimeout = 30 * time.Second
	// rollbackTimeout bounds compensating writes to the store so
	// cancellation of the request ctx doesn't skip them.
	rollbackTimeout = 5 * time.Second
	// syncTimeout bounds a bootstrap/reconnect reconciliation. A workspace
	// with thousands of emojis and slow storage may need more than the
	// per-event budget, so sync gets its own detached ctx.
	syncTimeout = 2 * time.Minute
)

// slackSender is the narrow surface the notifier needs from the slack
// client. Defined here (at the consumer) rather than in pkg/slack.
type slackSender interface {
	SendMessage(ctx context.Context, content slack.MessageContent) error
	ListEmojis(ctx context.Context) (map[string]string, error)
}

// Notifier translates Slack emoji_changed events into channel messages,
// backed by an EmojiStore for dedup across restarts and replicas.
type Notifier struct {
	slackClient slackSender
	llmClient   llm.LLMClient
	store       store.EmojiStore
	logOnly     bool

	// syncTrigger delivers reconcile requests to the sole sync worker
	// goroutine. Buffered at 1 so overlapping requests coalesce: a
	// non-blocking send is dropped when a request is already queued.
	syncTrigger chan struct{}
	// syncWG tracks the single sync worker goroutine so Shutdown can
	// wait for it before the store is closed.
	syncWG sync.WaitGroup
	// shutdownCtx is cancelled by Shutdown so the worker (and any
	// in-flight Sync) can abort promptly instead of waiting for the
	// 2-minute per-sync timeout.
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc

	// firstConnectedSeen skips reconciliation on the very first
	// EventTypeConnected because cmd/listen runs Sync synchronously
	// before ListenForEvents. Subsequent Connected events are treated
	// as reconnects and do trigger a sync.
	firstConnectedSeen atomic.Bool
}

// New constructs a Notifier and starts its single background sync
// worker. Callers must invoke Shutdown before closing the store so the
// worker exits first.
func New(llmClient llm.LLMClient, slackClient slackSender, emojiStore store.EmojiStore, logOnly bool) *Notifier {
	sctx, scancel := context.WithCancel(context.Background())
	n := &Notifier{
		slackClient:    slackClient,
		llmClient:      llmClient,
		store:          emojiStore,
		logOnly:        logOnly,
		syncTrigger:    make(chan struct{}, 1),
		shutdownCtx:    sctx,
		shutdownCancel: scancel,
	}
	n.syncWG.Add(1)
	go n.syncWorker()
	return n
}

// Shutdown signals the sync worker to stop and waits for it to exit,
// bounded by ctx. Returns ctx.Err() if the ctx expires before the
// worker finishes; nil otherwise.
func (n *Notifier) Shutdown(ctx context.Context) error {
	n.shutdownCancel()
	done := make(chan struct{})
	go func() {
		n.syncWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// HandleEvent is the EventHandler passed to the slack client. It
// bounds each event with its own timeout so a stalled downstream
// doesn't block the dispatcher.
func (n *Notifier) HandleEvent(ctx context.Context, event socketmode.Event) {
	log.Debug().Str("type", string(event.Type)).Msg("notifier received event")

	if event.Type == socketmode.EventTypeConnected {
		// Skip the first Connected: cmd/listen runs bootstrap Sync
		// synchronously before ListenForEvents, so the first Connected
		// arriving here is the completion of that expected boot flow,
		// not a reconnect. Subsequent Connected events are reconnects.
		if !n.firstConnectedSeen.Swap(true) {
			return
		}
		n.requestSync()
		return
	}

	ctx, cancel := context.WithTimeout(ctx, eventTimeout)
	defer cancel()
	n.handleSocketModeEvent(ctx, event)
}

// requestSync enqueues a reconcile. Rapid reconnects coalesce to a
// single queued run because the trigger channel is buffered at 1 and
// the send is non-blocking. Safe to call from any goroutine.
func (n *Notifier) requestSync() {
	select {
	case n.syncTrigger <- struct{}{}:
	default:
		// A request is already queued.
	}
}

// syncWorker is the single background goroutine that services sync
// requests. Started by New, exits when shutdownCtx is cancelled.
func (n *Notifier) syncWorker() {
	defer n.syncWG.Done()
	for {
		select {
		case <-n.shutdownCtx.Done():
			return
		case <-n.syncTrigger:
			n.Sync(n.shutdownCtx)
		}
	}
}

// Sync fetches the workspace's current emoji list and absorbs it into
// the store without notifying. Failures are logged and swallowed: the
// bot must still run even if emoji.list is unavailable.
func (n *Notifier) Sync(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()

	emojis, err := n.slackClient.ListEmojis(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		log.Warn().Err(err).Msg("emoji reconciliation failed; continuing")
		return
	}

	names := make([]string, 0, len(emojis))
	for name := range emojis {
		names = append(names, name)
	}
	if err := n.store.AbsorbSeen(ctx, names); err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		log.Error().Err(err).Msg("failed to absorb emojis into store during sync")
		return
	}
	log.Info().Int("total", len(names)).Msg("emoji reconciliation complete")
}

type socketModePayload struct {
	EventID      string `json:"event_id"`
	EventTime    int64  `json:"event_time"`
	RetryAttempt int    `json:"retry_attempt"`
}

func (n *Notifier) handleSocketModeEvent(ctx context.Context, event socketmode.Event) {
	if event.Type != socketmode.EventTypeEventsAPI {
		return
	}

	var payload socketModePayload
	if err := json.Unmarshal(event.Request.Payload, &payload); err != nil {
		log.Error().Err(err).Msg("failed to unmarshal payload")
		return
	}

	eventsAPIEvent, ok := event.Data.(slackevents.EventsAPIEvent)
	if !ok || eventsAPIEvent.Type != slackevents.CallbackEvent {
		return
	}

	ev, ok := eventsAPIEvent.InnerEvent.Data.(*slackevents.EmojiChangedEvent)
	if !ok {
		log.Debug().Str("type", eventsAPIEvent.InnerEvent.Type).Msg("unhandled inner event")
		return
	}

	// Slack replays emoji_changed events aggressively; drop anything
	// older than the threshold or explicitly marked as a retry.
	if age := time.Since(time.Unix(payload.EventTime, 0)); age > eventThreshold {
		log.Debug().Str("event_id", payload.EventID).Str("emoji", ev.Name).Dur("age", age).Msg("ignoring old event")
		return
	}
	if payload.RetryAttempt > 0 {
		log.Debug().Str("event_id", payload.EventID).Str("emoji", ev.Name).Int("retry", payload.RetryAttempt).Msg("ignoring retry")
		return
	}

	// Handled emoji_changed subtypes:
	//   - "add":    a new custom emoji was added; notify.
	//   - "remove": one or more emojis were removed (populated in ev.Names);
	//               forget them so a future re-add triggers a notification.
	//   - "rename": forget the old name and, if the new name has not been
	//               seen before, post a rename-specific message.
	// Anything else is logged at debug level rather than silently dropped.
	switch ev.Subtype {
	case "add":
		n.handleNewEmoji(ctx, ev.Name, ev.Value)
	case "remove":
		n.handleRemovedEmojis(ctx, ev.Names)
	case "rename":
		n.handleRenamedEmoji(ctx, ev.OldName, ev.NewName, ev.Value)
	default:
		log.Debug().Str("subtype", ev.Subtype).Str("event_id", payload.EventID).Msg("unhandled emoji_changed subtype")
	}
}

func (n *Notifier) handleRemovedEmojis(ctx context.Context, names []string) {
	for _, name := range names {
		if err := n.store.MarkRemoved(ctx, name); err != nil {
			log.Error().Err(err).Str("emoji", name).Msg("failed to mark emoji removed")
			continue
		}
		log.Info().Str("emoji", name).Msg("emoji marked as removed")
	}
}

// handleRenamedEmoji forgets the old name and, if the new name hasn't
// been seen before, posts a rename-specific message. On send failure
// both the newName MarkSeen and the oldName MarkRemoved are rolled
// back so the store stays consistent and a Slack retry can be handled
// on the next event.
func (n *Notifier) handleRenamedEmoji(ctx context.Context, oldName, newName, value string) {
	if newName == "" || oldName == newName {
		log.Debug().Str("old_name", oldName).Str("new_name", newName).Msg("skipping degenerate rename")
		return
	}
	if oldName != "" {
		if err := n.store.MarkRemoved(ctx, oldName); err != nil {
			log.Error().Err(err).Str("emoji", oldName).Msg("failed to mark renamed emoji removed; aborting rename to avoid inconsistent state")
			return
		}
	}

	isNew, err := n.store.MarkSeen(ctx, newName)
	if err != nil {
		log.Error().Err(err).Str("emoji", newName).Msg("failed to mark renamed emoji seen")
		// Half-applied state: restore oldName so re-adds still notify.
		n.restoreMarkSeen(ctx, oldName, "markseen-newname")
		return
	}
	if !isNew {
		log.Debug().Str("old_name", oldName).Str("new_name", newName).Msg("rename target already known; not notifying")
		return
	}

	// From here on the store is half-applied (old removed, new seen).
	// A panic below would strand both names in the sqlite store
	// forever. Roll back both sides on panic.
	notified := false
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("old_name", oldName).Str("new_name", newName).Msg("handleRenamedEmoji panicked; rolling back")
			n.rollbackMarkSeen(ctx, newName, "panic")
			n.restoreMarkSeen(ctx, oldName, "panic")
			return
		}
		_ = notified
	}()

	log.Info().Str("old_name", oldName).Str("new_name", newName).Msg("handling emoji rename")
	if n.logOnly {
		notified = true
		return
	}

	// Emoji shortcodes are wrapped in backticks so Slack renders the
	// literal name as monospaced text; showing the old/new names is
	// the whole point of a rename notification. Rename events don't
	// carry the image URL (it hasn't changed), so skip the attachment
	// entirely rather than build a broken URL.
	msg := slack.MessageContent{
		Text: fmt.Sprintf("*EMOJI RENAMED!*\n`:%s:` was renamed to `:%s:`", oldName, newName),
	}
	if value != "" {
		msg.Attachments = []slack.Attachment{{
			ImageURL: appendSize(value),
			Text:     newName,
		}}
	}
	if err := n.slackClient.SendMessage(ctx, msg); err != nil {
		log.Error().Err(err).Msg("failed to send rename message to Slack")
		// Roll both sides back so the next event can retry cleanly.
		// Both compensating writes detach from ctx so shutdown/timeout
		// cancellation doesn't skip them.
		n.rollbackMarkSeen(ctx, newName, "slack")
		n.restoreMarkSeen(ctx, oldName, "slack")
		return
	}
	notified = true
}

// restoreMarkSeen re-marks name as known, used to undo a MarkRemoved
// when a subsequent step in a multi-write flow fails. Detaches from
// parent ctx so a cancelled request context doesn't skip the fixup.
func (n *Notifier) restoreMarkSeen(parent context.Context, name, reason string) {
	if name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), rollbackTimeout)
	defer cancel()
	if _, err := n.store.MarkSeen(ctx, name); err != nil {
		log.Error().Err(err).Str("emoji", name).Str("reason", reason).Msg("failed to restore emoji as known; store may be inconsistent")
	}
}

func (n *Notifier) handleNewEmoji(ctx context.Context, name, value string) {
	isNew, err := n.store.MarkSeen(ctx, name)
	if err != nil {
		log.Error().Err(err).Str("emoji", name).Msg("failed to mark emoji seen")
		return
	}
	if !isNew {
		log.Debug().Str("emoji", name).Msg("ignoring known emoji")
		return
	}

	// From here on the store thinks this emoji is known but we haven't
	// notified yet. Any panic below would leave a permanent "seen but
	// never announced" tombstone in the sqlite store (memory store
	// hides this on restart). Roll back on panic so the next event
	// for the same name can retry.
	notified := false
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("emoji", name).Msg("handleNewEmoji panicked; rolling back MarkSeen")
			n.rollbackMarkSeen(ctx, name, "panic")
			return
		}
		if !notified {
			// Reserved for future error paths that forget to rollback.
			// Today every early return before send already rolls back
			// or is a benign no-op (logOnly, isNew=false).
			return
		}
	}()

	log.Info().Str("emoji", name).Msg("handling new emoji")

	if n.logOnly {
		log.Info().Str("emoji", name).Msg("logOnly: skipping LLM and Slack send")
		notified = true // no send attempted; not a rollback candidate
		return
	}

	sentence, err := n.llmClient.GenerateCompletion(ctx, "emoji name: "+name, false)
	if err != nil {
		log.Error().Err(err).Msg("failed to generate sentence")
		n.rollbackMarkSeen(ctx, name, "llm")
		return
	}

	messageContent := slack.MessageContent{
		Text: fmt.Sprintf("*NEW EMOJI ADDED!*\n*Example Usage:*\n%s", sanitizeForSlack(sentence)),
		Attachments: []slack.Attachment{{
			ImageURL: appendSize(value),
			Text:     name,
		}},
	}

	if err := n.slackClient.SendMessage(ctx, messageContent); err != nil {
		log.Error().Err(err).Msg("failed to send message to Slack")
		n.rollbackMarkSeen(ctx, name, "slack")
		return
	}
	notified = true
	log.Debug().Str("emoji", name).Msg("message sent")
}

func appendSize(url string) string {
	if strings.Contains(url, "?") {
		return url + "&size=512"
	}
	return url + "?size=512"
}

// sanitizeForSlack neutralizes Slack broadcast triggers in
// LLM-generated content so an unlucky (or malicious) emoji name can't
// coax the model into producing a message that @-mentions channels or
// users. Slack renders <!channel>, <!here>, <!everyone>, and
// <@USERID> as pings; break the leading punctuation so they render
// as literal text. Keep the transformation minimal so intentional
// user @-tokens still read normally.
func sanitizeForSlack(s string) string {
	// zws is a zero-width space; inserting it inside Slack's control
	// tokens breaks parsing so <!channel> renders as literal text
	// instead of a broadcast ping.
	const zws = "\u200b"
	replacer := strings.NewReplacer(
		"<!channel>", "<!"+zws+"channel>",
		"<!here>", "<!"+zws+"here>",
		"<!everyone>", "<!"+zws+"everyone>",
		"<@", "<"+zws+"@",
	)
	return replacer.Replace(s)
}

// rollbackMarkSeen reverses a MarkSeen when downstream notification
// fails. Uses a fresh context so it survives cancellation of the
// request ctx (e.g. on shutdown), otherwise the emoji would remain in
// known=1 state with no notification ever sent.
func (n *Notifier) rollbackMarkSeen(parent context.Context, name, reason string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), rollbackTimeout)
	defer cancel()
	if err := n.store.Unmark(ctx, name); err != nil {
		log.Error().Err(err).Str("emoji", name).Str("reason", reason).Msg("rollback failed; emoji stuck as seen")
	}
}
