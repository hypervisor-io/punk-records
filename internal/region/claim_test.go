package region

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
)

func newClaimTest(t *testing.T) (*Store, *store.DB) {
	t.Helper()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "claim.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk := time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC)
	return New(db, func() time.Time { clk = clk.Add(time.Millisecond); return clk }), db
}

func TestClaimBlocksSecondHolder(t *testing.T) {
	s, _ := newClaimTest(t)
	ctx := context.Background()

	if _, err := s.ClaimWork(ctx, "repo", "/file/a.go", "agent-1", time.Hour); err != nil {
		t.Fatal(err)
	}
	// second agent on same key blocked
	_, err := s.ClaimWork(ctx, "repo", "/file/a.go", "agent-2", time.Hour)
	var claimed *ErrClaimed
	if !errors.As(err, &claimed) || claimed.Holder != "agent-1" {
		t.Fatalf("second claim err = %v, want ErrClaimed by agent-1", err)
	}
	// different key is free
	if _, err := s.ClaimWork(ctx, "repo", "/file/b.go", "agent-2", time.Hour); err != nil {
		t.Fatal(err)
	}
	// holder re-claiming its own key extends, no error
	if _, err := s.ClaimWork(ctx, "repo", "/file/a.go", "agent-1", time.Hour); err != nil {
		t.Fatalf("self re-claim: %v", err)
	}

	claims, err := s.ListClaims(ctx, "repo")
	if err != nil || len(claims) != 2 {
		t.Fatalf("live claims = %v err=%v", claims, err)
	}

	// release frees it for agent-2
	if err := s.ReleaseWork(ctx, "repo", "/file/a.go", "agent-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimWork(ctx, "repo", "/file/a.go", "agent-2", time.Hour); err != nil {
		t.Fatalf("claim after release: %v", err)
	}
}

func TestExpiredClaimReclaimable(t *testing.T) {
	s, _ := newClaimTest(t)
	ctx := context.Background()
	clk := time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clk }

	if _, err := s.ClaimWork(ctx, "repo", "/x", "a1", time.Minute); err != nil {
		t.Fatal(err)
	}
	clk = clk.Add(2 * time.Minute) // lease lapsed
	if _, err := s.ClaimWork(ctx, "repo", "/x", "a2", time.Minute); err != nil {
		t.Fatalf("reclaim after expiry: %v", err)
	}
	claims, _ := s.ListClaims(ctx, "repo")
	if len(claims) != 1 || claims[0].Holder != "a2" {
		t.Fatalf("claims = %+v", claims)
	}
}

// Race independent holders on new keys, at expiry and against the
// incumbent's renewal. Check every loser, including the reported owner:
// a uniqueness error or a busy connection is not a lease conflict.
func TestConcurrentClaimSingleWinner(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			dsn := filepath.Join(t.TempDir(), "claim.db")
			if driver == "postgres" {
				dsn = os.Getenv("PUNK_TEST_PG_DSN")
				if dsn == "" {
					t.Skip("PUNK_TEST_PG_DSN not set")
				}
			}
			db, err := store.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.MigrateUp(ctx); err != nil {
				t.Fatal(err)
			}

			// Exercise separate writers even on SQLite, like separate CLI processes.
			db.SetMaxOpenConns(12)
			db.SetMaxIdleConns(12)
			now := time.Now().UTC()
			s := New(db, func() time.Time { return now })
			for round := 0; round < 10; round++ {
				ns := fmt.Sprintf("claim-race-%d-%d", time.Now().UnixNano(), round)
				owner := raceClaims(t, s, ns, "new", "", now)
				now = now.Add(time.Minute)
				raceClaims(t, s, ns, "renew", owner, now)
				now = now.Add(time.Hour)
				owner = raceClaims(t, s, ns, "expired", "", now)
				if err := s.ReleaseWork(ctx, ns, "/hot", owner); err != nil {
					t.Fatal(err)
				}
				raceClaims(t, s, ns, "released", "", now)
				var total, closed int
				err := db.QueryRowContext(ctx, db.Rebind(`SELECT COUNT(*), COUNT(released_at)
					FROM work_claims WHERE namespace = $1`), ns).Scan(&total, &closed)
				if err != nil || total != 4 || closed != 3 {
					t.Fatalf("history: total=%d closed=%d err=%v", total, closed, err)
				}
			}
		})
	}
}

