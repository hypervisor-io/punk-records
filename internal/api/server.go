// Package api is the HTTP surface: health probes now, /v1 REST later (P2+).
package api

import (
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/hypervisor-io/punk-records/internal/bus"
	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/policy"
	"github.com/hypervisor-io/punk-records/internal/region"
	"github.com/hypervisor-io/punk-records/internal/registry"
	"github.com/hypervisor-io/punk-records/internal/route"
	"github.com/hypervisor-io/punk-records/internal/store"
	"github.com/hypervisor-io/punk-records/internal/task"
)

// Deps carries the subsystems the API exposes. Nil members leave their
// routes unregistered (nothing merges unwired; tests wire what they test).
type Deps struct {
	Memory        *memory.Store
	Ledger        *task.Ledger
	Router        *route.Router
	Proposals     *policy.Proposals
	Keys          *Keys // nil disables auth entirely (unit tests)
	Bus           *bus.Bus
	DB            *store.DB // cost summaries
	Reg           *registry.Registry
	Region        *region.Store        // nil: brain snapshot reports no members or claims
	Expander      memory.QueryExpander // nil disables search's expand param (deterministic-first)
	DefaultBudget task.Budget

	// TurnContextTokens is the token budget for the per-turn (mode=turn)
	// path of GET /v1/agent/context. 0 disables that mode:
	// it answers an empty context so hook clients stay no-ops.
	TurnContextTokens int
	// Inject lists the session-start context components ("directives",
	// "profile", "entities", "facts"). Empty means the default:
	// profile, entities, facts.
	Inject []string

	// Runtime flags the overview reports; zero values read as off.
	AIEnabled        bool
	MessagingEnabled bool
	AuthzMode        string // config authz.enforcement ("" reads as "off")

	// Limits bounds inbound request work (body size, per-IP rate on the
	// write endpoints, concurrent streams/awaits). The zero value takes
	// the generous package defaults; see limits.go.
	Limits Limits
}

// Server owns the HTTP router.
type Server struct {
	log           *slog.Logger
	mux           *chi.Mux
	mem           *memory.Store
	ledger        *task.Ledger
	router        *route.Router
	props         *policy.Proposals
	keys          *Keys
	bus           *bus.Bus
	db            *store.DB
	reg           *registry.Registry
	region        *region.Store
	expander      memory.QueryExpander
	defaultBudget task.Budget
	turnTokens    int      // per-turn context budget; 0 disables mode=turn
	inject        []string // session-start context components; empty = default
	version       string   // stamped via MountAgentCard; used in A2A cards

	aiEnabled, messagingEnabled bool
	authzMode                   string

	// clock stamps and ages the cross-namespace caches; tests replace it.
	clock     func() time.Time
	nsSums    *ttlCache[[]memory.NamespaceSummary] // behind /v1/namespaces and the overview
	overview  *ttlCache[*overviewData]             // behind /v1/overview
	brainSnap *ttlCache[brainSnapshot]             // behind /v1/brain/snapshot

	// delivery serializes concurrent context deliveries sharing one
	// delivery identity (see agent_handlers.go's deliveryMutex) so a
	// repeated event produces exactly one non-empty response and one
	// bookkeeping write.
	delivery *deliveryMutex

	// limits is the resolved (defaults-applied) request-limit config;
	// sendLimiter is the shared per-IP bucket for the write endpoints and
	// streams the per-subject+IP concurrent stream/await cap.
	limits      Limits
	sendLimiter *ipLimiter
	limiterMu   sync.Mutex
	limiters    []*ipLimiter
	closeOnce   sync.Once
	streams     *concurrencyLimiter
	ipStreams   *concurrencyLimiter
	// trustedProxies are the parsed http.trusted_proxies CIDRs; nil
	// (the default) means X-Forwarded-For is never trusted.
	trustedProxies []*net.IPNet

	// Unexported test hooks for A2A push delivery (production keeps nil/0/false).
	pushClient     *http.Client
	pushAllowLocal bool
	pushWorkers    int
	pushQueueSize  int

	// Ready reports readiness (DB reachable, registry loaded). Nil means
	// "ready" so the skeleton stays honest before P1 wires the store.
	Ready func() error
}

