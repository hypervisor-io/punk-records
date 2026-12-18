package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
	"github.com/hypervisor-io/punk-records/internal/task"
)

func testStore(t *testing.T) (*Proposals, *task.Ledger) {
	t.Helper()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "prop.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk := time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { clk = clk.Add(time.Millisecond); return clk }
	return NewProposals(db, now), task.NewLedger(db, now)
}

func TestProposalLifecycle(t *testing.T) {
	props, ledger := testStore(t)
	ctx := context.Background()
	tk, _, err := ledger.Submit(ctx, task.SubmitInput{Source: "acme"})
	if err != nil {
		t.Fatal(err)
	}

	pr, err := props.Create(ctx, tk.ID, "mutate", "runbooks__execute_restart", `{"service":"api"}`)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Status != "proposed" {
		t.Fatalf("status = %s", pr.Status)
	}

	upd, err := props.UpdateStatus(ctx, pr.ID, "approved", "susanoo:execution:55")
	if err != nil {
		t.Fatal(err)
	}
	if upd.Status != "approved" || upd.ExternalRef != "susanoo:execution:55" {
		t.Fatalf("upd = %+v", upd)
	}

	if _, err := props.UpdateStatus(ctx, pr.ID, "vaporized", ""); err == nil {
		t.Fatal("bad status accepted")
	}
	if _, err := props.UpdateStatus(ctx, "ghost", "approved", ""); err == nil {
		t.Fatal("missing proposal accepted")
	}

	list, err := props.ListByTask(ctx, tk.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v err=%v", list, err)
	}
}

