package policy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
)

// Proposal is one action awaiting an external approver. Punk Records never
// executes; the consumer reports the outcome back over the API.
type Proposal struct {
	ID          string     `json:"id"`
	TaskID      string     `json:"task_id"`
	ActionClass string     `json:"action_class"`
	Target      string     `json:"target"` // tool or runbook identifier
	Params      string     `json:"params"` // JSON
	Status      string     `json:"status"` // proposed|submitted|approved|rejected|expired
	ExternalRef string     `json:"external_ref,omitempty"`
	Reviewer    string     `json:"reviewer,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

var proposalStatuses = map[string]bool{
	"proposed": true, "submitted": true, "approved": true, "rejected": true, "expired": true,
}

// Proposals persists proposal state.
type Proposals struct {
	db     *store.DB
	now    func() time.Time
	maxAge time.Duration
}

func NewProposals(db *store.DB, now func() time.Time) *Proposals {
	if now == nil {
		now = time.Now
	}
	return &Proposals{db: db, now: now}
}

// SetMaxAge configures the decision deadline before serving requests.
// A non-positive age disables automatic expiration.
func (p *Proposals) SetMaxAge(age time.Duration) { p.maxAge = age }

func (p *Proposals) deadline(created time.Time) *time.Time {
	if p.maxAge <= 0 {
		return nil
	}
	expires := created.Add(p.maxAge)
	return &expires
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Create records a new proposal in status proposed.
func (p *Proposals) Create(ctx context.Context, taskID, actionClass, target, params string) (*Proposal, error) {
	if params == "" {
		params = "{}"
	}
	now := p.now().UTC()
	pr := &Proposal{
		ID: newID(), TaskID: taskID, ActionClass: actionClass, Target: target,
		Params: params, Status: "proposed",
		CreatedAt: now, UpdatedAt: now, ExpiresAt: p.deadline(now),
	}
	_, err := p.db.ExecContext(ctx, p.db.Rebind(`
		INSERT INTO proposals (id, task_id, action_class, target, params, status, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`),
		pr.ID, pr.TaskID, pr.ActionClass, pr.Target, pr.Params, pr.Status,
		store.TimeToDB(pr.CreatedAt), store.TimeToDB(pr.UpdatedAt))
	if err != nil {
		return nil, fmt.Errorf("create proposal: %w", err)
	}
	return pr, nil
}

const selectProposal = `
	SELECT id, task_id, action_class, target, params, status,
		   COALESCE(external_ref,''), reviewer, reason, created_at, updated_at
	FROM proposals`

// Get fetches one proposal.
func (p *Proposals) Get(ctx context.Context, id string) (*Proposal, error) {
	row := p.db.QueryRowContext(ctx, p.db.Rebind(selectProposal+` WHERE id = $1`), id)
	return p.scanProposal(row)
}

// ListByStatus returns proposals in a lifecycle state, newest first
// (the approval inbox's feed).
func (p *Proposals) ListByStatus(ctx context.Context, status string, limit int) ([]Proposal, error) {
	if !proposalStatuses[status] {
		return nil, fmt.Errorf("proposal: unknown status %q", status)
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := p.db.QueryContext(ctx, p.db.Rebind(selectProposal+` WHERE status = $1 ORDER BY created_at DESC LIMIT $2`), status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Proposal{}
	for rows.Next() {
		pr, err := p.scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *pr)
	}
	return out, rows.Err()
}

// ListByTask returns a task's proposals, oldest first.
func (p *Proposals) ListByTask(ctx context.Context, taskID string) ([]Proposal, error) {
	rows, err := p.db.QueryContext(ctx, p.db.Rebind(selectProposal+` WHERE task_id = $1 ORDER BY created_at`), taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Proposal{}
	for rows.Next() {
		pr, err := p.scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *pr)
	}
	return out, rows.Err()
}

type rowScanner interface{ Scan(dest ...any) error }

func (p *Proposals) scanProposal(row rowScanner) (*Proposal, error) {
	var pr Proposal
	var created, updated string
	err := row.Scan(&pr.ID, &pr.TaskID, &pr.ActionClass, &pr.Target, &pr.Params,
		&pr.Status, &pr.ExternalRef, &pr.Reviewer, &pr.Reason, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrProposalNotFound
	}
	if err != nil {
		return nil, err
	}
	if pr.CreatedAt, err = store.TimeFromDB(created); err != nil {
		return nil, err
	}
	if pr.UpdatedAt, err = store.TimeFromDB(updated); err != nil {
		return nil, err
	}
	pr.ExpiresAt = p.deadline(pr.CreatedAt)
	return &pr, nil
}
