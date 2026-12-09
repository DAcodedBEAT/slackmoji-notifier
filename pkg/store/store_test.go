package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Every EmojiStore implementation must satisfy the same contract, so the
// behavioural tests run against all of them.
func eachStore(t *testing.T, fn func(t *testing.T, s EmojiStore)) {
	t.Helper()
	impls := map[string]func(t *testing.T) EmojiStore{
		"memory": func(t *testing.T) EmojiStore { return NewMemory() },
		"sqlite": func(t *testing.T) EmojiStore {
			s, err := NewSQLite(filepath.Join(t.TempDir(), "emoji.db"))
			if err != nil {
				t.Fatalf("NewSQLite: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		},
	}
	for name, newStore := range impls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, newStore(t))
		})
	}
}

// farFuture makes the listedAt guard inert, so a test that is not
// specifically about the guard sees the plain prune semantics.
var farFuture = time.Now().Add(24 * time.Hour)

func mustMarkSeen(t *testing.T, s EmojiStore, name string) bool {
	t.Helper()
	isNew, err := s.MarkSeen(context.Background(), name)
	if err != nil {
		t.Fatalf("MarkSeen(%q): %v", name, err)
	}
	return isNew
}

func TestMarkSeenIsNewOnlyOnce(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		if !mustMarkSeen(t, s, "party_parrot") {
			t.Error("first MarkSeen: got isNew=false, want true")
		}
		if mustMarkSeen(t, s, "party_parrot") {
			t.Error("second MarkSeen: got isNew=true, want false")
		}
	})
}

// A removed emoji that comes back is a genuinely new sighting and must
// notify again.
func TestMarkSeenAfterMarkUnknownIsNewAgain(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		mustMarkSeen(t, s, "shipit")
		if err := s.MarkUnknown(context.Background(), "shipit"); err != nil {
			t.Fatalf("MarkUnknown: %v", err)
		}
		if !mustMarkSeen(t, s, "shipit") {
			t.Error("MarkSeen after MarkUnknown: got isNew=false, want true")
		}
	})
}

// MarkUnknown is also the rollback path: after a failed notification the next
// sighting of the same emoji must be treated as new so it can retry.
func TestMarkUnknownAllowsRetry(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		mustMarkSeen(t, s, "tada")
		if err := s.MarkUnknown(context.Background(), "tada"); err != nil {
			t.Fatalf("MarkUnknown: %v", err)
		}
		if !mustMarkSeen(t, s, "tada") {
			t.Error("MarkSeen after rollback MarkUnknown: got isNew=false, want true")
		}
	})
}

func TestMarkUnknownOnUnseenNameIsNoError(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		if err := s.MarkUnknown(context.Background(), "never_existed"); err != nil {
			t.Errorf("MarkUnknown on unknown name: %v", err)
		}
		if err := s.MarkUnknown(context.Background(), "never_existed"); err != nil {
			t.Errorf("MarkUnknown (repeat) on unknown name: %v", err)
		}
	})
}

func TestReconcileAbsorbsWithoutReportingNew(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		if err := s.Reconcile(context.Background(), []string{"a", "b", "c"}, farFuture); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		for _, name := range []string{"a", "b", "c"} {
			if mustMarkSeen(t, s, name) {
				t.Errorf("MarkSeen(%q) after Reconcile: got isNew=true, want false", name)
			}
		}
	})
}

// Regression: Reconcile used to be additive only (AbsorbSeen), so an
// emoji deleted while the process was down stayed known forever and a
// re-add never notified.
func TestReconcilePrunesNamesAbsentFromWorkspace(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		mustMarkSeen(t, s, "stays")
		mustMarkSeen(t, s, "deleted_while_down")

		if err := s.Reconcile(context.Background(), []string{"stays"}, farFuture); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}

		if mustMarkSeen(t, s, "stays") {
			t.Error("MarkSeen(stays): got isNew=true, want false (still in workspace)")
		}
		if !mustMarkSeen(t, s, "deleted_while_down") {
			t.Error("MarkSeen(deleted_while_down): got isNew=false, want true (pruned by Reconcile)")
		}
	})
}

// An empty listing means "no information" — Slack failing partially, say
// — not "the workspace has no emojis". Wiping known state on it would
// re-announce the entire workspace.
func TestReconcileEmptyIsNoOp(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		mustMarkSeen(t, s, "keep_me")

		if err := s.Reconcile(context.Background(), nil, farFuture); err != nil {
			t.Fatalf("Reconcile(nil): %v", err)
		}
		if err := s.Reconcile(context.Background(), []string{}, farFuture); err != nil {
			t.Fatalf("Reconcile(empty): %v", err)
		}

		if mustMarkSeen(t, s, "keep_me") {
			t.Error("MarkSeen(keep_me) after empty Reconcile: got isNew=true, want false")
		}
	})
}

// Reconcile chunks its inserts (reconcileBatch); exercise a listing that
// spans several chunks plus a partial one.
func TestReconcileLargeWorkspaceSpansBatches(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		const total = reconcileBatch*2 + 37
		names := make([]string, 0, total)
		for i := range total {
			names = append(names, fmt.Sprintf("emoji_%d", i))
		}

		if err := s.Reconcile(context.Background(), names, farFuture); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		for _, i := range []int{0, reconcileBatch - 1, reconcileBatch, total - 1} {
			name := fmt.Sprintf("emoji_%d", i)
			if mustMarkSeen(t, s, name) {
				t.Errorf("MarkSeen(%q): got isNew=true, want false", name)
			}
		}
		if !mustMarkSeen(t, s, "emoji_not_in_listing") {
			t.Error("unlisted emoji should still be new")
		}
	})
}