func New(log *slog.Logger, d Deps) *Server {
	s := &Server{
		log: log, mux: chi.NewRouter(),
		mem: d.Memory, ledger: d.Ledger, router: d.Router, props: d.Proposals,
		keys: d.Keys, bus: d.Bus, db: d.DB, reg: d.Reg, region: d.Region, expander: d.Expander,
		defaultBudget: d.DefaultBudget,
		turnTokens:    d.TurnContextTokens, inject: d.Inject,
		delivery:  newDeliveryMutex(),
		aiEnabled: d.AIEnabled, messagingEnabled: d.MessagingEnabled, authzMode: d.AuthzMode,
		clock: time.Now,
	}
	// Request limits: resolve defaults once, then build the shared
	// per-IP send bucket, the per-inbox stream cap and the per-IP
	// stream backstop, and the trusted-proxy CIDRs behind XFF handling.
	s.limits = d.Limits.withDefaults()
	s.sendLimiter = newSendLimiter(s.limits)
	s.limiters = append(s.limiters, s.sendLimiter)
	s.streams = newConcurrencyLimiter(s.limits.StreamLimit)
	s.ipStreams = newConcurrencyLimiter(s.limits.StreamIPLimit)
	s.trustedProxies = parseTrustedProxies(d.Limits.TrustedProxies)
	// The caches read s.clock lazily so a test can swap the clock after New.
	now := func() time.Time { return s.clock() }
	s.nsSums = newTTLCache[[]memory.NamespaceSummary](overviewTTL, now)
	s.overview = newTTLCache[*overviewData](overviewTTL, now)
	s.brainSnap = newTTLCache[brainSnapshot](overviewTTL, now)
	s.mux.Use(middleware.RequestID)
	s.mux.Use(middleware.Recoverer)
	// Body cap for every JSON endpoint, installed as router middleware so
	// it also covers the endpoints that never set their own MaxBytesReader.
	s.mux.Use(s.bodyLimit)
	s.mux.Get("/healthz", s.handleHealthz)
	s.mux.Get("/readyz", s.handleReadyz)
	s.mux.Route("/v1", func(v1 chi.Router) {
		v1.Use(s.authMiddleware)
		v1.Get("/session", s.handleSession)
		if s.mem != nil {
			v1.Get("/namespaces", s.handleNamespaceIndex)
			v1.Get("/overview", s.handleOverview)
		}
		if s.mem != nil || s.region != nil {
			v1.Route("/namespaces/{ns}", func(r chi.Router) {
				if s.mem != nil {
					r.Post("/memories", s.handleRemember)
					r.Get("/memories", s.handleRecall)
					r.Delete("/memories", s.handleForget)
					r.Get("/memories/search", s.handleSearch)
					r.Get("/memories/explore", s.handleExplore)
					r.Get("/memories/detail", s.handleDetail)
					r.Get("/memories/quality", s.handleQuality)
					r.Get("/keys", s.handleListKeys)
					r.Get("/events", s.handleMemoryEvents)
					r.Get("/tasks", s.handleTaskBoard)
					r.Post("/tasks/{id}/status", s.handleTaskStatus)
					r.Get("/profile", s.handleProfile)
					r.Get("/recent", s.handleRecent)
					r.Get("/diagnose", s.handleDiagnose)
				}
				if s.region != nil {
					// Agent messaging transport (M3): region store is
					// the durable inbox; the bus carries wake hints
					// only (lossy by design).
					r.Post("/members", s.handleRegisterMember)
					r.Get("/members", s.handleListMembers)
					r.Delete("/members/{agent}", s.handleRemoveMember)
					r.Post("/messages", s.handleSendMessage)
					r.Get("/messages", s.handleReadMessages)
					r.Get("/messages/log", s.handleMessageLog)
					r.Get("/handoffs", s.handleHandoffs)
					r.Get("/messages/count", s.handleCountMessages)
					r.Post("/messages/ack", s.handleAckMessages)
					r.Post("/messages/release", s.handleReleaseMessages)
					r.Get("/messages/events", s.handleMessageEvents)
					r.Get("/messages/stream", s.handleMessageStream)
					// Delivery diagnostics: latest bridge observation
					// per member; never delivery or ACK truth.
					r.Post("/messages/diagnostics", s.handleRecordMessageDiagnostic)
					r.Get("/messages/diagnostics", s.handleListMessageDiagnostics)
				}
			})
		}
		if s.mem != nil {
			v1.Group(func(ag chi.Router) {
				ag.Use(s.rateLimit(50, 100)) // hooks fire on every tool call
				ag.Post("/agent/hooks", s.handleAgentHook)
				ag.Get("/agent/context", s.handleAgentContext)
				ag.Get("/agent/namespace", s.handleAgentNamespace)
			})
		}
		if s.mem != nil {
			v1.Get("/brain/snapshot", s.handleBrainSnapshot)
			v1.Get("/brain/events", s.handleBrainEvents)
		}
		if s.ledger != nil && s.router != nil {
			v1.Route("/tasks", func(r chi.Router) {
				r.Post("/", s.handleSubmitTask)
				r.Get("/", s.handleListTasks)
				r.Get("/{id}", s.handleGetTask)
				r.Post("/{id}/cancel", s.handleCancelTask)
				r.Post("/{id}/requeue", s.handleRequeueTask)
				if s.props != nil {
					r.Get("/{id}/proposals", s.handleListTaskProposals)
				}
			})
			// A2A (Agent2Agent) JSON-RPC transport over the same ledger.
			v1.Post("/a2a", s.handleA2A)
			v1.Group(func(in chi.Router) {
				in.Use(s.rateLimit(20, 40)) // per-IP; webhooks retry, they must not grind us
				in.Post("/intake/webhook", s.handleIntakeWebhook)
			})
		}
		if s.props != nil {
			v1.Patch("/proposals/{id}", s.handlePatchProposal)
			v1.Post("/proposals/{id}/corrections", s.handleProposalCorrection)
			v1.Get("/proposals", s.handleListProposals)
		}
		if s.reg != nil {
			v1.Get("/agents", s.handleListAgents)
			v1.Get("/agents/cards", s.handleAgentCardList)   // A2A discovery
			v1.Get("/agents/{name}/card", s.handleAgentCard) // A2A Agent Card
		}
		if s.db != nil {
			v1.Get("/costs", s.handleCosts)
		}
	})
	return s
}

