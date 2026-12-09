package notifier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	slackgo "github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"

	"github.com/particledecay/slackmoji-notifier/pkg/llm"
	"github.com/particledecay/slackmoji-notifier/pkg/metrics"
	"github.com/particledecay/slackmoji-notifier/pkg/slack"
	"github.com/particledecay/slackmoji-notifier/pkg/store"
)

const (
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
	// minSyncInterval throttles reconciliation. Slack recycles socket
	// mode connections routinely (it sends disconnect/refresh_requested),
	// and emoji.list is a tier-2 method (~20 req/min). Without a floor,
	// a reconnect storm burns the rate limit budget re-reading state the
	// store already has. Bootstrap calls Sync directly to bypass it.
	minSyncInterval = 5 * time.Minute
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

	// mu guards lastSyncAt.
	mu sync.Mutex
	// lastSyncAt is the time of the last *successful* reconciliation,
	// zero if none has succeeded yet. The minSyncInterval throttle
	// reads it, which also handles two cases that used to need their
	// own flag:
	//   - The first EventTypeConnected arrives immediately after the
	//     bootstrap Sync in cmd/listen, so the throttle skips it
	//     rather than reconciling twice on boot.
	//   - If that bootstrap Sync *failed*, lastSyncAt is still zero,
	//     so the first Connected does reconcile instead of leaving the
	//     store unreconciled until some later reconnect.
	lastSyncAt time.Time
	// now is the clock, swappable in tests via setClock. Guarded by mu
	// because the sync worker reads it from its own goroutine.
	now func() time.Time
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
		now:            time.Now,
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
		// Reconnects should reconcile, but the minSyncInterval throttle
		// in the worker decides whether this one actually needs to —
		// the boot-time Connected lands right after cmd/listen's
		// bootstrap Sync and is throttled out.
		n.requestSync()
		return
	}

	ctx, cancel := context.WithTimeout(ctx, eventTimeout)
	defer cancel()
	n.handleSocketModeEvent(ctx, event)
}

// PartitionKey is the slack.PartitionKeyFunc for emoji events. Events
// touching the same emoji must be handled in arrival order — Slack can
// emit an add and a remove for one name back to back, and handling
// those out of order would announce an emoji that no longer exists.
//
// Best effort by design: a single key cannot express every relationship.
// A rename touches two names but is keyed on the old one, and a bulk
// remove is keyed on its first name, so those are only ordered against
// events for that one name. Both are far rarer than the add/remove case
// this exists to serialize.
//
// An empty return means the event carries no ordering requirement.
func PartitionKey(event socketmode.Event) string {
	if event.Type != socketmode.EventTypeEventsAPI {
		return ""
	}
	eventsAPIEvent, ok := event.Data.(slackevents.EventsAPIEvent)
	if !ok {
		return ""
	}
	ev, ok := eventsAPIEvent.InnerEvent.Data.(*slackevents.EmojiChangedEvent)
	if !ok {
		return ""
	}
	switch {
	case ev.Name != "":
		return ev.Name
	case ev.OldName != "":
		return ev.OldName
	case len(ev.Names) > 0:
		return ev.Names[0]
	}
	return ""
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
			n.syncIfStale(n.shutdownCtx)
		}
	}
}

// clock returns the current time through the swappable clock.
func (n *Notifier) clock() time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.now()
}

// syncIfStale runs Sync unless a successful reconciliation happened
// within minSyncInterval. See minSyncInterval for why.
func (n *Notifier) syncIfStale(ctx context.Context) {
	n.mu.Lock()
	last, now := n.lastSyncAt, n.now()
	n.mu.Unlock()

	if !last.IsZero() {
		if age := now.Sub(last); age < minSyncInterval {
			metrics.Reconciles.WithLabelValues("throttled").Inc()
			log.Debug().Dur("since_last_sync", age).Msg("skipping reconciliation; last sync is recent")
			return
		}
	}
	n.Sync(ctx)
}