func TestReconcileToleratesDuplicateNames(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		if err := s.Reconcile(context.Background(), []string{"dup", "dup", "other"}, farFuture); err != nil {
			t.Fatalf("Reconcile with duplicates: %v", err)
		}
		if mustMarkSeen(t, s, "dup") {
			t.Error("MarkSeen(dup): got isNew=true, want false")
		}
	})
}

// Reconcile is called on every reconnect; repeated calls must be stable.
func TestReconcileIsIdempotent(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		for range 3 {
			if err := s.Reconcile(context.Background(), []string{"x", "y"}, farFuture); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
		}
		if mustMarkSeen(t, s, "x") {
			t.Error("MarkSeen(x): got isNew=true, want false")
		}
	})
}

func TestMarkSeenConcurrentlyReportsNewExactlyOnce(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		const goroutines = 8
		results := make(chan bool, goroutines)
		start := make(chan struct{})
		for range goroutines {
			go func() {
				<-start
				isNew, err := s.MarkSeen(context.Background(), "racy")
				if err != nil {
					t.Errorf("MarkSeen: %v", err)
					results <- false
					return
				}
				results <- isNew
			}()
		}
		close(start)

		newCount := 0
		for range goroutines {
			if <-results {
				newCount++
			}
		}
		if newCount != 1 {
			t.Errorf("got isNew=true from %d goroutines, want exactly 1", newCount)
		}
	})
}

func TestSQLitePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "dir", "emoji.db")

	s1, err := NewSQLite(path)
	if err != nil {
		t.Fatalf("NewSQLite: %v", err)
	}
	if !mustMarkSeen(t, s1, "persisted") {
		t.Fatal("first MarkSeen: got isNew=false, want true")
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopening must find the existing schema (migrations already at
	// their latest version) and the existing row.
	s2, err := NewSQLite(path)
	if err != nil {
		t.Fatalf("reopen NewSQLite: %v", err)
	}
	defer func() { _ = s2.Close() }()

	if mustMarkSeen(t, s2, "persisted") {
		t.Error("MarkSeen after reopen: got isNew=true, want false")
	}
}

func TestSQLiteRejectsUnusablePath(t *testing.T) {
	// A regular file where a parent directory needs to be.
	blocker := filepath.Join(t.TempDir(), "file")
	s, err := NewSQLite(blocker)
	if err != nil {
		t.Fatalf("NewSQLite on fresh path: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := NewSQLite(filepath.Join(blocker, "child.db")); err == nil {
		t.Error("NewSQLite under a regular file: got nil error, want failure")
	}
}

func TestSQLiteContextCancellationSurfaces(t *testing.T) {
	s, err := NewSQLite(filepath.Join(t.TempDir(), "emoji.db"))
	if err != nil {
		t.Fatalf("NewSQLite: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.MarkSeen(ctx, "whatever"); err == nil {
		t.Error("MarkSeen with cancelled ctx: got nil error, want failure")
	}
	if err := s.Reconcile(ctx, []string{"a"}, farFuture); err == nil {
		t.Error("Reconcile with cancelled ctx: got nil error, want failure")
	}
}

// Regression for the prune race: Sync snapshots emoji.list at T0 and
// commits the prune at T1. An emoji added in that window is absent from
// the snapshot but has already been announced. Pruning it would make the
// next sighting look new and announce it a second time.
func TestReconcileDoesNotPruneEntriesNewerThanTheListing(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		// The listing was captured a minute ago and did not contain
		// "added_mid_sync"; the emoji was marked seen (and announced)
		// just now, after the snapshot.
		listedAt := time.Now().Add(-time.Minute)
		mustMarkSeen(t, s, "added_mid_sync")

		if err := s.Reconcile(context.Background(), []string{"unrelated"}, listedAt); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}

		if mustMarkSeen(t, s, "added_mid_sync") {
			t.Error("emoji added after the listing was pruned; it would be announced twice")
		}
	})
}

// The guard must not disable pruning outright: entries older than the
// listing are still stale and must go.
func TestReconcileStillPrunesEntriesOlderThanTheListing(t *testing.T) {
	eachStore(t, func(t *testing.T, s EmojiStore) {
		mustMarkSeen(t, s, "deleted_while_down")

		// The listing is newer than the stored entry, so its absence is
		// real evidence the emoji is gone.
		listedAt := time.Now().Add(time.Minute)
		if err := s.Reconcile(context.Background(), []string{"unrelated"}, listedAt); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}

		if !mustMarkSeen(t, s, "deleted_while_down") {
			t.Error("stale entry was not pruned; a re-add would never notify")
		}
	})
}

// A '?' or '#' in the path must not be parsed as DSN syntax.
func TestSQLiteHandlesSpecialCharsInPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "we?ird#na%me.db")
	s, err := NewSQLite(path)
	if err != nil {
		t.Fatalf("NewSQLite(%q): %v", path, err)
	}
	defer func() { _ = s.Close() }()
	if !mustMarkSeen(t, s, "a") {
		t.Error("first sighting should be new")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("db not created at requested path: %v", err)
	}
}

func TestSQLiteRejectsNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emoji.db")
	s, err := NewSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO app_version(version, applied_at) VALUES(9999, 0)`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err := NewSQLite(path); err == nil {
		_ = s.Close()
		t.Fatal("want error opening a database newer than the binary")
	}
}

// Several processes starting at once must all end up on the same schema
// without any of them failing on "table already exists".
func TestSQLiteConcurrentOpenMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emoji.db")
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			s, err := NewSQLite(path)
			if err != nil {
				errs <- err
				return
			}
			_ = s.Close()
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent open: %v", err)
	}
}
