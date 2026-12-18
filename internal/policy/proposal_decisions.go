package policy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
	"github.com/hypervisor-io/punk-records/internal/task"
)

var (
	ErrProposalNotFound = errors.New("proposal not found")
	ErrProposalConflict = errors.New("proposal conflict")
	ErrInvalidDecision  = errors.New("invalid proposal decision")
)

// ProposalDecision is a consumer callback. The HTTP boundary supplies
// Reviewer from the verified credential, never from the JSON body.
type ProposalDecision struct {
	Status, Reviewer, Reason, ExternalRef string
}

// UpdateStatus retains the original callback for consumers without a
// reviewer identity. Call Decide to include reviewer and reason.
func (p *Proposals) UpdateStatus(ctx context.Context, id, status, externalRef string) (*Proposal, error) {
	return p.Decide(ctx, id, ProposalDecision{Status: status, Reviewer: "consumer", ExternalRef: externalRef})
}

func (p *Proposals) lockedProposal(ctx context.Context, tx *sql.Tx, id string) (*Proposal, error) {
	q := selectProposal + ` WHERE id = $1`
	if p.db.Driver == "postgres" {
		q += " FOR UPDATE"
	} else {
		// Acquire SQLite's writer lock before the read snapshot to avoid
		// an upgrade failure when other processes submit decisions.
		if _, err := tx.ExecContext(ctx, `UPDATE proposals SET status = status WHERE 0`); err != nil {
			return nil, err
		}
	}
	return p.scanProposal(tx.QueryRowContext(ctx, p.db.Rebind(q), id))
}

// Decide permits submission and direct or subsequent terminal decisions.
// An identical retry reuses the committed decision and its event.
func (p *Proposals) Decide(ctx context.Context, id string, d ProposalDecision) (*Proposal, error) {
	if !proposalStatuses[d.Status] || strings.TrimSpace(d.Reviewer) == "" {
		return nil, fmt.Errorf("%w: expected a known status and reviewer", ErrInvalidDecision)
	}
	pr, _, err := p.transition(ctx, id, d)
	if err == nil && pr.Status != d.Status {
		return nil, fmt.Errorf("%w: proposal %s has expired", ErrProposalConflict, id)
	}
	return pr, err
}

func automaticExpiry() ProposalDecision {
	return ProposalDecision{Status: "expired", Reviewer: "system", Reason: "proposal deadline reached"}
}

func (p *Proposals) transition(ctx context.Context, id string, d ProposalDecision) (*Proposal, bool, error) {
	var pr *Proposal
	var changed bool
	err := p.db.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		pr, err = p.lockedProposal(ctx, tx, id)
		if err != nil {
			return err
		}
		now := p.now().UTC()
		pending := pr.Status == "proposed" || pr.Status == "submitted"
		if pending && pr.ExpiresAt != nil && !now.Before(*pr.ExpiresAt) && d.Status != "expired" {
			// A stale click between sweeps must commit an expiry before
			// returning a conflict. Discard the attempted decision's data.
			d = automaticExpiry()
		}
		if d.ExternalRef == "" {
			d.ExternalRef = pr.ExternalRef
		}
		// A pre-0030 proposal can lack attribution. A matching retry may
		// read that decision but cannot retroactively supply a reviewer.
		if d.Status == pr.Status && d.Status != "proposed" && d.ExternalRef == pr.ExternalRef &&
			d.Reason == pr.Reason && (pr.Reviewer == "" || d.Reviewer == pr.Reviewer) {
			return nil
		}
		if !pending || d.Status == "proposed" || d.Status == pr.Status {
			return fmt.Errorf("%w: proposal %s is already %s", ErrProposalConflict, id, pr.Status)
		}
		event := task.ProposalDecisionPayload{
			ProposalID: id, From: pr.Status, To: d.Status, Reason: d.Reason, ExternalRef: d.ExternalRef,
		}
		_, err = tx.ExecContext(ctx, p.db.Rebind(`
			UPDATE proposals SET status = $1, reviewer = $2, reason = $3,
				external_ref = NULLIF($4, ''), updated_at = $5 WHERE id = $6`),
			d.Status, d.Reviewer, d.Reason, d.ExternalRef, store.TimeToDB(now), id)
		if err != nil {
			return err
		}
		ledger := task.NewLedger(p.db, func() time.Time { return now })
		if err := ledger.AppendTx(ctx, tx, pr.TaskID, task.EventProposalDecision, d.Reviewer, event); err != nil {
			return err
		}
		pr.Status, pr.UpdatedAt = d.Status, now
		pr.Reviewer, pr.Reason, pr.ExternalRef = d.Reviewer, d.Reason, d.ExternalRef
		changed = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return pr, changed, nil
}

// ExpireStale sweeps pending proposals. Each expiry takes the same row
// lock and writes the same event as an inline expiry. Another reviewer or
// sweeper may win between discovery and the transaction.
func (p *Proposals) ExpireStale(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	rows, err := p.db.QueryContext(ctx, p.db.Rebind(`
		SELECT id FROM proposals
		WHERE status IN ('proposed','submitted') AND created_at <= $1`), store.TimeToDB(p.now().Add(-maxAge)))
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var count int64
	for _, id := range ids {
		_, changed, err := p.transition(ctx, id, automaticExpiry())
		if errors.Is(err, ErrProposalConflict) {
			continue
		}
		if err != nil {
			return count, err
		}
		if changed {
			count++
		}
	}
	return count, nil
}

// RecordApplication marks an approved proposal applied by a consumer.
// It preserves the original reviewer, reason and decision timestamp. A
// callback that repeats "approved" cannot overwrite that decision.
func (p *Proposals) RecordApplication(ctx context.Context, id, actor, ref string) error {
	if actor == "" || ref == "" {
		return ErrInvalidDecision
	}
	return p.db.WithTx(ctx, func(tx *sql.Tx) error {
		pr, err := p.lockedProposal(ctx, tx, id)
		if err != nil {
			return err
		}
		if pr.Status != "approved" {
			return ErrProposalConflict
		}
		if pr.ExternalRef == ref {
			return nil
		}
		if strings.HasPrefix(pr.ExternalRef, "applied:") {
			return ErrProposalConflict
		}
		if _, err := tx.ExecContext(ctx, p.db.Rebind(`UPDATE proposals SET external_ref = $1 WHERE id = $2`), ref, id); err != nil {
			return err
		}
		return task.NewLedger(p.db, p.now).AppendTx(ctx, tx, pr.TaskID, task.EventProposalApplied, actor,
			task.ProposalAppliedPayload{ProposalID: id, ExternalRef: ref})
	})
}

// AddCorrection appends a review note to a terminal decision. No proposal
// fields are updated and consumers receive no new authorization.
func (p *Proposals) AddCorrection(ctx context.Context, id, reviewer, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || strings.TrimSpace(reviewer) == "" {
		return fmt.Errorf("%w: a reviewer and correction are required", ErrInvalidDecision)
	}
	return p.db.WithTx(ctx, func(tx *sql.Tx) error {
		pr, err := p.lockedProposal(ctx, tx, id)
		if err != nil {
			return err
		}
		switch pr.Status {
		case "approved", "rejected", "expired":
			return task.NewLedger(p.db, p.now).AppendTx(ctx, tx, pr.TaskID, task.EventProposalCorrection, reviewer,
				map[string]string{"proposal_id": pr.ID, "status": pr.Status, "reason": reason})
		default:
			return fmt.Errorf("%w: a final decision is required", ErrProposalConflict)
		}
	})
}