func TestExpireStale(t *testing.T) {
	props, ledger := testStore(t)
	ctx := context.Background()
	tk, _, err := ledger.Submit(ctx, task.SubmitInput{Source: "s"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := props.Create(ctx, tk.ID, "mutate", "x", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	// age the clock far past the cutoff, then create a fresh one
	props.now = func() time.Time { return time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC) }
	fresh, err := props.Create(ctx, tk.ID, "mutate", "y", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	n, err := props.ExpireStale(ctx, 72*time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("expired %d err=%v, want 1", n, err)
	}
	o, _ := props.Get(ctx, old.ID)
	f, _ := props.Get(ctx, fresh.ID)
	if o.Status != "expired" || f.Status != "proposed" {
		t.Fatalf("old=%s fresh=%s", o.Status, f.Status)
	}
	_, events, err := ledger.Get(ctx, tk.ID)
	if err != nil || len(events) != 2 || events[1].Type != task.EventProposalDecision || events[1].Actor != "system" {
		t.Fatalf("missing sweep event: %+v err=%v", events, err)
	}
}

func TestDecisionHistory(t *testing.T) {
	props, ledger := testStore(t)
	ctx := t.Context()
	pr := proposalForReview(t, props, ledger)
	if _, err := props.UpdateStatus(ctx, pr.ID, "submitted", "review:9"); err != nil {
		t.Fatal(err)
	}
	decision, err := props.UpdateStatus(ctx, pr.ID, "rejected", "")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := props.UpdateStatus(ctx, pr.ID, "rejected", "")
	if err != nil || retry.ExternalRef != "review:9" || retry.UpdatedAt != decision.UpdatedAt {
		t.Errorf("retry changed decision: %+v, %v", retry, err)
	}
	for _, status := range []string{"approved", "expired", "submitted", "proposed"} {
		if _, err = props.UpdateStatus(ctx, pr.ID, status, ""); !errors.Is(err, ErrProposalConflict) {
			t.Errorf("expected conflict changing status to %q, got %v", status, err)
		}
	}
	if _, err = props.UpdateStatus(ctx, pr.ID, "rejected", "new-ref"); !errors.Is(err, ErrProposalConflict) {
		t.Errorf("expected conflict changing reference after rejection, got %v", err)
	}
	_, events, err := ledger.Get(ctx, pr.TaskID)
	if err != nil || len(events) != 3 {
		t.Fatalf("want submission and two proposal events, got %+v (%v)", events, err)
	}
}

func proposalForReview(t *testing.T, props *Proposals, ledger *task.Ledger) *Proposal {
	t.Helper()
	tk, _, err := ledger.Submit(t.Context(), task.SubmitInput{Source: "review"})
	if err != nil {
		t.Fatal(err)
	}
	pr, err := props.Create(t.Context(), tk.ID, "mutate", "x", "{}")
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func TestStaleProposalCannotBeatSweep(t *testing.T) {
	ctx := t.Context()
	props, ledger := testStore(t)
	props.SetMaxAge(time.Hour)
	pr := proposalForReview(t, props, ledger)
	pending, err := props.ListByStatus(ctx, "proposed", 100)
	if err != nil || len(pending) != 1 || pending[0].ExpiresAt == nil || !pending[0].ExpiresAt.Equal(pr.CreatedAt.Add(time.Hour)) {
		t.Fatalf("pending %+v, err=%v", pending, err)
	}
	if _, err = props.UpdateStatus(ctx, pr.ID, "submitted", "review:9"); err != nil {
		t.Fatal(err)
	}
	props.now = func() time.Time { return pr.CreatedAt.Add(time.Hour) }
	_, err = props.Decide(ctx, pr.ID, ProposalDecision{Status: "approved", Reviewer: "alice", Reason: "too late", ExternalRef: "unsafe"})
	if !errors.Is(err, ErrProposalConflict) {
		t.Fatalf("late approval = %v", err)
	}
	if n, err := props.ExpireStale(ctx, time.Hour); err != nil || n != 0 {
		t.Fatalf("repeated expiry n=%d err=%v", n, err)
	}
	got, err := props.Get(ctx, pr.ID)
	if err != nil || got.Status != "expired" || got.Reviewer != "system" || got.Reason == "" || got.ExternalRef != "review:9" {
		t.Fatalf("expired proposal %+v err=%v", got, err)
	}
	_, events, err := ledger.Get(ctx, pr.TaskID)
	if err != nil || len(events) != 3 || events[2].Type != task.EventProposalDecision || events[2].Actor != "system" || !events[2].CreatedAt.Equal(got.UpdatedAt) {
		t.Fatalf("expiry missing: events=%+v err=%v", events, err)
	}
	var expired task.ProposalDecisionPayload
	if err = json.Unmarshal(events[2].Payload, &expired); err != nil || expired.ProposalID != pr.ID || expired.From != "submitted" || expired.To != "expired" || expired.ExternalRef != "review:9" || expired.Reason != got.Reason {
		t.Fatalf("wrong expiry payload: %+v err=%v", expired, err)
	}
}

func TestDecisionAndExpiryRollbackOnLedgerError(t *testing.T) {
	ctx := t.Context()
	props, ledger := testStore(t)
	pr := proposalForReview(t, props, ledger)
	_, err := props.db.ExecContext(ctx, `
		CREATE TRIGGER prevent_decisions BEFORE INSERT ON task_events
		WHEN NEW.type = 'proposal_decision' BEGIN SELECT RAISE(ABORT, 'event unavailable'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := props.UpdateStatus(ctx, pr.ID, "approved", "ref"); err == nil {
		t.Fatal("decision reported success without an event")
	}
	props.now = func() time.Time { return pr.CreatedAt.Add(time.Hour) }
	if n, err := props.ExpireStale(ctx, time.Hour); err == nil || n != 0 {
		t.Fatalf("sweep n=%d err=%v", n, err)
	}
	got, err := props.Get(ctx, pr.ID)
	if err != nil || *got != *pr {
		t.Fatalf("proposal did not roll back: %+v err=%v", got, err)
	}
}

func TestDecisionRetainedAfterApplication(t *testing.T) {
	ctx := t.Context()
	props, ledger := testStore(t)
	pr := proposalForReview(t, props, ledger)
	const ref = "applied:x@1"
	if err := props.RecordApplication(ctx, pr.ID, "skillmine", ref); !errors.Is(err, ErrProposalConflict) {
		t.Fatalf("application before approval = %v", err)
	}
	d := ProposalDecision{Status: "approved", Reviewer: "oncall", Reason: "evidence confirmed"}
	approved, err := props.Decide(ctx, pr.ID, d)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := props.RecordApplication(ctx, pr.ID, "skillmine", ref); err != nil {
			t.Fatal(err)
		}
	}
	retry, err := props.Decide(ctx, pr.ID, d)
	if err != nil || retry.Reviewer != d.Reviewer || retry.Reason != d.Reason || retry.UpdatedAt != approved.UpdatedAt || retry.ExternalRef != ref {
		t.Fatalf("decision lost on apply: %+v err=%v", retry, err)
	}
	_, events, err := ledger.Get(ctx, pr.TaskID)
	if err != nil || len(events) != 3 || events[1].Actor != "oncall" || events[2].Type != task.EventProposalApplied || events[2].Actor != "skillmine" {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	var applied task.ProposalAppliedPayload
	if err = json.Unmarshal(events[2].Payload, &applied); err != nil || applied.ProposalID != pr.ID || applied.ExternalRef != ref {
		t.Fatalf("applied payload=%+v err=%v", applied, err)
	}
}

func TestConcurrentProposalDecision(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			dsn := filepath.Join(t.TempDir(), "concurrent.db")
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
			const workers = 12
			db.SetMaxOpenConns(workers)
			db.SetMaxIdleConns(workers)
			props, ledger := NewProposals(db, time.Now), task.NewLedger(db, time.Now)
			pr := proposalForReview(t, props, ledger)
			var requests [workers]ProposalDecision
			var results [workers]error
			var wg sync.WaitGroup
			gate := make(chan struct{})
			for i := range requests {
				status := []string{"approved", "rejected", "expired"}[i%3]
				requests[i] = ProposalDecision{Status: status, Reviewer: fmt.Sprintf("reviewer-%d", i), Reason: "tested", ExternalRef: "case:1"}
				wg.Go(func() {
					<-gate
					_, results[i] = props.Decide(ctx, pr.ID, requests[i])
				})
			}
			close(gate)
			wg.Wait()
			got, err := props.Get(ctx, pr.ID)
			if err != nil {
				t.Fatal(err)
			}
			wins := 0
			for i, err := range results {
				if err == nil {
					wins++
					if requests[i].Reviewer != got.Reviewer || requests[i].Status != got.Status {
						t.Fatalf("winner %+v overwritten by %+v", requests[i], got)
					}
				} else if !errors.Is(err, ErrProposalConflict) {
					t.Fatalf("unexpected error: %v", err)
				}
			}
			_, events, err := ledger.Get(ctx, pr.TaskID)
			if err != nil || wins != 1 || len(events) != 2 || events[1].Actor != got.Reviewer || events[1].Type != task.EventProposalDecision {
				t.Fatalf("wins=%d events=%+v err=%v", wins, events, err)
			}
			var d task.ProposalDecisionPayload
			if err = json.Unmarshal(events[1].Payload, &d); err != nil || d.ProposalID != pr.ID || d.From != "proposed" || d.To != got.Status || d.Reason != got.Reason || d.ExternalRef != got.ExternalRef {
				t.Fatalf("event does not match winner: %+v, %+v err=%v", d, got, err)
			}
		})
	}
}

func TestProposalStateTransitions(t *testing.T) {
	props, ledger := testStore(t)
	ctx := context.Background()
	tk, _, err := ledger.Submit(ctx, task.SubmitInput{Source: "acme"})
	if err != nil {
		t.Fatal(err)
	}

	// proposed -> submitted -> approved
	p1, err := props.Create(ctx, tk.ID, "mutate", "t1", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := props.UpdateStatus(ctx, p1.ID, "submitted", "ext:1"); err != nil {
		t.Fatalf("proposed -> submitted: %v", err)
	}
	if _, err := props.UpdateStatus(ctx, p1.ID, "proposed", ""); err == nil {
		t.Fatal("submitted -> proposed should fail")
	}
	if _, err := props.UpdateStatus(ctx, p1.ID, "approved", "ext:2"); err != nil {
		t.Fatalf("submitted -> approved: %v", err)
	}

	// Terminal states are immutable across all transitions.
	for _, next := range []string{"proposed", "submitted", "approved", "rejected", "expired"} {
		if _, err := props.UpdateStatus(ctx, p1.ID, next, "ext:x"); err == nil {
			t.Fatalf("approved -> %s should fail", next)
		}
	}

	// skillmine applied: stamp works once on approved, then stays immutable.
	if err := props.RecordApplication(ctx, p1.ID, "skillmine", "applied:t1@1.0.0"); err != nil {
		t.Fatalf("record application: %v", err)
	}
	if upd, err := props.Get(ctx, p1.ID); err != nil || upd.ExternalRef != "applied:t1@1.0.0" {
		t.Fatalf("after application: %+v %v", upd, err)
	}
	if err := props.RecordApplication(ctx, p1.ID, "skillmine", "applied:t1@1.0.1"); !errors.Is(err, ErrProposalConflict) {
		t.Fatal("second applied stamp should fail")
	}

	// rejected and expired are also immutable.
	p2, err := props.Create(ctx, tk.ID, "mutate", "t2", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := props.UpdateStatus(ctx, p2.ID, "rejected", ""); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"proposed", "submitted", "approved", "rejected", "expired"} {
		if _, err := props.UpdateStatus(ctx, p2.ID, next, "changed-ref"); !errors.Is(err, ErrProposalConflict) {
			t.Fatalf("rejected -> %s should fail", next)
		}
	}

	p3, err := props.Create(ctx, tk.ID, "mutate", "t3", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := props.UpdateStatus(ctx, p3.ID, "submitted", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := props.UpdateStatus(ctx, p3.ID, "expired", ""); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"proposed", "submitted", "approved", "rejected", "expired"} {
		if _, err := props.UpdateStatus(ctx, p3.ID, next, "changed-ref"); !errors.Is(err, ErrProposalConflict) {
			t.Fatalf("expired -> %s should fail", next)
		}
	}
}
