package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
	"github.com/hypervisor-io/punk-records/internal/store"
)

func TestMessageRetentionMaintenanceEntrypoint(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "retention.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	reg := region.New(db, func() time.Time { return now })
	mem := memory.New(db, func() time.Time { return now })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var keep []string
	for _, ns := range []string{"decoy", "target"} {
		for _, a := range []string{"a", "b"} {
			if err := reg.Register(ctx, ns, a, ""); err != nil {
				t.Fatal(err)
			}
		}
		for _, kind := range []string{"old-acked", "unread", "recent-acked", "boundary"} {
			m, err := reg.SendMessage(ctx, region.MessageInput{Namespace: ns, Sender: "a", Recipient: "b", Body: kind})
			if err != nil {
				t.Fatal(err)
			}
			var ack any
			switch kind {
			case "old-acked":
				ack = store.TimeToDB(now.Add(-31 * 24 * time.Hour))
			case "recent-acked":
				ack = store.TimeToDB(now)
			case "boundary":
				ack = store.TimeToDB(now.Add(-30 * 24 * time.Hour))
			}
			if _, err := db.ExecContext(ctx, db.Rebind(`UPDATE agent_messages SET created_at=$1,acked_at=$2 WHERE id=$3`), store.TimeToDB(now.Add(-90*24*time.Hour)), ack, m.ID); err != nil {
				t.Fatal(err)
			}
			if kind != "old-acked" {
				keep = append(keep, m.ID)
			}
		}
	}
	// Scoped sweep must not delete the older decoy namespace's ACKed row.
	if n, err := reg.SweepMessageRetention(ctx, "target"); err != nil || n != 1 {
		t.Fatalf("scoped = %d %v", n, err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_messages WHERE namespace='decoy'`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("decoy changed = %d %v", count, err)
	}
	// Actual cmdServe maintenance tick body, with memory retention OFF.
	runRetentionSweeps(ctx, log, mem, reg, 0, 0)
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_messages`).Scan(&count); err != nil || count != 6 {
		t.Fatalf("maintenance = %d %v", count, err)
	}
	for _, id := range keep {
		if err := db.QueryRowContext(ctx, db.Rebind(`SELECT count(*) FROM agent_messages WHERE id=$1`), id).Scan(&count); err != nil || count != 1 {
			t.Fatalf("preserved %s = %d %v", id, count, err)
		}
	}
	reg.MessageRetention = 0
	now = now.Add(100 * 24 * time.Hour)
	runRetentionSweeps(ctx, log, mem, reg, 0, 0)
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_messages`).Scan(&count); err != nil || count != 6 {
		t.Fatalf("disabled = %d %v", count, err)
	}
}

// TestMemberExpiryMaintenanceEntrypoint checks that the hourly tick also
// expires stale namespace members when configured, and leaves them alone
// when member expiry is disabled (0).
func TestMemberExpiryMaintenanceEntrypoint(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "member-expiry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	reg := region.New(db, func() time.Time { return now })
	mem := memory.New(db, func() time.Time { return now })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, a := range []string{"stale", "fresh"} {
		if err := reg.Register(ctx, "ns", a, ""); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-10 * 24 * time.Hour)
	if _, err := db.ExecContext(ctx, db.Rebind(
		`UPDATE region_members SET last_seen_at=$1, joined_at=$1 WHERE namespace='ns' AND agent='stale'`),
		store.TimeToDB(old)); err != nil {
		t.Fatal(err)
	}

	// Disabled (0): the stale member survives the tick.
	runRetentionSweeps(ctx, log, mem, reg, 0, 0)
	members, err := reg.Members(ctx, "ns")
	if err != nil || len(members) != 2 {
		t.Fatalf("disabled expiry = %+v %v, want both members kept", members, err)
	}

	// Enabled with a 7-day window: the 10-day-stale member is removed,
	// the fresh one stays.
	runRetentionSweeps(ctx, log, mem, reg, 0, 7)
	members, err = reg.Members(ctx, "ns")
	if err != nil || len(members) != 1 || members[0].Agent != "fresh" {
		t.Fatalf("enabled expiry = %+v %v, want only fresh kept", members, err)
	}
}

func TestRetentionSweepsOutboxClaimsPipelineAndArchives(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "retention-all.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	reg := region.New(db, func() time.Time { return now })
	mem := memory.New(db, func() time.Time { return now })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Outbox: old delivered (deleted), recent delivered (kept), old undelivered (kept).
	if _, err := db.ExecContext(ctx, db.Rebind(`
		INSERT INTO memory_outbox (kind, key, payload, created_at, delivered_at) VALUES
		('memory', 'ns:/old-del', '{}', $1, $2),
		('memory', 'ns:/recent-del', '{}', $1, $3),
		('memory', 'ns:/undelivered', '{}', $1, NULL)`),
		store.TimeToDB(now.Add(-48*time.Hour)),
		store.TimeToDB(now.Add(-25*time.Hour)),
		store.TimeToDB(now.Add(-1*time.Hour))); err != nil {
		t.Fatal(err)
	}

	// 2. Work claims: old released (deleted), recent released (kept), active (kept).
	if _, err := db.ExecContext(ctx, db.Rebind(`
		INSERT INTO work_claims (namespace, key, holder, claimed_at, expires_at, released_at) VALUES
		('ns', '/old-rel', 'a1', $1, $2, $3),
		('ns', '/recent-rel', 'a1', $1, $2, $4),
		('ns', '/active', 'a1', $1, $5, NULL)`),
		store.TimeToDB(now.Add(-10*24*time.Hour)),
		store.TimeToDB(now.Add(-9*24*time.Hour)),
		store.TimeToDB(now.Add(-8*24*time.Hour)),
		store.TimeToDB(now.Add(-2*24*time.Hour)),
		store.TimeToDB(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	// 3. Pipeline runs: old terminal (deleted), recent terminal (kept), old pending/running (kept).
	if _, err := db.ExecContext(ctx, db.Rebind(`
		INSERT INTO memory_pipeline_runs
			(namespace, stage, stage_version, source_key, source_revision, status, created_at, finished_at) VALUES
		('ns', 'embed_link', 1, '/k1', 'r1', 'succeeded', $1, $2),
		('ns', 'embed_link', 1, '/k2', 'r2', 'failed', $1, $2),
		('ns', 'embed_link', 1, '/k3', 'r3', 'superseded', $1, $2),
		('ns', 'embed_link', 1, '/k4', 'r4', 'succeeded', $1, $3),
		('ns', 'embed_link', 1, '/k5', 'r5', 'pending', $1, NULL),
		('ns', 'embed_link', 1, '/k6', 'r6', 'running', $1, NULL)`),
		store.TimeToDB(now.Add(-10*24*time.Hour)),
		store.TimeToDB(now.Add(-8*24*time.Hour)),
		store.TimeToDB(now.Add(-2*24*time.Hour))); err != nil {
		t.Fatal(err)
	}

	// 4. Archived messages in an archive namespace not registered in regions.
	for _, a := range []string{"a", "b"} {
		if err := reg.Register(ctx, "proj", a, ""); err != nil {
			t.Fatal(err)
		}
	}
	oldArchMsg, err := reg.SendMessage(ctx, region.MessageInput{Namespace: "proj", Sender: "a", Recipient: "b", Body: "old archived"})
	if err != nil {
		t.Fatal(err)
	}
	recentArchMsg, err := reg.SendMessage(ctx, region.MessageInput{Namespace: "proj", Sender: "a", Recipient: "b", Body: "recent archived"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.AckMessages(ctx, "proj", "b", []string{oldArchMsg.ID, recentArchMsg.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ArchiveReadMessages(ctx, "proj", "proj-archive-20260925"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, db.Rebind(`UPDATE agent_messages SET acked_at=$1 WHERE id=$2`),
		store.TimeToDB(now.Add(-31*24*time.Hour)), oldArchMsg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, db.Rebind(`UPDATE agent_messages SET acked_at=$1 WHERE id=$2`),
		store.TimeToDB(now.Add(-5*24*time.Hour)), recentArchMsg.ID); err != nil {
		t.Fatal(err)
	}

	runRetentionSweeps(ctx, log, mem, reg, 0, 0)

	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memory_outbox`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("outbox remaining = %d %v, want 2 (/recent-del, /undelivered)", count, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM work_claims`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("claims remaining = %d %v, want 2 (/recent-rel, /active)", count, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memory_pipeline_runs`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("pipeline runs remaining = %d %v, want 3 (recent succeeded, pending, running)", count, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_messages WHERE namespace='proj-archive-20260925'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("archive messages remaining = %d %v, want 1 (recent archived)", count, err)
	}
}
