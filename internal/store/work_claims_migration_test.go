package store

import (
	"testing"
	"time"
)

func TestUniqueWorkClaimsMigration(t *testing.T) {
	ctx := t.Context()
	db := openTest(t)
	// Simulate the old race before applying 0029. Keep the newest still
	// live claim even if the last insert had a shorter, expired lease.
	st, err := db.MigrateStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range st {
		if m.Version >= 29 {
			if _, err := db.MigrateDown(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	now := time.Now()
	insert := func(ns, holder string, expiry time.Time) error {
		_, err := db.ExecContext(ctx, db.Rebind(`
			INSERT INTO work_claims(namespace,key,holder,claimed_at,expires_at)
			VALUES ($1, '/task', $2, $3, $4)`), ns, holder, TimeToDB(now.Add(-time.Hour)), TimeToDB(expiry))
		return err
	}
	live := now.Add(time.Hour)
	for _, holder := range []string{"old", "winner", "expired"} {
		expiry := live
		if holder == "expired" {
			expiry = now.Add(-time.Minute)
		}
		if err := insert("repo", holder, expiry); err != nil {
			t.Fatal(err)
		}
	}
	if err := insert("other", "independent", live); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	if err := insert("repo", "duplicate", live); err == nil {
		t.Fatal("second unreleased claim accepted")
	}

	var total, closed int
	var winner, released string
	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*), COUNT(released_at), MAX(CASE WHEN released_at IS NULL THEN holder END), MAX(released_at)
		FROM work_claims WHERE namespace = 'repo'`).Scan(&total, &closed, &winner, &released)
	if err != nil || total != 3 || closed != 2 || winner != "winner" {
		t.Fatalf("after repair: total=%d closed=%d winner=%q err=%v", total, closed, winner, err)
	}
	if err := insert("other", "duplicate", live); err == nil {
		t.Fatal("the other namespace's lease was closed")
	}
	if _, err := TimeFromDB(released); err != nil {
		t.Fatal(err)
	}
}
