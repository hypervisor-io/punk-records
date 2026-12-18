package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/policy"
	"github.com/hypervisor-io/punk-records/internal/task"
)

func TestProposalDecisionIdentityAndConflict(t *testing.T) {
	ctx := t.Context()
	s, keys, _ := inventoryServer(t, false)
	s.props.SetMaxAge(time.Hour)
	token, err := keys.Create(ctx, "key", "oncall")
	if err != nil {
		t.Fatal(err)
	}
	tk, _, err := s.ledger.Submit(ctx, task.SubmitInput{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	pr, err := s.props.Create(ctx, tk.ID, "config_change", "scale", `{"cpu":2}`)
	if err != nil {
		t.Fatal(err)
	}
	patch := func(body string, want int) *policy.Proposal {
		t.Helper()
		r := httptest.NewRequest(http.MethodPatch, "/v1/proposals/"+pr.ID, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Punk-Subject", "forged")
		rr := httptest.NewRecorder()
		s.Router().ServeHTTP(rr, r)
		if rr.Code != want {
			t.Fatalf("%s response = %d: %s, want %d", body, rr.Code, rr.Body, want)
		}
		if want != http.StatusOK {
			return nil
		}
		var got policy.Proposal
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	body := `{"status":"rejected","reviewer":"forged","reason":"requires capacity review","external_ref":"case-4"}`
	winner := patch(body, http.StatusOK)
	if winner.Reviewer != "oncall" || winner.Reason != "requires capacity review" || winner.ExpiresAt == nil ||
		!winner.ExpiresAt.Equal(pr.CreatedAt.Add(time.Hour)) || winner.TaskID != tk.ID {
		t.Fatalf("decision = %+v", winner)
	}
	if got := patch(body, http.StatusOK); got.UpdatedAt != winner.UpdatedAt {
		t.Errorf("retry changed decision timestamp: %+v", got)
	}
	patch(`{"status":"approved"}`, http.StatusConflict)
	patch(`{"status":"rejected","reason":"changed"}`, http.StatusConflict)
	patch(`{"status":"invalid"}`, http.StatusBadRequest)
	_, events, err := s.ledger.Get(ctx, tk.ID)
	if err != nil || len(events) != 2 || events[1].Actor != "oncall" || events[1].Type != task.EventProposalDecision {
		t.Fatalf("ledger events=%+v err=%v", events, err)
	}
}

func TestProposalCorrectionPreservesDecision(t *testing.T) {
	s, keys, _ := inventoryServer(t, false)
	ctx := t.Context()
	token, err := keys.Create(ctx, "ops", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	tk, _, err := s.ledger.Submit(ctx, task.SubmitInput{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	pr, err := s.props.Create(ctx, tk.ID, "config_change", "scale", "{}")
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string, code int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/v1/proposals/"+pr.ID+"/corrections", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		s.Router().ServeHTTP(rr, r)
		if rr.Code != code {
			t.Fatalf("status = %d, want %d: %s", rr.Code, code, rr.Body)
		}
	}
	const correction = `{"reason":"Incorrect environment in original review","reviewer":"spoof","status":"approved"}`
	post(correction, http.StatusConflict)
	if _, err := s.props.Decide(ctx, pr.ID, policy.ProposalDecision{Reviewer: "alice", Status: "rejected", Reason: "production limit"}); err != nil {
		t.Fatal(err)
	}
	post(`{"reason":"  "}`, http.StatusBadRequest)
	post(correction, http.StatusCreated)
	got, err := s.props.Get(ctx, pr.ID)
	if err != nil || got.Status != "rejected" || got.Reviewer != "alice" || got.Reason != "production limit" {
		t.Fatalf("changed original decision %+v %v", got, err)
	}
	_, log, err := s.ledger.Get(ctx, tk.ID)
	if err != nil || len(log) != 3 || log[2].Actor != "reviewer" || log[2].Type != "proposal_correction" ||
		!strings.Contains(string(log[2].Payload), pr.ID) || !strings.Contains(string(log[2].Payload), "Incorrect environment") {
		t.Fatalf("correction missing %+v %v", log, err)
	}
}
