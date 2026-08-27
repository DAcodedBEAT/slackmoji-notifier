// Package store persists emoji state so the notifier can dedupe sightings
// across restarts. The EmojiStore interface is the boundary that lets us
// swap the local SQLite backend for a coordinated (e.g. raft-replicated)
// implementation when running multiple replicas, without touching the
// notifier.
package store

import (
	"context"
	"time"
)

type EmojiStore interface {
	// MarkSeen records name as known. Returns true if this is a new sighting
	// (either never-seen or previously removed), false if already known.
	// Implementations must make the check-and-set atomic so concurrent
	// callers see at most one "true" per transition.
	MarkSeen(ctx context.Context, name string) (bool, error)

	// Reconcile makes the store agree with names as the authoritative
	// current set, in a single unit of work, without reporting which
	// entries changed. Every name becomes known; every stored name
	// absent from names becomes not-known, so an emoji deleted while
	// the process was down will notify again if it is re-added.
	//
	// Intended for bootstrap and reconnect reconciliation, where we
	// want to swallow the current workspace state without ever
	// notifying. Callers that need per-name new-sighting semantics
	// should use MarkSeen.
	//
	// listedAt is when the caller captured names. Entries updated at or
	// after that instant are never pruned, because they describe a
	// change the listing could not have seen: an emoji added between
	// the snapshot and this call has already been announced, and
	// pruning it would make the next sighting look new and announce it
	// twice.
	//
	// An empty names slice is treated as "no information available"
	// and must be a no-op: implementations must never interpret it as
	// "the workspace has no emojis" and wipe known state.
	Reconcile(ctx context.Context, names []string, listedAt time.Time) error

	// MarkUnknown records name as no-longer-known, so the next MarkSeen
	// reports it as a new sighting. Serves both cases that need it: the
	// emoji was deleted from the workspace, and a notification failed
	// and the caller wants the next sighting to retry.
	MarkUnknown(ctx context.Context, name string) error

	Close() error
}
