package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/hypervisor-io/punk-records/internal/authz"
	"github.com/hypervisor-io/punk-records/internal/memory"
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type errorString string

func (e errorString) Error() string { return string(e) }

var errNotFound = errorString("not found")

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func queryLimit(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return n
}

func queryMaxTokens(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("max_tokens"))
	return n
}

type rememberIn struct {
	Key        string         `json:"key"`
	Body       string         `json:"body"`
	Attributes map[string]any `json:"attributes"`
	Author     string         `json:"author"`
	Importance float64        `json:"importance"`
}

func (s *Server) handleRemember(w http.ResponseWriter, r *http.Request) {
	var in rememberIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	f, err := s.mem.Write(r.Context(), memory.WriteInput{
		Namespace: chi.URLParam(r, "ns"), Key: in.Key, Body: in.Body,
		Attributes: in.Attributes, Author: in.Author, Writer: in.Author,
		Importance: in.Importance,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) handleRecall(w http.ResponseWriter, r *http.Request) {
	ns, prefix, limit := chi.URLParam(r, "ns"), r.URL.Query().Get("prefix"), queryLimit(r)
	maxTokens := queryMaxTokens(r)
	if asOfRaw := r.URL.Query().Get("as_of"); asOfRaw != "" {
		asOf, err := time.Parse(time.RFC3339, asOfRaw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		facts, err := s.mem.RecallAsOf(r.Context(), ns, prefix, asOf, limit)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, memory.TokenBudget(facts, maxTokens))
		return
	}
	facts, err := s.mem.Recall(r.Context(), ns, prefix, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, memory.TokenBudget(facts, maxTokens))
}

func (s *Server) handleForget(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	err := s.mem.Forget(r.Context(), chi.URLParam(r, "ns"), key, r.URL.Query().Get("author"))
	switch {
	case errors.Is(err, memory.ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	case err != nil:
		writeErr(w, http.StatusBadRequest, err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "tombstoned", "key": key})
	}
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	ns, q, limit := chi.URLParam(r, "ns"), r.URL.Query().Get("q"), queryLimit(r)
	maxTokens := queryMaxTokens(r)
	compact := r.URL.Query().Get("format") == "compact"
	// Compaction runs before budgeting so the token budget is spent on
	// clipped bodies, which is the point of asking for compact.
	writeFacts := func(facts []memory.Fact) {
		if compact {
			writeJSON(w, http.StatusOK, memory.TokenBudgetCompact(memory.CompactFacts(facts, 0), maxTokens))
			return
		}
		writeJSON(w, http.StatusOK, memory.TokenBudget(facts, maxTokens))
	}
	writeScored := func(scored []memory.ScoredFact) {
		if compact {
			writeJSON(w, http.StatusOK, memory.TokenBudgetCompact(memory.CompactScored(scored, 0), maxTokens))
			return
		}
		writeJSON(w, http.StatusOK, memory.TokenBudgetScored(scored, maxTokens))
	}
	// R01: an explicit strategy opts out of the legacy path below into an
	// inspectable routed search; the envelope carries the selected mode,
	// router reasons and any fallback. strategy="" keeps the legacy
	// behavior byte-identical (including its auto-parsed temporal
	// windows). The namespace is the path parameter enforced by the A01
	// hook, so the envelope can never escape the authz guard, and
	// max_tokens is applied inside RoutedSearch. An explicit since/until
	// window is CARRIED through historical (and resolves auto to
	// historical); a windowed strategy that cannot honor it fails 400 -
	// the combination is never silently ignored.
	if strategy := r.URL.Query().Get("strategy"); strategy != "" {
		req := memory.RouteRequest{
			Mode:      memory.RouteMode(strategy),
			Query:     q,
			Limit:     limit,
			MaxTokens: maxTokens,
			Anchors:   r.URL.Query()["anchor"],
		}
		if sinceRaw, untilRaw := r.URL.Query().Get("since"), r.URL.Query().Get("until"); sinceRaw != "" || untilRaw != "" {
			if sinceRaw == "" || untilRaw == "" {
				writeErr(w, http.StatusBadRequest, errors.New("memory: since requires until"))
				return
			}
			since, err := time.Parse(time.RFC3339, sinceRaw)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			until, err := time.Parse(time.RFC3339, untilRaw)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			req.Window = &memory.RouteWindow{From: since, To: until}
		}
		res, err := s.mem.RoutedSearch(r.Context(), ns, req)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if sinceRaw, untilRaw := r.URL.Query().Get("since"), r.URL.Query().Get("until"); sinceRaw != "" || untilRaw != "" {
		if sinceRaw == "" || untilRaw == "" {
			writeErr(w, http.StatusBadRequest, errors.New("memory: since requires until"))
			return
		}
		since, err := time.Parse(time.RFC3339, sinceRaw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		until, err := time.Parse(time.RFC3339, untilRaw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		facts, err := s.mem.WindowedSearch(r.Context(), ns, q, since, until, limit)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeFacts(facts)
		return
	}
	// Auto-parsed temporal phrases only apply to the plain search path.
	// WindowedSearch is FTS-only, so hybrid/interleave callers keep their
	// chosen path even when the query text contains a recognized temporal
	// phrase (e.g. a bare year) — otherwise they'd silently lose vector
	// fusion/scoring.
	if fusion, mode := r.URL.Query().Get("fusion"), r.URL.Query().Get("mode"); fusion != "interleave" && mode != "hybrid" {
		if from, to, cleaned, ok := memory.ParseTemporal(q, time.Now()); ok {
			facts, err := s.mem.WindowedSearch(r.Context(), ns, cleaned, from, to, limit)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			writeFacts(facts)
			return
		}
	}
	if r.URL.Query().Get("fusion") == "interleave" {
		scored, err := s.mem.InterleaveSearch(r.Context(), ns, q, limit)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		memory.MarkCodeMapStale(scored, r.URL.Query().Get("revision"))
		writeScored(scored)
		return
	}
	if r.URL.Query().Get("mode") == "hybrid" {
		halfLife := time.Duration(0)
		if h := r.URL.Query().Get("half_life_hours"); h != "" {
			n, err := strconv.Atoi(h)
			if err != nil || n < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad half_life_hours"})
				return
			}
			halfLife = time.Duration(n) * time.Hour
		}
		if sc := r.URL.Query().Get("scored"); sc == "1" || sc == "true" {
			var scored []memory.ScoredFact
			var err error
			opts := memory.HybridOpts{Limit: limit, RecencyHalfLife: halfLife, Anchors: r.URL.Query()["anchor"]}
			if exp := r.URL.Query().Get("expand"); (exp == "1" || exp == "true") && s.expander != nil {
				// HybridSearchExpandedWith already applies its own rerank
				// pass internally over the merged candidates; routing here
				// avoids a second, redundant rerank pass.
				scored, err = s.mem.HybridSearchExpandedWith(r.Context(), ns, q, opts, s.expander)
			} else {
				scored, err = s.mem.HybridSearchRerankedWith(r.Context(), ns, q, opts)
			}
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			memory.MarkCodeMapStale(scored, r.URL.Query().Get("revision"))
			writeScored(scored)
			return
		}
		facts, err := s.mem.HybridSearch(r.Context(), ns, q, limit, halfLife)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeFacts(facts)
		return
	}
	facts, err := s.mem.Search(r.Context(), ns, q, limit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeFacts(facts)
}

var memoryKeepalive = 15 * time.Second

// handleMemoryEvents streams memory changes for a namespace prefix over
// SSE, fed by the outbox tailer through the bus (P12.3): the wake-on-
// change surface consumers poll-free.
func (s *Server) handleMemoryEvents(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	slots, ok := s.acquireStream(r, ns, "memory-events")
	if !ok {
		writeRateLimited(w, "too many concurrent streams")
		return
	}
	defer s.releaseStream(slots)

	if s.bus == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "event bus not wired"})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	prefix := r.URL.Query().Get("prefix")
	events, cancel := s.bus.Subscribe()
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fl.Flush()

	// A02: the initial access is path-enforced by the A01 hook (GET =>
	// read on {ns}), but the stream outlives that one check: the
	// credential that opened the stream AND the namespace grant are
	// rechecked before every delivery and on keepalive ticks, so revoking
	// either mid-stream closes the connection instead of staying open or
	// continuing to notify.
	subject := verifiedSubject(r)
	keyID := verifiedKeyID(r)
	if !s.streamAllowed(r.Context(), keyID, subject, ns, authz.OpRead) {
		return
	}
	keep := time.NewTicker(memoryKeepalive)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keep.C:
			if !s.streamAllowed(r.Context(), keyID, subject, ns, authz.OpRead) {
				return
			}
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			fl.Flush()
		case e, open := <-events:
			if !open {
				return
			}
			// Exact-namespace match (not a raw string prefix): namespaces
			// can never contain ':' (see memory.Store.ensureNamespace), so
			// splitBusKey unambiguously separates the event's namespace
			// from its key, and a namespace sharing this one's textual
			// prefix (the historical "ns" vs "ns:private" bug) can never
			// be mistaken for it.
			bns, key := splitBusKey(e.Key)
			if e.Kind != "memory" || bns != ns || !strings.HasPrefix(key, prefix) {
				continue
			}
			if !s.streamAllowed(r.Context(), keyID, subject, ns, authz.OpRead) {
				return // credential or grant revoked mid-stream: stop delivering
			}
			raw, err := json.Marshal(e)
			if err != nil {
				continue
			}
			if _, err := w.Write([]byte("event: memory\ndata: " + string(raw) + "\n\n")); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func (s *Server) handleListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.mem.ListKeys(r.Context(), chi.URLParam(r, "ns"), r.URL.Query().Get("prefix"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	p, err := s.mem.Profile(r.Context(), chi.URLParam(r, "ns"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	d, err := s.mem.Diagnose(r.Context(), chi.URLParam(r, "ns"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// pipelineRunJSON adds a derived duration to the stored run record.
type pipelineRunJSON struct {
	memory.PipelineRun
	DurationMS int64 `json:"duration_ms,omitempty"`
}

// handlePipelineRuns reports enrichment pipeline runs for a namespace
// (P01): per (stage, stage_version, source_key, source_revision) work
// unit the status, attempts, timing and derived-output count. Failures
// carry only a sanitized error class - raw error text is never stored
// (see classifyStageError), so this surface cannot leak secrets.
// Optional filters: ?stage= and ?status=.
func (s *Server) handlePipelineRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.mem.ListPipelineRuns(r.Context(), chi.URLParam(r, "ns"),
		r.URL.Query().Get("stage"), r.URL.Query().Get("status"), queryLimit(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]pipelineRunJSON, 0, len(runs))
	for _, run := range runs {
		j := pipelineRunJSON{PipelineRun: run}
		if run.StartedAt != nil && run.FinishedAt != nil {
			j.DurationMS = run.FinishedAt.Sub(*run.StartedAt).Milliseconds()
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

// MountPipeline registers GET /v1/namespaces/{ns}/pipeline, the P01
// enrichment status surface. It rides the same authMiddleware as the
// rest of /v1, so the A01/A02 namespace gate applies (GET requires a
// read grant on {ns} when enforcement is on). Registration lives here,
// next to the handler, on the MountUI/MountBrain pattern.
func (s *Server) MountPipeline() {
	if s.mem == nil {
		return
	}
	s.mux.With(s.authMiddleware).Get("/v1/namespaces/{ns}/pipeline", s.handlePipelineRuns)
}
