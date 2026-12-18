package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// openTest returns a migrated store. With PUNK_TEST_PG_DSN set it also
// runs the whole suite against Postgres (used by CI's postgres job).
func openTest(t *testing.T) *DB {
	t.Helper()
	driver, dsn := "sqlite", filepath.Join(t.TempDir(), "test.db")
	if pg := os.Getenv("PUNK_TEST_PG_DSN"); pg != "" {
		driver, dsn = "postgres", pg
	}
	d, err := Open(driver, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if driver == "postgres" {
		// fresh schema per test run
		for {
			n, err := d.MigrateDown(context.Background())
			if err != nil {
				t.Fatalf("pg pre-clean: %v", err)
			}
			if n == 0 {
				break
			}
		}
	}
	if _, err := d.MigrateUp(context.Background()); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	return d
}

func TestMigrateUpDownStatus(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()

	st, err := d.MigrateStatus(ctx)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(st) == 0 {
		t.Fatal("no migrations found")
	}
	for _, m := range st {
		if !m.Applied {
			t.Errorf("migration %04d_%s not applied after up", m.Version, m.Name)
		}
	}

	// schema is usable
	if _, err := d.ExecContext(ctx, d.Rebind(
		`INSERT INTO namespaces (name, created_at) VALUES ($1, $2)`),
		"test", TimeToDB(time.Now())); err != nil {
		t.Fatalf("insert namespace: %v", err)
	}

	// down reverts one migration at a time until none remain
	downs := 0
	for {
		n, err := d.MigrateDown(ctx)
		if err != nil {
			t.Fatalf("down #%d: %v", downs+1, err)
		}
		if n == 0 {
			break
		}
		downs++
	}
	if downs != len(st) {
		t.Fatalf("downs = %d, want %d", downs, len(st))
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM namespaces`).Scan(new(int)); err == nil {
		t.Fatal("namespaces still exists after full down")
	}
	if n, err := d.MigrateUp(ctx); err != nil || n != len(st) {
		t.Fatalf("re-up: n=%d err=%v", n, err)
	}
}

func TestWithTxRollsBackOnError(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	boom := errors.New("boom")

	err := d.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, d.Rebind(
			`INSERT INTO namespaces (name, created_at) VALUES ($1, $2)`),
			"doomed", TimeToDB(time.Now())); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx err = %v, want boom", err)
	}

	var n int
	if err := d.QueryRowContext(ctx,
		d.Rebind(`SELECT count(*) FROM namespaces WHERE name = $1`), "doomed").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rollback failed: %d rows survived", n)
	}
}

func TestTimeRoundTrip(t *testing.T) {
	now := time.Now()
	s := TimeToDB(now)
	back, err := TimeFromDB(s)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(now.UTC().Truncate(time.Nanosecond)) {
		t.Fatalf("round trip: %v != %v", back, now.UTC())
	}
	// fixed width so lexicographic order == chronological order
	later := TimeToDB(now.Add(time.Millisecond))
	if s >= later {
		t.Fatalf("lexicographic ordering broken: %q !< %q", s, later)
	}
}

func TestBackupSQLite(t *testing.T) {
	d := openTest(t)
	if d.Driver != "sqlite" {
		t.Skip("sqlite-only")
	}
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, d.Rebind(
		`INSERT INTO namespaces (name, created_at) VALUES ($1, $2)`),
		"backup-me", TimeToDB(time.Now())); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "snap.db")
	if err := d.BackupSQLite(ctx, dst); err != nil {
		t.Fatal(err)
	}
	snap, err := Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	var n int
	if err := snap.QueryRowContext(ctx, snap.Rebind(
		`SELECT count(*) FROM namespaces WHERE name = $1`), "backup-me").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("snapshot rows = %d, want 1", n)
	}
	if err := d.BackupSQLite(ctx, dst); err == nil {
		t.Fatal("overwrite allowed")
	}
}

// TestSQLiteReaderPool: a file-backed SQLite database gets a separate
// query_only read pool that sees committed writes, refuses writes, and
// can run while the single read-write connection is held; in-memory
// SQLite (one database per connection) keeps reads on the main pool.
func TestSQLiteReaderPool(t *testing.T) {
	ctx := context.Background()
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "reader.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if db.Reader() == db.DB {
		t.Fatal("file-backed sqlite must get its own read pool")
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (v INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO t VALUES (7)`); err != nil {
		t.Fatal(err)
	}
	// Hold the only read-write connection in an open transaction: the
	// read pool must still answer, and see the committed row.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var v int
	if err := db.Reader().QueryRowContext(ctx, `SELECT v FROM t`).Scan(&v); err != nil || v != 7 {
		t.Fatalf("reader = %d %v, want 7", v, err)
	}
	if _, err := db.Reader().ExecContext(ctx, `INSERT INTO t VALUES (8)`); err == nil {
		t.Fatal("the read pool accepted a write")
	}

	mem, err := Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mem.Close() })
	if mem.Reader() != mem.DB {
		t.Fatal("in-memory sqlite must read on its main pool")
	}
}

