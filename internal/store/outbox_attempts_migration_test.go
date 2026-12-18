package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func exerciseOutboxAttemptsMigration(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := d.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := d.MigrateStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range st {
		if m.Version == 31 {
			found = m.Name == "outbox_attempts" && m.Applied
		}
	}
	if !found {
		t.Fatalf("missing migration 0031: %+v", st)
	}
	for {
		st, err := d.MigrateStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tip := 0
		for _, m := range st {
			if m.Applied {
				tip = m.Version
			}
		}
		if tip == 31 {
			break
		}
		if _, err := d.MigrateDown(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, d.Rebind(`
		INSERT INTO memory_outbox (kind, key, payload, created_at, attempts, last_error, next_attempt_at)
		VALUES ('memory', 'ns:/k', '{}', '2026-09-01T00:00:00.000000000Z', 3, 'boom', '2026-09-01T00:00:04.000000000Z')`)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MigrateDown(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM memory_outbox`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("down destroyed outbox rows: %d %v", n, err)
	}
	if err := d.QueryRowContext(ctx, `SELECT attempts FROM memory_outbox LIMIT 1`).Scan(new(int)); err == nil {
		t.Fatal("attempts column survived down")
	}
	if _, err := d.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var lastErr string
	var nextAt *string
	if err := d.QueryRowContext(ctx, `SELECT attempts, last_error, next_attempt_at FROM memory_outbox LIMIT 1`).Scan(&attempts, &lastErr, &nextAt); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 || lastErr != "" || nextAt != nil {
		t.Fatalf("re-up defaults = (%d, %q, %v), want (0, '', nil)", attempts, lastErr, nextAt)
	}
}

func TestOutboxAttemptsMigrationSQLite(t *testing.T) {
	d, err := Open("sqlite", filepath.Join(t.TempDir(), "outbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	exerciseOutboxAttemptsMigration(t, d)
}

func TestOutboxAttemptsMigrationPostgres(t *testing.T) {
	dsn := os.Getenv("PUNK_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("PUNK_TEST_PG_DSN not set")
	}
	d, err := Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for {
		n, err := d.MigrateDown(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	exerciseOutboxAttemptsMigration(t, d)
}

// An early build used 29 for outbox retries. Simulate an upgrade from
// that build, including queued work that must survive the renumbering.
func TestUpgradeOutboxPreview(t *testing.T) {
	d := openTest(t)
	ctx := t.Context()
	migs, err := loadMigrations(d.Driver)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.Version >= 29 {
			if _, err := d.MigrateDown(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, m := range migs {
		if m.Name == "outbox_attempts" {
			if _, err := d.ExecContext(ctx, m.UpSQL); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at)
		VALUES (29,'outbox_attempts','2026-12-19T00:00:00.000000000Z');
		INSERT INTO memory_outbox(kind,key,payload,created_at,attempts)
		VALUES ('memory','ns:/k','{}','2026-12-19T00:00:00.000000000Z',3)`); err != nil {
		t.Fatal(err)
	}
	status, err := d.MigrateStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range status {
		if m.Version == 29 && m.Applied || m.Version == 31 && !m.Applied {
			t.Fatalf("wrong preview status %+v", m)
		}
	}
	if n, err := d.MigrateUp(ctx); err != nil || n != 2 {
		t.Fatalf("upgrade applied %d: %v", n, err)
	}
	if n, err := d.MigrateUp(ctx); err != nil || n != 0 {
		t.Fatalf("second upgrade applied %d: %v", n, err)
	}
	var attempts int
	if err := d.QueryRowContext(ctx, `SELECT attempts FROM memory_outbox WHERE key='ns:/k'`).Scan(&attempts); err != nil || attempts != 3 {
		t.Fatalf("attempts after upgrade %d: %v", attempts, err)
	}
	var name string
	if err := d.QueryRowContext(ctx, `SELECT name FROM schema_migrations WHERE version=29`).Scan(&name); err != nil || name != "unique_work_claims" {
		t.Fatalf("migration 29 = %q: %v", name, err)
	}
}
