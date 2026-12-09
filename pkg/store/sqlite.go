package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// migrations are applied in order. Append new entries; never edit or
// reorder existing ones. The version column in app_version records the
// highest migration applied.
type migration struct {
	version int
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		sql: `CREATE TABLE emojis (
            name       TEXT    PRIMARY KEY,
            known      INTEGER NOT NULL,
            updated_at INTEGER NOT NULL
        );`,
	},
}

const appVersionSchema = `
CREATE TABLE IF NOT EXISTS app_version (
    version    INTEGER PRIMARY KEY,
    applied_at INTEGER NOT NULL
);
`

type SQLiteStore struct {
	db *sql.DB
}

func NewSQLite(path string) (*SQLiteStore, error) {
	resolved, err := resolvePath(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return nil, fmt.Errorf("create parent dir for %q: %w", resolved, err)
	}

	// Opaque + url.Values keeps '?', '#' and '%' in the path from corrupting
	// the URI. synchronous(NORMAL) is safe under WAL; losing the last commit
	// on power loss only means one emoji is re-announced.
	q := url.Values{"_pragma": {"journal_mode(WAL)", "busy_timeout(5000)", "foreign_keys(on)", "synchronous(NORMAL)"}, "_txlock": {"immediate"}}
	dsn := (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: resolved}).EscapedPath(), RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite at %q: %w", resolved, err)
	}
	// SQLite serializes writers; cap connections to avoid lock contention
	// and the "database is locked" class of errors under concurrent use.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite at %q: %w", resolved, err)
	}
	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &SQLiteStore{db: db}, nil
}

func resolvePath(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand %q: %w", path, err)
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func migrate(db *sql.DB) error {
	if _, err := db.Exec(appVersionSchema); err != nil {
		return fmt.Errorf("create app_version: %w", err)
	}

	var current int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM app_version`).Scan(&current); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if latest := migrations[len(migrations)-1].version; current > latest {
		return fmt.Errorf("database schema v%d is newer than this binary (v%d)", current, latest)
	}

	for _, m := range migrations {
		if err := applyMigration(db, m); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration re-checks the version inside an immediate transaction so
// concurrent starters serialize instead of both applying the same migration.
func applyMigration(db *sql.DB, m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin migration %d: %w", m.version, err)
	}
	defer func() { _ = tx.Rollback() }()

	var current int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM app_version`).Scan(&current); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if m.version <= current {
		return nil
	}
	if _, err := tx.Exec(m.sql); err != nil {
		return fmt.Errorf("apply migration %d: %w", m.version, err)
	}
	if _, err := tx.Exec(`INSERT INTO app_version(version, applied_at) VALUES(?, ?)`, m.version, time.Now().Unix()); err != nil {
		return fmt.Errorf("record migration %d: %w", m.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %d: %w", m.version, err)
	}
	return nil
}

func (s *SQLiteStore) MarkSeen(ctx context.Context, name string) (bool, error) {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx, `
        INSERT INTO emojis(name, known, updated_at) VALUES(?, 1, ?)
        ON CONFLICT(name) DO UPDATE SET known=1, updated_at=excluded.updated_at
        WHERE emojis.known=0
    `, name, now)
	if err != nil {
		return false, fmt.Errorf("mark seen %q: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rows affected: %w", err)
	}
	return n > 0, nil
}

// reconcileBatch is the number of names per multi-row INSERT when
// staging a workspace listing. Keeps the bound-parameter count far
// below SQLite's default limit (32766) while still collapsing a
// several-thousand-emoji workspace into a handful of round trips.
const reconcileBatch = 500

// Reconcile makes the emojis table agree with names inside a single
// transaction: present names become known=1, and any stored name absent
// from names becomes known=0 so a later re-add notifies again.
//
// names is staged into a temp table rather than compared in Go so both
// halves are set-based SQL and the whole thing is one fsync under WAL.
// Rows whose updated_at is at or after listedAt are left alone: the
// listing predates them, so their absence from it proves nothing. See
// EmojiStore.Reconcile. An empty slice is a no-op.
func (s *SQLiteStore) Reconcile(ctx context.Context, names []string, listedAt time.Time) error {
	if len(names) == 0 {
		return nil
	}
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("reconcile: begin: %w", err)
	}
	// Rollback is a no-op after Commit; deferring it here catches any
	// early return future maintainers might add without a manual rollback.
	defer func() { _ = tx.Rollback() }()

	// The temp table is per-connection and MaxOpenConns is 1, so it
	// survives between syncs; clear it instead of recreating.
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS reconcile_names(name TEXT PRIMARY KEY)`); err != nil {
		return fmt.Errorf("reconcile: create staging table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM reconcile_names`); err != nil {
		return fmt.Errorf("reconcile: clear staging table: %w", err)
	}

	for start := 0; start < len(names); start += reconcileBatch {
		chunk := names[start:min(start+reconcileBatch, len(names))]
		var b strings.Builder
		b.WriteString(`INSERT OR IGNORE INTO reconcile_names(name) VALUES `)
		args := make([]any, 0, len(chunk))
		for i, name := range chunk {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("(?)")
			args = append(args, name)
		}
		if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
			return fmt.Errorf("reconcile: stage names: %w", err)
		}
	}

	// `WHERE true` disambiguates the SELECT's WHERE clause from the
	// upsert's; SQLite's parser requires it for INSERT ... SELECT ...
	// ON CONFLICT. See https://sqlite.org/lang_upsert.html#parsing_ambiguity
	if _, err := tx.ExecContext(ctx, `
        INSERT INTO emojis(name, known, updated_at)
        SELECT name, 1, ? FROM reconcile_names WHERE true
        ON CONFLICT(name) DO UPDATE SET known=1, updated_at=excluded.updated_at
        WHERE emojis.known=0
    `, now); err != nil {
		return fmt.Errorf("reconcile: mark present: %w", err)
	}

	// updated_at has one-second granularity, so compare strictly: a row
	// written in the same second as the listing might have been written
	// after it, and keeping a stale entry one extra cycle is far cheaper
	// than announcing an emoji twice.
	if _, err := tx.ExecContext(ctx, `
        UPDATE emojis SET known=0, updated_at=?
        WHERE known=1
          AND updated_at < ?
          AND name NOT IN (SELECT name FROM reconcile_names)
    `, now, listedAt.Unix()); err != nil {
		return fmt.Errorf("reconcile: prune absent: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("reconcile: commit: %w", err)
	}
	return nil
}

func (s *SQLiteStore) MarkUnknown(ctx context.Context, name string) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
        UPDATE emojis SET known=0, updated_at=? WHERE name=? AND known=1
    `, now, name)
	if err != nil {
		return fmt.Errorf("mark unknown %q: %w", name, err)
	}
	return nil
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}