func TestOpenSQLiteQuerySeparator(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "uri.db")
	db, err := Open("sqlite", "file:"+p+"?cache=shared")
	if err != nil {
		t.Fatalf("open uri dsn with query: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if db.Reader() == db.DB {
		t.Fatal("file URI sqlite must get its own read pool")
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (42)`); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := db.Reader().QueryRowContext(ctx, `SELECT v FROM t`).Scan(&v); err != nil || v != 42 {
		t.Fatalf("reader query = %d %v, want 42", v, err)
	}
}

func TestOpenSQLiteAutoVacuumFreshOnly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// Fresh DB path gets auto_vacuum = INCREMENTAL (2).
	freshPath := filepath.Join(dir, "fresh.db")
	fresh, err := Open("sqlite", freshPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	var mode int
	if err := fresh.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 2 {
		t.Fatalf("fresh DB auto_vacuum = %d, want 2 (INCREMENTAL)", mode)
	}
	_ = fresh.Close()

	// Zero-byte pre-created file also counts as fresh.
	zeroPath := filepath.Join(dir, "zero.db")
	if err := os.WriteFile(zeroPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	zeroDB, err := Open("sqlite", zeroPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zeroDB.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	if err := zeroDB.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 2 {
		t.Fatalf("zero-byte DB auto_vacuum = %d, want 2 (INCREMENTAL)", mode)
	}
	_ = zeroDB.Close()

	// Existing populated DB with auto_vacuum = NONE (0) must NOT be vacuumed or rewritten on Open.
	existingPath := filepath.Join(dir, "existing.db")
	raw, err := sql.Open("sqlite", existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `PRAGMA auto_vacuum = 0; CREATE TABLE keep (v INT); INSERT INTO keep VALUES (9);`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	reopened, err := Open("sqlite", existingPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if err := reopened.QueryRowContext(ctx, `PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 0 {
		t.Fatalf("existing DB auto_vacuum = %d, want 0 (must not run VACUUM on open)", mode)
	}
	var v int
	if err := reopened.QueryRowContext(ctx, `SELECT v FROM keep`).Scan(&v); err != nil || v != 9 {
		t.Fatalf("existing row = %d %v, want 9", v, err)
	}
}

func TestRebindSingleQuotedLiterals(t *testing.T) {
	sq := &DB{Driver: "sqlite"}
	cases := []struct {
		in, want string
	}{
		{
			in:   `SELECT $1, '$2', 'it''s $3', '''', 'a''$4''b', '' FROM t WHERE x = $2 AND y = $10`,
			want: `SELECT ?1, '$2', 'it''s $3', '''', 'a''$4''b', '' FROM t WHERE x = ?2 AND y = ?10`,
		},
		{
			in:   `SELECT $1, '$1'`,
			want: `SELECT ?1, '$1'`,
		},
		{
			in:   `SELECT '$not_a_num', $1`,
			want: `SELECT '$not_a_num', ?1`,
		},
	}
	for _, tc := range cases {
		if got := sq.Rebind(tc.in); got != tc.want {
			t.Errorf("Rebind(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	pg := &DB{Driver: "postgres"}
	const pgQuery = `SELECT $1, '$2' FROM t WHERE x = $2`
	if got := pg.Rebind(pgQuery); got != pgQuery {
		t.Errorf("postgres Rebind modified query: %q", got)
	}
}
