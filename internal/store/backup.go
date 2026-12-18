package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// BackupSQLite writes and verifies a consistent VACUUM INTO snapshot.
// Postgres deployments use pg_dump.
func (d *DB) BackupSQLite(ctx context.Context, dst string) error {
	if d.Driver != "sqlite" {
		return fmt.Errorf("backup: driver %s not supported here; use pg_dump", d.Driver)
	}
	// Bind an absolute path. SQLite would otherwise treat a relative
	// filename beginning with "file:" as a URI and write elsewhere.
	dst, err := filepath.Abs(dst)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	// VACUUM INTO accepts an empty file. Reserve it exclusively to avoid
	// overwriting another backup and keep permissions private from creation.
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if err = out.Close(); err == nil {
		_, err = d.ExecContext(ctx, "VACUUM INTO ?", dst)
	}
	if err == nil {
		err = VerifySQLiteBackup(ctx, dst)
	}
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("backup: %w", err)
	}
	return nil
}

// VerifySQLiteBackup checks a standalone snapshot without creating a
// database or journal files. Live databases may have uncheckpointed WAL
// state and are not valid inputs for this immutable snapshot check.
func VerifySQLiteBackup(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	name := filepath.ToSlash(abs)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name // Windows drive letter
	}
	u := url.URL{Scheme: "file", Path: name, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	var status string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&status); err != nil {
		return fmt.Errorf("SQLite integrity check: %w", err)
	}
	if status != "ok" {
		return fmt.Errorf("SQLite integrity check failed: %s", status)
	}
	// Empty SQLite files also pass integrity_check. Require the core
	// migration and readable core tables without modifying the schema.
	var version int
	if err := db.QueryRowContext(ctx, `SELECT version FROM schema_migrations WHERE version = 1`).Scan(&version); err != nil {
		return fmt.Errorf("missing Punk Records core migration: %w", err)
	}
	if _, err := db.ExecContext(ctx, `
		SELECT m.id, m.key, m.body, n.name FROM memories m
		JOIN namespaces n ON n.id = m.namespace_id LIMIT 0`); err != nil {
		return fmt.Errorf("unreadable memory schema: %w", err)
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("SQLite foreign key check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("SQLite foreign key check failed")
	}
	return rows.Err()
}