// Router exposes the http.Handler for the std http.Server in cmd.
func (s *Server) Router() http.Handler { return s.mux }

// Close releases background resources (such as rate-limiter sweepers) held by
// the Server. Safe to call more than once.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.limiterMu.Lock()
		lims := append([]*ipLimiter(nil), s.limiters...)
		s.limiterMu.Unlock()
		for _, l := range lims {
			l.stop()
		}
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// handleSession is GET /v1/session: the console's sign-in probe. It sits
// behind authMiddleware and touches no store, so it answers 401 for a
// bad key and 200 otherwise without waiting on any read model.
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	authz := s.authzMode
	if authz == "" {
		authz = "off"
	}
	writeJSON(w, http.StatusOK, map[string]string{"subject": verifiedSubject(r), "authz": authz, "version": s.version})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if s.Ready != nil {
		if err := s.Ready(); err != nil {
			s.log.Warn("readyz failing", "err", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"not ready"}`))
			return
		}
	}
	_, _ = w.Write([]byte(`{"status":"ready"}`))
}

// MountMCP exposes the MCP streamable-HTTP endpoint at /mcp behind the
// same bearer auth as /v1, plus the A02 namespace gate: every tool,
// resource and subscription call reauthorizes its final resolved
// namespace against the verified key's subject (see authz_boundary.go).
func (s *Server) MountMCP(h http.Handler) {
	s.mux.With(s.authMiddleware, s.mcpAuthz).Handle("/mcp", h)
}
