// Package metrics declares every metric this binary exports and serves
// them over HTTP. It is the single place metric names, labels and
// buckets are defined; the rest of the codebase only records values.
//
// Metrics register into prometheus.DefaultRegisterer, so the standard
// go_* and process_* collectors come along for free and /metrics needs
// no registry plumbing.
//
// Deliberately absent: any metric labelled by emoji name. Emoji names are
// user-supplied and unbounded, and a label per name would grow the series
// count without limit. Everything here is labelled by a closed set.
package metrics

import (
	"net/http"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/particledecay/slackmoji-notifier/pkg/build"
)

// Bucket sets, in seconds. Both are chosen around the timeouts they
// measure against, so "approaching the timeout" is visible as traffic
// moving into the top buckets rather than as a sudden failure count.
var (
	// llmBuckets spans the 30s eventTimeout budget.
	llmBuckets = []float64{0.25, 0.5, 1, 2, 5, 10, 20, 30}
	// reconcileBuckets spans the 2m syncTimeout budget.
	reconcileBuckets = []float64{0.05, 0.25, 1, 5, 15, 30, 60, 120}
)

// Socket-level metrics: what Slack sent us and whether we kept up.
var (
	SocketEventsReceived = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_socket_events_received_total",
		Help: "Socket mode events received, by socketmode event type.",
	}, []string{"type"})

	SocketAckFailures = promauto.NewCounter(prometheus.CounterOpts{
		Name: "slackmoji_socket_ack_failures_total",
		Help: "Envelope acknowledgements that failed. Each one means Slack will redeliver the event.",
	})

	SocketConnected = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "slackmoji_socket_connected",
		Help: "Whether the socket mode connection is currently up (1) or down (0).",
	})

	SocketDisconnects = promauto.NewCounter(prometheus.CounterOpts{
		Name: "slackmoji_socket_disconnects_total",
		Help: "Transitions from connected to disconnected. A rising rate means the socket is flapping.",
	})
)

// Event pipeline metrics: the worker queues between the receive loop and
// the handlers.
var (
	EventQueueDepth = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "slackmoji_event_queue_depth",
		Help: "Events queued for handling but not yet handled, by worker partition.",
	}, []string{"partition"})

	EventQueueFull = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_event_queue_full_total",
		Help: "Enqueues that found the partition queue full. While blocked the receive loop stops acking, so Slack begins redelivering.",
	}, []string{"partition"})

	EventsDropped = promauto.NewCounter(prometheus.CounterOpts{
		Name: "slackmoji_events_dropped_total",
		Help: "Events acked but discarded without handling because shutdown began first.",
	})

	HandlerPanics = promauto.NewCounter(prometheus.CounterOpts{
		Name: "slackmoji_handler_panics_total",
		Help: "Panics recovered inside an event handler. Each one is a dropped event.",
	})
)

// Slack send metrics.
var SlackMessages = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "slackmoji_slack_messages_total",
	Help: "Messages posted to Slack, by outcome.",
}, []string{"result"})

// Notifier metrics: emoji events in, notifications out.
var (
	EmojiEvents = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_emoji_events_total",
		Help: "emoji_changed events handled, by subtype. Unrecognised subtypes are counted as \"other\" to keep cardinality closed.",
	}, []string{"subtype"})

	Notifications = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_notifications_total",
		Help: "Notification outcomes. \"sent\" reached Slack; \"duplicate\" was already known; \"log_only\" was suppressed by config; \"failed\" errored and was rolled back.",
	}, []string{"result"})

	LLMRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_llm_requests_total",
		Help: "LLM completion requests, by outcome.",
	}, []string{"result"})

	LLMDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "slackmoji_llm_duration_seconds",
		Help:    "Latency of LLM completion requests, successes and failures alike.",
		Buckets: llmBuckets,
	})

	StoreErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_store_errors_total",
		Help: "Emoji store operations that returned an error, by operation.",
	}, []string{"op"})

	Rollbacks = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_rollbacks_total",
		Help: "Compensating store writes after a failed notification, by trigger. A non-zero rate means notifications are being missed.",
	}, []string{"reason"})
)

// Reconciliation metrics.
var (
	Reconciles = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "slackmoji_reconciles_total",
		Help: "Reconciliation attempts, by outcome. \"throttled\" was skipped by minSyncInterval; \"empty\" got an empty emoji.list and made no changes.",
	}, []string{"result"})

	ReconcileEmojis = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "slackmoji_reconcile_emojis",
		Help: "Number of custom emojis in the most recent successful workspace listing.",
	})

	ReconcileDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "slackmoji_reconcile_duration_seconds",
		Help:    "Latency of a full reconciliation: emoji.list plus the store write.",
		Buckets: reconcileBuckets,
	})

	LastReconcile = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "slackmoji_last_successful_reconcile_timestamp_seconds",
		Help: "Unix time of the last successful reconciliation, 0 if none has succeeded. Alert on staleness rather than on the failure counter alone.",
	})
)

// BuildInfo carries build metadata as labels; the value is always 1.
var BuildInfo = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "slackmoji_build_info",
	Help: "Build metadata as labels; the value is always 1.",
}, []string{"version", "commit"})

// SeedPartitions creates the per-partition queue series at zero. The
// partition count is a runtime decision (it depends on the worker pool
// size), so unlike the fixed label sets in init it cannot be seeded until
// the pool starts.
func SeedPartitions(partitions int) {
	for i := range partitions {
		label := strconv.Itoa(i)
		EventQueueDepth.WithLabelValues(label)
		EventQueueFull.WithLabelValues(label)
	}
}

// Handler serves the default registry, which carries these metrics plus
// client_golang's go_* and process_* collectors.
func Handler() http.Handler { return promhttp.Handler() }

func init() {
	BuildInfo.WithLabelValues(build.VersionOrUnknown(), build.CommitOrUnknown()).Set(1)

	// Pre-create the fixed label sets so every series exists at zero
	// from the first scrape. Without this, a rate() over an outcome that
	// has not happened yet returns no data instead of zero, and
	// dashboards show gaps where they should show a flat line.
	for _, r := range []string{"sent", "failed", "duplicate", "log_only"} {
		Notifications.WithLabelValues(r)
	}
	for _, r := range []string{"ok", "error"} {
		LLMRequests.WithLabelValues(r)
	}
	for _, r := range []string{"sent", "failed"} {
		SlackMessages.WithLabelValues(r)
	}
	for _, s := range []string{"add", "remove", "rename", "other"} {
		EmojiEvents.WithLabelValues(s)
	}
	for _, r := range []string{"ok", "error", "empty", "list_error", "throttled"} {
		Reconciles.WithLabelValues(r)
	}
	// Rollbacks especially: the documented alert is
	// rate(slackmoji_rollbacks_total[15m]) > 0, which needs the series to
	// exist at zero or it evaluates against no data instead of a flat
	// line. Reasons come from notifier.rollbackMarkSeen.
	for _, r := range []string{"llm", "slack", "panic"} {
		Rollbacks.WithLabelValues(r)
	}
	for _, op := range []string{"mark_seen", "mark_unknown", "reconcile"} {
		StoreErrors.WithLabelValues(op)
	}
}
