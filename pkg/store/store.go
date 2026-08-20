// Package store persists emoji state so the notifier can dedupe sightings
// across restarts. The EmojiStore interface is the boundary that lets us
// swap the local SQLite backend for a coordinated (e.g. raft-replicated)
// implementation when running multiple replicas, without touching the
// notifier.
package store

import "context"

type EmojiStore interface {
	// MarkSeen records name as known. Returns true if this is a new sighting
	// (either never-seen or previously removed), false if already known.
	// Implementations must make the check-and-set atomic so concurrent
	// callers see at most one "true" per transition.
	MarkSeen(ctx context.Context, name string) (bool, error)

	// AbsorbSeen marks every name as known in a single unit of work
	// without reporting which were new. Intended for bootstrap and
	// reconnect reconciliation where we want to swallow the current
	// workspace state without ever notifying. Callers that need
	// per-name new-sighting semantics should use MarkSeen.
	AbsorbSeen(ctx context.Context, names []string) error

	// MarkRemoved records name as no-longer-known.
	MarkRemoved(ctx context.Context, name string) error

	// Unmark reverts a prior MarkSeen, e.g. when downstream notification
	// failed and the caller wants the next sighting to retry.
	Unmark(ctx context.Context, name string) error

	Close() error
}