// Sync fetches the workspace's current emoji list and reconciles the
// store against it without notifying. Failures are logged and
// swallowed: the bot must still run even if emoji.list is unavailable.
// Callers that want the minSyncInterval throttle applied should go
// through requestSync instead.
func (n *Notifier) Sync(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()

	// Captured before the call so that anything written while the
	// listing is in flight is protected from the prune below.
	listedAt := n.clock()
	emojis, err := n.slackClient.ListEmojis(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		metrics.Reconciles.WithLabelValues("list_error").Inc()
		log.Warn().Err(err).Msg("emoji reconciliation failed; continuing")
		return
	}

	// An empty listing means "no information", not "workspace has no
	// emojis" — Slack has been known to return an empty map on partial
	// failures. Reconcile treats it as a no-op, but bail early so we
	// don't record a bogus successful sync time.
	if len(emojis) == 0 {
		metrics.Reconciles.WithLabelValues("empty").Inc()
		log.Warn().Msg("emoji.list returned no emojis; skipping reconciliation")
		return
	}

	names := make([]string, 0, len(emojis))
	for name := range emojis {
		names = append(names, name)
	}
	if err := n.store.Reconcile(ctx, names, listedAt); err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		metrics.StoreErrors.WithLabelValues("reconcile").Inc()
		metrics.Reconciles.WithLabelValues("error").Inc()
		log.Error().Err(err).Msg("failed to reconcile emojis into store during sync")
		return
	}

	done := n.clock()
	n.mu.Lock()
	n.lastSyncAt = done
	n.mu.Unlock()

	metrics.Reconciles.WithLabelValues("ok").Inc()
	metrics.ReconcileEmojis.Set(float64(len(names)))
	// Timed from listedAt, which was captured before emoji.list, so this
	// covers the API call and the store write together.
	metrics.ReconcileDuration.Observe(done.Sub(listedAt).Seconds())
	metrics.LastReconcile.Set(float64(done.Unix()))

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

	// There is deliberately no age-based filter here. An earlier version
	// dropped events whose Slack timestamp was over a minute old, to
	// suppress the redelivery storm caused by never acking. pkg/slack
	// acks properly now, and because handling happens on a worker rather
	// than inline, an age check measures queue latency as much as
	// staleness: draining a large emoji-pack upload pushed the tail of
	// the burst past the cutoff and silently discarded it.
	//
	// Genuine duplicates are still covered twice over: Slack marks
	// redeliveries with retry_attempt, and MarkSeen dedupes anything
	// that slips through.
	log.Debug().
		Str("event_id", payload.EventID).
		Str("emoji", ev.Name).
		Dur("age", time.Since(time.Unix(payload.EventTime, 0))).
		Msg("handling emoji event")

	if payload.RetryAttempt > 0 {
		log.Debug().Str("event_id", payload.EventID).Str("emoji", ev.Name).Int("retry", payload.RetryAttempt).Msg("ignoring retry")
		return
	}

	metrics.EmojiEvents.WithLabelValues(emojiSubtypeLabel(ev.Subtype)).Inc()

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

// emojiSubtypeLabel keeps the emoji_events_total label set closed.
// Slack can add a subtype at any time, and passing the raw payload value
// through would let a value we do nothing with create a new series.
func emojiSubtypeLabel(subtype string) string {
	switch subtype {
	case "add", "remove", "rename":
		return subtype
	}
	return "other"
}

func (n *Notifier) handleRemovedEmojis(ctx context.Context, names []string) {
	for _, name := range names {
		if err := n.store.MarkUnknown(ctx, name); err != nil {
			metrics.StoreErrors.WithLabelValues("mark_unknown").Inc()
			log.Error().Err(err).Str("emoji", name).Msg("failed to mark emoji removed")
			continue
		}
		log.Info().Str("emoji", name).Msg("emoji marked as removed")
	}
}

// handleRenamedEmoji forgets the old name and, if the new name hasn't
// been seen before, posts a rename-specific message. On send failure
// both the newName MarkSeen and the oldName MarkUnknown are rolled
// back so the store stays consistent and a Slack retry can be handled
// on the next event.
func (n *Notifier) handleRenamedEmoji(ctx context.Context, oldName, newName, value string) {
	if newName == "" || oldName == newName {
		log.Debug().Str("old_name", oldName).Str("new_name", newName).Msg("skipping degenerate rename")
		return
	}
	if oldName != "" {
		if err := n.store.MarkUnknown(ctx, oldName); err != nil {
			metrics.StoreErrors.WithLabelValues("mark_unknown").Inc()
			log.Error().Err(err).Str("emoji", oldName).Msg("failed to mark renamed emoji removed; aborting rename to avoid inconsistent state")
			return
		}
	}

	isNew, err := n.store.MarkSeen(ctx, newName)
	if err != nil {
		metrics.StoreErrors.WithLabelValues("mark_seen").Inc()
		log.Error().Err(err).Str("emoji", newName).Msg("failed to mark renamed emoji seen")
		// Half-applied state: restore oldName so re-adds still notify.
		n.restoreMarkSeen(ctx, oldName, "markseen-newname")
		return
	}
	if !isNew {
		metrics.Notifications.WithLabelValues("duplicate").Inc()
		log.Debug().Str("old_name", oldName).Str("new_name", newName).Msg("rename target already known; not notifying")
		return
	}

	// From here on the store is half-applied (old removed, new seen).
	// A panic below would strand both names in the sqlite store
	// forever. Roll back both sides on panic.
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("old_name", oldName).Str("new_name", newName).Msg("handleRenamedEmoji panicked; rolling back")
			n.rollbackMarkSeen(ctx, newName, "panic")
			n.restoreMarkSeen(ctx, oldName, "panic")
		}
	}()

	log.Info().Str("old_name", oldName).Str("new_name", newName).Msg("handling emoji rename")
	if n.logOnly {
		metrics.Notifications.WithLabelValues("log_only").Inc()
		return
	}

	msg := slack.MessageContent{
		Text:   fmt.Sprintf(":%s: was renamed to :%s:", oldName, newName),
		Blocks: renameBlocks(oldName, newName, value),
	}
	if err := n.slackClient.SendMessage(ctx, msg); err != nil {
		metrics.Notifications.WithLabelValues("failed").Inc()
		log.Error().Err(err).Msg("failed to send rename message to Slack")
		// Roll both sides back so the next event can retry cleanly.
		// Both compensating writes detach from ctx so shutdown/timeout
		// cancellation doesn't skip them.
		n.rollbackMarkSeen(ctx, newName, "slack")
		n.restoreMarkSeen(ctx, oldName, "slack")
		return
	}
	metrics.Notifications.WithLabelValues("sent").Inc()
}

