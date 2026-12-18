package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/hypervisor-io/punk-records/internal/policy"
)

type proposalPatchIn struct {
	Status      string `json:"status"`       // submitted|approved|rejected|expired
	ExternalRef string `json:"external_ref"` // consumer's execution id
	Reason      string `json:"reason"`
}

// handlePatchProposal is the consumer callback: an external system (or an
// operator) reports what happened to a proposed action.
func (s *Server) handlePatchProposal(w http.ResponseWriter, r *http.Request) {
	var in proposalPatchIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	reviewer := proposalReviewer(r)
	pr, err := s.props.Decide(r.Context(), chi.URLParam(r, "id"), policy.ProposalDecision{
		Status: in.Status, ExternalRef: in.ExternalRef, Reviewer: reviewer, Reason: in.Reason,
	})
	if err != nil {
		writeProposalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleListTaskProposals(w http.ResponseWriter, r *http.Request) {
	list, err := s.props.ListByTask(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func proposalReviewer(r *http.Request) string {
	if subject := verifiedSubject(r); strings.TrimSpace(subject) != "" {
		return subject
	}
	if keyID := verifiedKeyID(r); keyID != 0 {
		return fmt.Sprintf("key:%d", keyID)
	}
	return "operator" // local bootstrap, no credential
}

func writeProposalError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, policy.ErrProposalNotFound):
		code = http.StatusNotFound
	case errors.Is(err, policy.ErrInvalidDecision):
		code = http.StatusBadRequest
	case errors.Is(err, policy.ErrProposalConflict):
		code = http.StatusConflict
	}
	writeErr(w, code, err)
}

// A correction records a new note without reopening an approved action.
func (s *Server) handleProposalCorrection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.props.AddCorrection(r.Context(), chi.URLParam(r, "id"), proposalReviewer(r), in.Reason); err != nil {
		writeProposalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"status": "recorded"})
}