func raceClaims(t *testing.T, s *Store, ns, phase, incumbent string, now time.Time) string {
	t.Helper()
	ctx := t.Context()
	const workers = 12
	gate := make(chan struct{})
	var wg sync.WaitGroup
	var results [workers]error
	var holders [workers]string
	for i := range holders {
		holders[i] = fmt.Sprintf("%s-%d", phase, i)
		if i == 0 && incumbent != "" {
			holders[i] = incumbent
		}
		wg.Go(func() {
			<-gate
			_, results[i] = s.ClaimWork(ctx, ns, "/hot", holders[i], time.Hour)
		})
	}
	close(gate)
	wg.Wait()
	live, err := s.ListClaims(ctx, ns)
	if err != nil || len(live) != 1 {
		t.Fatalf("after %s: %v, %v", phase, live, err)
	}
	owner := live[0].Holder
	if incumbent != "" && owner != incumbent {
		t.Fatalf("renewal lost to %+v", live[0])
	}
	if live[0].ExpiresAt != store.TimeToDB(now.Add(time.Hour)) {
		t.Fatalf("after %s: wrong expiry %s", phase, live[0].ExpiresAt)
	}
	wins := 0
	for i, err := range results {
		if err == nil {
			wins++
			if holders[i] != owner {
				t.Fatalf("after %s: winner %q, live holder %q", phase, holders[i], owner)
			}
			continue
		}
		var conflict *ErrClaimed
		if !errors.As(err, &conflict) || conflict.Holder != owner {
			t.Fatalf("after %s: loser got %v, want ErrClaimed by %s", phase, err, owner)
		}
	}
	if wins != 1 {
		t.Fatalf("%s winners = %d, want 1", phase, wins)
	}
	return owner
}

func TestClaimRequiresPositiveTTL(t *testing.T) {
	s, _ := newClaimTest(t)
	for _, ttl := range []time.Duration{0, -time.Hour} {
		if _, err := s.ClaimWork(t.Context(), "repo", "/key", "worker", ttl); err == nil {
			t.Errorf("accepted ttl %v", ttl)
		}
	}
}

func TestSweepClaimsPreservesActiveAndRecent(t *testing.T) {
	s, db := newClaimTest(t)
	ctx := context.Background()
	clk := time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clk }

	// Old released claims across multiple batches.
	for i := 0; i < 5; i++ {
		key := "/old/" + string(rune('a'+i))
		if _, err := s.ClaimWork(ctx, "repo", key, "a1", time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := s.ReleaseWork(ctx, "repo", key, "a1"); err != nil {
			t.Fatal(err)
		}
	}
	// Expired-but-unreleased claim: released_at IS NULL, must NOT be deleted by SweepClaims.
	if _, err := s.ClaimWork(ctx, "repo", "/unreleased-expired", "a1", time.Minute); err != nil {
		t.Fatal(err)
	}

	clk = clk.Add(10 * 24 * time.Hour)

	// Active claim: must NOT be deleted.
	if _, err := s.ClaimWork(ctx, "repo", "/active", "a2", time.Hour); err != nil {
		t.Fatal(err)
	}
	// Recent released claim (within 7d): must NOT be deleted.
	if _, err := s.ClaimWork(ctx, "repo", "/recent", "a2", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseWork(ctx, "repo", "/recent", "a2"); err != nil {
		t.Fatal(err)
	}

	// Zero/negative maxAge is a no-op.
	if n, err := s.SweepClaims(ctx, 0); err != nil || n != 0 {
		t.Fatalf("SweepClaims(0) = %d %v, want 0", n, err)
	}

	// Sweep with small batch size=2 to verify bounded multi-batch deletion.
	n, err := s.sweepClaims(ctx, 7*24*time.Hour, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("swept = %d, want 5", n)
	}

	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM work_claims`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 3 {
		t.Fatalf("remaining work_claims = %d, want 3 (/unreleased-expired, /active, /recent)", remaining)
	}
}