// restoreMarkSeen re-marks name as known, used to undo a MarkUnknown
// when a subsequent step in a multi-write flow fails. Detaches from
// parent ctx so a cancelled request context doesn't skip the fixup.
func (n *Notifier) restoreMarkSeen(parent context.Context, name, reason string) {
	if name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), rollbackTimeout)
	defer cancel()
	if _, err := n.store.MarkSeen(ctx, name); err != nil {
		metrics.StoreErrors.WithLabelValues("mark_seen").Inc()
		log.Error().Err(err).Str("emoji", name).Str("reason", reason).Msg("failed to restore emoji as known; store may be inconsistent")
	}
}

func (n *Notifier) handleNewEmoji(ctx context.Context, name, value string) {
	isNew, err := n.store.MarkSeen(ctx, name)
	if err != nil {
		metrics.StoreErrors.WithLabelValues("mark_seen").Inc()
		log.Error().Err(err).Str("emoji", name).Msg("failed to mark emoji seen")
		return
	}
	if !isNew {
		metrics.Notifications.WithLabelValues("duplicate").Inc()
		log.Debug().Str("emoji", name).Msg("ignoring known emoji")
		return
	}

	// From here on the store thinks this emoji is known but we haven't
	// notified yet. Any panic below would leave a permanent "seen but
	// never announced" tombstone in the sqlite store (memory store
	// hides this on restart). Roll back on panic so the next event
	// for the same name can retry.
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("emoji", name).Msg("handleNewEmoji panicked; rolling back MarkSeen")
			n.rollbackMarkSeen(ctx, name, "panic")
		}
	}()

	log.Info().Str("emoji", name).Msg("handling new emoji")

	if n.logOnly {
		metrics.Notifications.WithLabelValues("log_only").Inc()
		log.Info().Str("emoji", name).Msg("logOnly: skipping LLM and Slack send")
		return
	}

	// Names reach the LLM prompt, so refuse anything Slack itself would not
	// allow rather than pass attacker-shaped text to the model.
	if !validEmojiName.MatchString(name) {
		log.Warn().Str("emoji", name).Msg("invalid emoji name; skipping notification")
		return
	}

	start := n.clock()
	sentence, err := n.llmClient.GenerateCompletion(ctx, "emoji name: "+name)
	// Observed for failures too: a provider that times out is exactly
	// the case where the latency distribution is worth having.
	metrics.LLMDuration.Observe(n.clock().Sub(start).Seconds())
	if err != nil {
		metrics.LLMRequests.WithLabelValues("error").Inc()
		metrics.Notifications.WithLabelValues("failed").Inc()
		log.Error().Err(err).Msg("failed to generate sentence")
		n.rollbackMarkSeen(ctx, name, "llm")
		return
	}
	metrics.LLMRequests.WithLabelValues("ok").Inc()

	messageContent := slack.MessageContent{
		Text:   fmt.Sprintf("New emoji added: :%s: %s", name, sanitizeForSlack(sentence)),
		Blocks: newEmojiBlocks(name, value, sentence),
	}

	if err := n.slackClient.SendMessage(ctx, messageContent); err != nil {
		metrics.Notifications.WithLabelValues("failed").Inc()
		log.Error().Err(err).Msg("failed to send message to Slack")
		n.rollbackMarkSeen(ctx, name, "slack")
		return
	}
	metrics.Notifications.WithLabelValues("sent").Inc()
	log.Debug().Str("emoji", name).Msg("message sent")
}

