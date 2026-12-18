// Package store owns database access: opening, migrations, transactions,
// and timestamp encoding. Repos in other packages receive *store.DB.
//
// One source of truth: this database. No parallel write paths.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // postgres driver
	_ "modernc.org/sqlite"             // sqlite driver, no CGO
)

// DB wraps sql.DB with the driver name so dialect-specific SQL (FTS) can
// branch in exactly one place per query.
type DB struct {
	*sql.DB
	Driver string // "sqlite" | "postgres"

	// read is the separate read-only pool behind Reader, or nil when the
	// main pool serves reads too (Postgres, in-memory SQLite).
	read *sql.DB
}

// Reader returns the pool for long read-only scans (the console's
// cross-namespace read models). On a file-backed SQLite database the
// main pool is a single connection, so a multi-second scan there would
// queue every other request - hooks, MCP calls, messaging - behind it;
// Reader is instead a separate query_only pool that WAL lets run beside
// the writer. Everywhere else it is the main pool. Only statements that
// read go through it.
func (d *DB) Reader() *sql.DB {
	if d.read != nil {
		return d.read
	}
	return d.DB
}

// Close closes the read pool, if any, and the main pool.
func (d *DB) Close() error {
	if d.read != nil {
		_ = d.read.Close()
	}
	return d.DB.Close()
}

// readPoolSize bounds the SQLite read pool: enough for the overview scan
// and a concurrent namespace index, small enough to cap memory.
const readPoolSize = 2

// Open connects and pings. SQLite gets WAL + foreign keys + busy timeout;
// these are correctness settings, not tuning.
func Open(driver, dsn string) (*DB, error) {
	var d *sql.DB
	var err error
	switch driver {
	case "sqlite":
		pragmas := []string{"_pragma=journal_mode(WAL)", "_pragma=foreign_keys(ON)", "_pragma=busy_timeout(5000)"}
		if !strings.Contains(dsn, "auto_vacuum") && isFreshSQLiteFile(dsn) {
			// auto_vacuum must be set before the first schema page exists; never
			// rewrite or VACUUM an existing multi-GB database on open.
			pragmas = append([]string{"_pragma=auto_vacuum(INCREMENTAL)"}, pragmas...)
		}
		d, err = sql.Open("sqlite", appendSQLitePragmas(dsn, pragmas...))
		if err == nil {
			// modernc/sqlite serializes writes; a single connection avoids
			// SQLITE_BUSY between concurrent write txs in-process.
			d.SetMaxOpenConns(1)
		}
	case "postgres":
		// Simple protocol allows multi-statement migration scripts; pgx
		// still binds $N args safely client-side in this mode.
		if !strings.Contains(dsn, "default_query_exec_mode") {
			sep := " "
			if strings.Contains(dsn, "://") {
				sep = "?"
				if strings.Contains(dsn, "?") {
					sep = "&"
				}
			}
			dsn += sep + "default_query_exec_mode=simple_protocol"
		}
		d, err = sql.Open("pgx", dsn)
	default:
		return nil, fmt.Errorf("unknown db driver %q", driver)
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", driver, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.PingContext(ctx); err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("ping %s: %w", driver, err)
	}
	out := &DB{DB: d, Driver: driver}
	if driver == "sqlite" && !strings.Contains(dsn, ":memory:") && !strings.Contains(dsn, "mode=memory") {
		// The main connection has already switched the file to WAL, which
		// is what lets these readers run beside it. A read pool that
		// fails to open costs only the separation: Reader falls back.
		r, err := sql.Open("sqlite", appendSQLitePragmas(dsn, "_pragma=query_only(1)", "_pragma=busy_timeout(5000)"))
		if err == nil {
			r.SetMaxOpenConns(readPoolSize)
			pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
			err = r.PingContext(pctx)
			pcancel()
			if err != nil {
				_ = r.Close()
			} else {
				out.read = r
			}
		}
	}
	return out, nil
}

// WithTx runs fn in a transaction: rollback on error, commit otherwise.
// Any write that touches 2+ tables goes through here. No exceptions.
func (d *DB) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil {
			return fmt.Errorf("%w (rollback also failed: %v)", err, rbErr)
		}
		return err
	}
	return tx.Commit()
}

// Rebind rewrites $N placeholders to SQLite's ?N positional form. All SQL
// in the codebase is written with $N; call Rebind at the query site.
// Placeholders inside single-quoted string literals (including '' escapes)
// are left untouched.
func (d *DB) Rebind(query string) string {
	if d.Driver != "sqlite" {
		return query
	}
	var b strings.Builder
	b.Grow(len(query))
	inQuote := false
	for i := 0; i < len(query); i++ {
		c := query[i]
		if c == '\'' {
			b.WriteByte(c)
			if inQuote && i+1 < len(query) && query[i+1] == '\'' {
				b.WriteByte(query[i+1])
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if !inQuote && c == '$' && i+1 < len(query) && query[i+1] >= '0' && query[i+1] <= '9' {
			b.WriteByte('?')
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func appendSQLitePragmas(dsn string, pragmas ...string) string {
	if len(pragmas) == 0 {
		return dsn
	}
	sep := "?"
	switch {
	case strings.HasSuffix(dsn, "?") || strings.HasSuffix(dsn, "&"):
		sep = ""
	case strings.Contains(dsn, "?"):
		sep = "&"
	}
	return dsn + sep + strings.Join(pragmas, "&")
}

func isFreshSQLiteFile(dsn string) bool {
	if strings.Contains(dsn, ":memory:") || strings.Contains(dsn, "mode=memory") {
		return false
	}
	path, _, _ := strings.Cut(dsn, "?")
	if strings.HasPrefix(path, "file:") {
		u, err := url.Parse(path)
		if err != nil {
			return false
		}
		if u.Path != "" {
			path = u.Path
		} else if u.Opaque != "" {
			path = u.Opaque
		}
	}
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0)
}

// dbTimeFormat is fixed-width RFC3339 with nanoseconds so stored strings
// sort lexicographically identically on both engines.
const dbTimeFormat = "2006-01-02T15:04:05.000000000Z"

// TimeToDB encodes a timestamp for storage. Always UTC.
func TimeToDB(t time.Time) string { return t.UTC().Format(dbTimeFormat) }

// TimeFromDB decodes a stored timestamp.
func TimeFromDB(s string) (time.Time, error) {
	t, err := time.Parse(dbTimeFormat, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("bad db timestamp %q: %w", s, err)
	}
	return t, nil
}
