package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// series maps every sample currently in the default registry to its
// value, keyed by name plus label values in exposition order.
func series(t *testing.T) map[string]float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	out := map[string]float64{}
	for _, mf := range families {
		for _, m := range mf.GetMetric() {
			key := mf.GetName()
			for _, l := range m.GetLabel() {
				key += "|" + l.GetValue()
			}
			switch {
			case m.Counter != nil:
				out[key] = m.GetCounter().GetValue()
			case m.Gauge != nil:
				out[key] = m.GetGauge().GetValue()
			}
		}
	}
	return out
}

// The documented alerts read these families directly. A family with no
// samples makes rate() evaluate against no data rather than a flat zero,
// so an alert on it never fires and never says why.
func TestAlertableFamiliesExistAtZero(t *testing.T) {
	got := series(t)
	for _, want := range []string{
		"slackmoji_rollbacks_total|llm",
		"slackmoji_rollbacks_total|slack",
		"slackmoji_rollbacks_total|panic",
		"slackmoji_store_errors_total|mark_seen",
		"slackmoji_store_errors_total|mark_unknown",
		"slackmoji_store_errors_total|reconcile",
		"slackmoji_notifications_total|sent",
		"slackmoji_notifications_total|failed",
		"slackmoji_notifications_total|duplicate",
		"slackmoji_notifications_total|log_only",
		"slackmoji_llm_requests_total|ok",
		"slackmoji_llm_requests_total|error",
		"slackmoji_slack_messages_total|sent",
		"slackmoji_slack_messages_total|failed",
		"slackmoji_emoji_events_total|add",
		"slackmoji_emoji_events_total|remove",
		"slackmoji_emoji_events_total|rename",
		"slackmoji_emoji_events_total|other",
		"slackmoji_reconciles_total|ok",
		"slackmoji_reconciles_total|error",
		"slackmoji_reconciles_total|empty",
		"slackmoji_reconciles_total|list_error",
		"slackmoji_reconciles_total|throttled",
		"slackmoji_last_successful_reconcile_timestamp_seconds",
	} {
		v, ok := got[want]
		if !ok {
			t.Errorf("missing %q from the default registry", want)
			continue
		}
		if v != 0 {
			t.Errorf("%q = %v at startup, want 0", want, v)
		}
	}
}

// Build metadata rides on labels, so the sample itself is always 1.
func TestBuildInfoIsOne(t *testing.T) {
	for key, v := range series(t) {
		if strings.HasPrefix(key, "slackmoji_build_info|") {
			if v != 1 {
				t.Errorf("%q = %v, want 1", key, v)
			}
			return
		}
	}
	t.Error("slackmoji_build_info is not registered")
}

// The queue series are per-partition, so they can only be created once
// the worker pool size is known.
func TestSeedPartitionsCreatesQueueSeries(t *testing.T) {
	SeedPartitions(3)

	got := series(t)
	for _, p := range []string{"0", "1", "2"} {
		for _, name := range []string{"slackmoji_event_queue_depth", "slackmoji_event_queue_full_total"} {
			if _, ok := got[name+"|"+p]; !ok {
				t.Errorf("missing %s for partition %s", name, p)
			}
		}
	}
}
