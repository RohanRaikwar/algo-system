package archiver

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// manifest records every file confirmed in remote storage. Local rows are
// deleted only for days that have a manifest entry, so a lost upload can
// never lose data.
type manifest struct{ db *sql.DB }

func openManifest(path string) (*manifest, error) {
	db, err := sql.Open("sqlite3", path+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS archived (
			source      TEXT    NOT NULL,
			day         TEXT    NOT NULL,
			remote_path TEXT    NOT NULL,
			rows        INTEGER NOT NULL,
			bytes       INTEGER NOT NULL,
			sha256      TEXT    NOT NULL,
			uploaded_at INTEGER NOT NULL,
			PRIMARY KEY (source, day)
		)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("manifest schema: %w", err)
	}
	// remote_pruned: archived days whose MEGA file was deleted by remote
	// retention. Their archived row stays, so the day is never uploaded
	// again.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS remote_pruned (
			source    TEXT    NOT NULL,
			day       TEXT    NOT NULL,
			pruned_at INTEGER NOT NULL,
			PRIMARY KEY (source, day)
		)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("manifest schema: %w", err)
	}
	// Journals used to be uploaded as whole-database snapshots, recorded
	// with rows = 0 (a day export with no rows is never recorded). Drop
	// those entries so each journal day is exported again on its own.
	if _, err := db.Exec(`DELETE FROM archived WHERE rows = 0`); err != nil {
		db.Close()
		return nil, fmt.Errorf("manifest migrate: %w", err)
	}
	return &manifest{db: db}, nil
}

func (m *manifest) has(ctx context.Context, source, day string) (bool, error) {
	var n int
	err := m.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM archived WHERE source = ? AND day = ?`, source, day).Scan(&n)
	return n > 0, err
}

type manifestEntry struct {
	Source, Day, RemotePath, SHA256 string
	Rows, Bytes                     int64
}

func (m *manifest) record(ctx context.Context, e manifestEntry) error {
	_, err := m.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO archived (source, day, remote_path, rows, bytes, sha256, uploaded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.Source, e.Day, e.RemotePath, e.Rows, e.Bytes, e.SHA256, time.Now().Unix())
	return err
}

func (m *manifest) Close() error { return m.db.Close() }

// remoteBefore lists source's archived days before day (YYYY-MM-DD) whose
// MEGA file was not deleted yet, with their remote paths.
func (m *manifest) remoteBefore(ctx context.Context, source, day string) (map[string]string, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT a.day, a.remote_path FROM archived a
		LEFT JOIN remote_pruned p ON p.source = a.source AND p.day = a.day
		WHERE a.source = ? AND a.day < ? AND p.day IS NULL`, source, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var d, path string
		if err := rows.Scan(&d, &path); err != nil {
			return nil, err
		}
		out[d] = path
	}
	return out, rows.Err()
}

func (m *manifest) markRemotePruned(ctx context.Context, source, day string) error {
	_, err := m.db.ExecContext(ctx, `INSERT OR REPLACE INTO remote_pruned (source, day, pruned_at) VALUES (?, ?, ?)`,
		source, day, time.Now().Unix())
	return err
}
