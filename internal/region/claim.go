package region

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
)

// ErrClaimed is returned when a live, unexpired claim already holds a key.
type ErrClaimed struct {
	Key    string
	Holder string
}

func (e *ErrClaimed) Error() string {
	return fmt.Sprintf("work_claims: %q already claimed by %s", e.Key, e.Holder)
}

// Claim is one work lease.
type Claim struct {
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
	Holder    string `json:"holder"`
	ClaimedAt string `json:"claimed_at"`
	ExpiresAt string `json:"expires_at"`
}

// withClaimLock serializes the whole lease lifecycle, including the first
// claim when there is no row to lock. Hash collisions only make unrelated
// keys wait; ownership is always checked against the full namespace and key.
func (s *Store) withClaimLock(ctx context.Context, ns, key string, fn func(*sql.Tx) error) error {
	return s.db.WithTx(ctx, func(tx *sql.Tx) error {
		if s.db.Driver == "postgres" {
			if _, err := tx.ExecContext(ctx,
				`SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, ns, key); err != nil {
				return err
			}
		} else {
			// Acquire SQLite's writer lock before taking a read snapshot.
			// A read-to-write upgrade can fail immediately across processes.
			if _, err := tx.ExecContext(ctx, `UPDATE work_claims SET released_at = NULL WHERE 0`); err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

// ClaimWork claims a new or expired lease, or renews the current holder's.
// Renewals retain the prior interval as a closed history row.
func (s *Store) ClaimWork(ctx context.Context, ns, key, holder string, ttl time.Duration) (*Claim, error) {
	if ns == "" || key == "" || holder == "" {
		return nil, fmt.Errorf("claim: namespace, key, holder required")
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("claim: positive TTL required")
	}
	c := &Claim{Namespace: ns, Key: key, Holder: holder}
	err := s.withClaimLock(ctx, ns, key, func(tx *sql.Tx) error {
		now := s.now().UTC()
		c.ClaimedAt, c.ExpiresAt = store.TimeToDB(now), store.TimeToDB(now.Add(ttl))
		var existingHolder, expiresAt string
		err := tx.QueryRowContext(ctx, s.db.Rebind(`
			SELECT holder, expires_at FROM work_claims
			WHERE namespace = $1 AND key = $2 AND released_at IS NULL`), ns, key).Scan(&existingHolder, &expiresAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			exp, err := store.TimeFromDB(expiresAt)
			if err != nil {
				return err
			}
			if exp.After(now) && existingHolder != holder {
				return &ErrClaimed{Key: key, Holder: existingHolder}
			}
			if _, err := tx.ExecContext(ctx, s.db.Rebind(`
				UPDATE work_claims SET released_at = $1
				WHERE namespace = $2 AND key = $3 AND released_at IS NULL`),
				c.ClaimedAt, ns, key); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, s.db.Rebind(`
			INSERT INTO work_claims (namespace, key, holder, claimed_at, expires_at)
			VALUES ($1,$2,$3,$4,$5)`),
			ns, key, holder, c.ClaimedAt, c.ExpiresAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// ReleaseWork closes a holder's live claim.
func (s *Store) ReleaseWork(ctx context.Context, ns, key, holder string) error {
	return s.withClaimLock(ctx, ns, key, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.db.Rebind(`
			UPDATE work_claims SET released_at = $1
			WHERE namespace = $2 AND key = $3 AND holder = $4 AND released_at IS NULL`),
			store.TimeToDB(s.now()), ns, key, holder)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("release: no live claim on %q by %s", key, holder)
		}
		return nil
	})
}

// ListClaims returns the live (unexpired, unreleased) claims in a region.
func (s *Store) ListClaims(ctx context.Context, ns string) ([]Claim, error) {
	rows, err := s.db.QueryContext(ctx, s.db.Rebind(`
		SELECT namespace, key, holder, claimed_at, expires_at FROM work_claims
		WHERE namespace = $1 AND released_at IS NULL AND expires_at > $2
		ORDER BY key`), ns, store.TimeToDB(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Claim{}
	for rows.Next() {
		var c Claim
		if err := rows.Scan(&c.Namespace, &c.Key, &c.Holder, &c.ClaimedAt, &c.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const claimSweepBatch = 1000

// SweepClaims deletes released claims older than maxAge in bounded
// batches. Active or unreleased claims (released_at IS NULL) are never
// deleted.
func (s *Store) SweepClaims(ctx context.Context, maxAge time.Duration) (int64, error) {
	return s.sweepClaims(ctx, maxAge, claimSweepBatch)
}

func (s *Store) sweepClaims(ctx context.Context, maxAge time.Duration, batch int) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	if batch <= 0 {
		batch = claimSweepBatch
	}
	cutoff := store.TimeToDB(s.now().Add(-maxAge))
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res, err := s.db.ExecContext(ctx, s.db.Rebind(`
			DELETE FROM work_claims
			WHERE id IN (
				SELECT id FROM work_claims
				WHERE released_at IS NOT NULL AND released_at < $1
				LIMIT $2
			)`), cutoff, batch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(batch) {
			break
		}
	}
	return total, nil
}