// newEmojiBlocks lays out a "new emoji" notification: a heading, the
// emoji rendered next to its shortcode so people can copy it, the
// LLM-generated line, and the image itself when there is one.
//
// Built with Block Kit rather than attachments, which Slack has
// deprecated and renders inconsistently.
func newEmojiBlocks(name, value, sentence string) []slack.Block {
	blocks := []slack.Block{
		slackgo.NewHeaderBlock(plainText("New emoji added")),
		slackgo.NewSectionBlock(mrkdwn(fmt.Sprintf(":%s: `:%s:`\n\n%s", name, name, sanitizeForSlack(sentence))), nil, nil),
	}
	return appendImageBlock(blocks, value, name)
}

// renameBlocks lays out a rename notification. Shortcodes are in
// backticks so the literal names are readable; the new emoji is also
// rendered inline. Rename events usually carry no image URL because the
// image did not change, in which case no image block is added.
func renameBlocks(oldName, newName, value string) []slack.Block {
	blocks := []slack.Block{
		slackgo.NewHeaderBlock(plainText("Emoji renamed")),
		slackgo.NewSectionBlock(mrkdwn(fmt.Sprintf("`:%s:` is now :%s: `:%s:`", oldName, newName, newName)), nil, nil),
	}
	return appendImageBlock(blocks, value, newName)
}

// appendImageBlock adds the emoji image, or returns blocks unchanged when
// there is nothing renderable.
//
// Slack sets value to "alias:target" when the emoji aliases an existing
// one rather than being an uploaded image. That is not a URL, so
// decorating it with a size parameter produced a broken image; Slack
// rejects an image block whose URL it cannot fetch, which would fail the
// whole message rather than just the picture. The text still names the
// emoji, and Slack renders that inline.
func appendImageBlock(blocks []slack.Block, value, name string) []slack.Block {
	if value == "" || strings.HasPrefix(value, "alias:") {
		return blocks
	}
	return append(blocks, slackgo.NewImageBlock(appendSize(value), name+" emoji", "", nil))
}

func plainText(s string) *slackgo.TextBlockObject {
	return slackgo.NewTextBlockObject(slackgo.PlainTextType, s, true, false)
}

func mrkdwn(s string) *slackgo.TextBlockObject {
	return slackgo.NewTextBlockObject(slackgo.MarkdownType, s, false, false)
}

func appendSize(url string) string {
	if strings.Contains(url, "?") {
		return url + "&size=512"
	}
	return url + "?size=512"
}

// validEmojiName is Slack's own emoji-name charset and length limit.
var validEmojiName = regexp.MustCompile(`^[a-z0-9_+'-]{1,100}$`)

// slackControl inserts a zero-width space inside every Slack control-token
// opener (<!channel|x>, <!subteam^ID>, <@U…>, <#C…>) so it renders as
// literal text instead of a ping or link. It matches the opener rather
// than a fixed list of literals.
var slackControl = strings.NewReplacer(
	"<!", "<!\u200b",
	"<@", "<\u200b@",
	"<#", "<\u200b#",
)

// sanitizeForSlack neutralizes Slack broadcast and mention triggers in
// LLM-generated content so an unlucky (or malicious) emoji name can't
// coax the model into pinging channels or users.
func sanitizeForSlack(s string) string {
	return slackControl.Replace(s)
}

// rollbackMarkSeen reverses a MarkSeen when downstream notification
// fails. Uses a fresh context so it survives cancellation of the
// request ctx (e.g. on shutdown), otherwise the emoji would remain in
// known=1 state with no notification ever sent.
func (n *Notifier) rollbackMarkSeen(parent context.Context, name, reason string) {
	// Counted here and not in restoreMarkSeen, so that one failed
	// notification is one rollback: the rename path calls both helpers
	// for a single failure.
	metrics.Rollbacks.WithLabelValues(reason).Inc()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), rollbackTimeout)
	defer cancel()
	if err := n.store.MarkUnknown(ctx, name); err != nil {
		metrics.StoreErrors.WithLabelValues("mark_unknown").Inc()
		log.Error().Err(err).Str("emoji", name).Str("reason", reason).Msg("rollback failed; emoji stuck as seen")
	}
}

// setClock swaps the clock under the lock. Test-only; production code
// uses the time.Now installed by New.
func setClock(n *Notifier, fn func() time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.now = fn
}
