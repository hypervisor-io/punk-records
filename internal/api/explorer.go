package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/hypervisor-io/punk-records/internal/memory"
)

func (s *Server) handleExplore(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := boardPaging(r)
	q := r.URL.Query()
	if err != nil || strings.TrimSpace(q.Get("q")) == "" || limit > 200 {
		writeErr(w, 400, fmt.Errorf("provide a search query, limit up to 200 and non-negative offset"))
		return
	}
	if limit == 0 {
		limit = 50
	}
	page, err := s.mem.Explore(r.Context(), chi.URLParam(r, "ns"), q.Get("q"), q.Get("sessions") == "1", limit, offset)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, page)
}

func (s *Server) handleDetail(w http.ResponseWriter, r *http.Request) {
	ctx, ns, key := r.Context(), chi.URLParam(r, "ns"), r.URL.Query().Get("key")
	limit, offset, err := boardPaging(r)
	if err != nil || limit > 50 || memory.ValidateKey(key) != nil {
		writeErr(w, 400, fmt.Errorf("provide a valid key, limit up to 50 and non-negative offset"))
		return
	}
	if limit == 0 {
		limit = 10
	}
	revisions, err := s.mem.History(ctx, ns, key, limit+1, offset)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	more := len(revisions) > limit
	if more {
		revisions = revisions[:limit]
	}
	links := []memory.Link{}
	truncated := false
	for _, direction := range []string{"out", "in"} {
		page, err := s.mem.NeighborsBounded(ctx, ns, key, memory.NeighborQuery{Direction: direction, Limit: 25})
		if err != nil {
			writeErr(w, 500, err)
			return
		}
		links = append(links, page.Links...)
		truncated = truncated || page.HasMore
	}
	writeJSON(w, 200, map[string]any{"revisions": revisions, "more": more, "links": links, "links_truncated": truncated})
}

func (s *Server) handleQuality(w http.ResponseWriter, r *http.Request) {
	report, err := s.mem.Quality(r.Context(), chi.URLParam(r, "ns"))
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, report)
}

func (s *Server) handleHandoffs(w http.ResponseWriter, r *http.Request) {
	events, err := s.region.Handoffs(r.Context(), chi.URLParam(r, "ns"), queryLimit(r))
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]any{"events": events})
}
