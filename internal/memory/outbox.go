package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hypervisor-io/punk-records/internal/bus"
	"github.com/hypervisor-io/punk-records/internal/store"
)

// outboxTx enqueues a change event in the SAME transaction as the fact
// write: at-least-once delivery without LISTEN/NOTIFY's commit-serializing
// lock (GAPS2 C1). The tailer drains it.
func (s *Store) outboxTx(ctx context.Context, tx *sql.Tx, kind, key string, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.db.Rebind(`
		INSERT INTO memory_outbox (kind, key, payload, created_at)
		VALUES ($1, $2, $3, $4)`),
		kind, key, string(raw), store.TimeToDB(s.now()))
	if err != nil {
		return fmt.Errorf("outbox enqueue: %w", err)
	}
	return nil
}

// OutboxEvent is one drained row.
type OutboxEvent struct {
	ID      int64
	Kind    string
	Key     string
	Payload map[string]string
}

const (
	outboxMaxAttempts = 5
	outboxBackoffBase = time.Second
	outboxBackoffCap  = 5 * time.Minute
	outboxSweepBatch  = 1000
)

func outboxBackoff(attempts int) time.Duration {
	if attempts <= 1 {
		return outboxBackoffBase
	}
	d := outboxBackoffBase << (attempts - 1)
	if d <= 0 || d > outboxBackoffCap {
		return outboxBackoffCap
	}
	return d
}

func sanitizeOutboxError(err error) string {
	s := strings.ReplaceAll(err.Error(), "\x00", "")
	if len(s) > 512 {
		s = s[:512]
	}
	return s
}

// DrainOutbox delivers ready undelivered rows oldest-first through deliver,
// marking each delivered on success. Rows in backoff (next_attempt_at in the
// future) or exhausted (attempts >= 5) are skipped. Failures record attempts,
// last_error, and exponential backoff without blocking subsequent events in
// the batch. Returns the number delivered.
// Memory events have their durable pipeline work persisted BEFORE the
// delivery is acknowledged (P01): the bus deliver publishes to is
// in-memory only, so without that row a crash after the delivered_at
// mark but before any consumer claimed the work would leave restart
// recovery with nothing to find. The persisted row, not the ephemeral
// publish, is the delivery boundary.
func (s *Store) DrainOutbox(ctx context.Context, limit int, deliver func(OutboxEvent) error) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	now := store.TimeToDB(s.now())
	rows, err := s.db.QueryContext(ctx, s.db.Rebind(`
		SELECT id, kind, key, payload, attempts FROM memory_outbox
		WHERE delivered_at IS NULL
		  AND attempts < $1
		  AND (next_attempt_at IS NULL OR next_attempt_at <= $2)
		ORDER BY id LIMIT $3`), outboxMaxAttempts, now, limit)
	if err != nil {
		return 0, err
	}
	type outboxRow struct {
		event    OutboxEvent
		attempts int
	}
	var events []outboxRow
	for rows.Next() {
		var r outboxRow
		var payload string
		if err := rows.Scan(&r.event.ID, &r.event.Kind, &r.event.Key, &payload, &r.attempts); err != nil {
			rows.Close()
			return 0, err
		}
		_ = json.Unmarshal([]byte(payload), &r.event.Payload)
		events = append(events, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	var firstErr error
	for _, r := range events {
		err := s.persistStageWork(ctx, r.event)
		if err == nil {
			err = deliver(r.event)
		}
		if err != nil {
			if ctx.Err() != nil {
				return n, ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			attempts := r.attempts + 1
			nextAt := store.TimeToDB(s.now().Add(outboxBackoff(attempts)))
			if _, uerr := s.db.ExecContext(ctx, s.db.Rebind(`
				UPDATE memory_outbox
				SET attempts = $1, last_error = $2, next_attempt_at = $3
				WHERE id = $4`),
				attempts, sanitizeOutboxError(err), nextAt, r.event.ID); uerr != nil {
				return n, uerr
			}
			continue
		}
		if _, err := s.db.ExecContext(ctx, s.db.Rebind(`
			UPDATE memory_outbox SET delivered_at = $1, last_error = '', next_attempt_at = NULL WHERE id = $2`),
			store.TimeToDB(s.now()), r.event.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, firstErr
}

// SweepOutbox deletes delivered outbox rows older than maxAge in bounded
// batches. Undelivered rows (delivered_at IS NULL) are never deleted.
func (s *Store) SweepOutbox(ctx context.Context, maxAge time.Duration) (int64, error) {
	return s.sweepOutbox(ctx, maxAge, outboxSweepBatch)
}

func (s *Store) sweepOutbox(ctx context.Context, maxAge time.Duration, batch int) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	if batch <= 0 {
		batch = outboxSweepBatch
	}
	cutoff := store.TimeToDB(s.now().Add(-maxAge))
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res, err := s.db.ExecContext(ctx, s.db.Rebind(`
			DELETE FROM memory_outbox
			WHERE id IN (
				SELECT id FROM memory_outbox
				WHERE delivered_at IS NOT NULL AND delivered_at < $1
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

// persistStageWork records the durable stage intent for one drained
// event before its delivery is acknowledged: pending pipeline runs
// tied to the live source revision and current stage versions for a
// memory write, or retirement of pending work for a tombstoned key.
// Non-memory events (defense, task) carry no pipeline stages. An error
// stops the batch before the deliver and the delivered_at mark, so the
// event is redelivered next tick rather than acknowledged without its
// durable work.
func (s *Store) persistStageWork(ctx context.Context, e OutboxEvent) error {
	if e.Kind != "memory" {
		return nil
	}
	ns, key := e.Payload["namespace"], e.Payload["key"]
	if ns == "" || key == "" {
		return nil
	}
	if e.Payload["action"] == "tombstone" {
		return s.supersedePendingPipelineRuns(ctx, ns, key)
	}
	return s.persistPipelineWork(ctx, ns, key)
}

// RunOutboxTailer polls the outbox and fans events into the bus until
// ctx ends. The bus feeds MCP subscriptions and the SSE handler.
func (s *Store) RunOutboxTailer(ctx context.Context, b *bus.Bus, interval time.Duration, log *slog.Logger) {
	if interval <= 0 {
		interval = time.Second
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_, err := s.DrainOutbox(ctx, 100, func(e OutboxEvent) error {
				b.Publish(bus.Event{Kind: e.Kind, Key: e.Key, Data: e.Payload})
				return nil
			})
			if err != nil && ctx.Err() == nil {
				log.Error("outbox drain failed", "err", err)
			}
		}
	}
}
