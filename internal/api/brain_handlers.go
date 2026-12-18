package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hypervisor-io/punk-records/internal/authz"
	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
	"github.com/hypervisor-io/punk-records/internal/store"
)

// brainNamespace is one region of the brain view: a namespace with the
// counts, people, and leases the page needs to draw and label it.
type brainNamespace struct {
	Name         string            `json:"name"`
	Facts        int               `json:"facts"`
	Observations int               `json:"observations"`
	Models       int               `json:"models"`
	Members      []region.Member   `json:"members"`
	Claims       []region.Claim    `json:"claims"`
	Tasks        memory.TaskCounts `json:"tasks"`
	Writes5m     int               `json:"writes_5m"`
	LastWriteAt  string            `json:"last_write_at"`
}

// brainSnapshot is the whole-server state the brain page loads once and
// then keeps current from the event stream.
type brainSnapshot struct {
	Version    string           `json:"version"`
	Now        string           `json:"now"`
	Namespaces []brainNamespace `json:"namespaces"`
}

// brainActivityWindow is the "recent writes" window reported per
// namespace; the page seeds its glow from it.
const brainActivityWindow = 5 * time.Minute

func (s *Server) snapshotDB() *store.DB {
	if s.db != nil {
		return s.db
	}
	if s.region != nil {
		return s.region.DB()
	}
	return nil
}

func (s *Server) buildBrainSnapshot(ctx context.Context, subject string) (brainSnapshot, error) {
	snap, err := s.brainSnap.get(ctx, s.computeBrainSnapshot)
	if err != nil {
		return brainSnapshot{}, err
	}
	// A02: aggregate surface. Every region is checked separately against the
	// verified subject's read grants; unreadable regions are omitted rather than
	// cached per-subject or denied wholesale.
	filtered := brainSnapshot{
		Version:    snap.Version,
		Now:        snap.Now,
		Namespaces: make([]brainNamespace, 0, len(snap.Namespaces)),
	}
	for _, n := range snap.Namespaces {
		if !s.allowNS(ctx, subject, n.Name, authz.OpRead) {
			continue
		}
		filtered.Namespaces = append(filtered.Namespaces, n)
	}
	return filtered, nil
}

func (s *Server) computeBrainSnapshot(ctx context.Context) (brainSnapshot, error) {
	now := time.Now().UTC()
	snap := brainSnapshot{Version: s.version, Now: now.Format(time.RFC3339), Namespaces: []brainNamespace{}}
	db := s.snapshotDB()
	if db == nil {
		return s.computeBrainSnapshotFallback(ctx, now)
	}
	reader := db.Reader()

	// 1. Namespaces + write activity (5m window and unwindowed last write) in one grouped query.
	actRows, err := reader.QueryContext(ctx, db.Rebind(`
		SELECT n.name,
		       COALESCE(SUM(CASE WHEN m.created_at > $1 THEN 1 ELSE 0 END), 0) AS writes_5m,
		       MAX(m.created_at) AS last_write
		FROM namespaces n
		LEFT JOIN memories m ON m.namespace_id = n.id
		GROUP BY n.name
		ORDER BY n.name`),
		store.TimeToDB(now.Add(-brainActivityWindow)))
	if err != nil {
		return snap, err
	}
	defer actRows.Close()
	byNS := map[string]*brainNamespace{}
	order := []string{}
	for actRows.Next() {
		var name string
		var writes5m int
		var last sql.NullString
		if err := actRows.Scan(&name, &writes5m, &last); err != nil {
			return snap, err
		}
		n := &brainNamespace{
			Name:     name,
			Writes5m: writes5m,
			Members:  []region.Member{},
			Claims:   []region.Claim{},
		}
		if last.Valid && last.String != "" {
			if t, err := store.TimeFromDB(last.String); err == nil && !t.IsZero() {
				n.LastWriteAt = t.UTC().Format(time.RFC3339)
			}
		}
		byNS[name] = n
		order = append(order, name)
	}
	if err := actRows.Err(); err != nil {
		return snap, err
	}

	// 2. Live fact / observation / mental-model counts across all namespaces in one grouped query.
	profRows, err := reader.QueryContext(ctx, db.Rebind(`
		SELECT n.name,
		       COUNT(*) AS facts,
		       COALESCE(SUM(CASE WHEN m.key LIKE '/observations/%' THEN 1 ELSE 0 END), 0) AS observations,
		       COALESCE(SUM(CASE WHEN m.key LIKE '/mental-models/%' THEN 1 ELSE 0 END), 0) AS models
		FROM memories m
		JOIN namespaces n ON n.id = m.namespace_id
		JOIN (
		    SELECT namespace_id, key, MAX(created_at) AS mc
		    FROM memories
		    GROUP BY namespace_id, key
		) latest ON latest.namespace_id = m.namespace_id
		        AND latest.key = m.key
		        AND latest.mc = m.created_at
		WHERE m.action <> 'tombstone'
		  AND (m.expiration_date IS NULL OR m.expiration_date > $1)
		GROUP BY n.name`),
		store.TimeToDB(now))
	if err != nil {
		return snap, err
	}
	defer profRows.Close()
	for profRows.Next() {
		var name string
		var facts, obs, models int
		if err := profRows.Scan(&name, &facts, &obs, &models); err != nil {
			return snap, err
		}
		if n := byNS[name]; n != nil {
			n.Facts, n.Observations, n.Models = facts, obs, models
		}
	}
	if err := profRows.Err(); err != nil {
		return snap, err
	}

	// 3. Task state counts across all namespaces in one grouped query (reusing overview.go's helper).
	if states, err := s.mem.NamespaceTaskStates(ctx); err == nil {
		for name, st := range states {
			if n := byNS[name]; n != nil {
				n.Tasks = memory.TaskCounts{
					Total:   st.Total(),
					Done:    st.Done,
					Blocked: st.Blocked,
					Pending: st.Total() - st.Done - st.Blocked,
				}
			}
		}
	}

	// 4 & 5. Region members and live work claims across all namespaces in two grouped queries.
	if s.region != nil {
		if mRows, err := reader.QueryContext(ctx,
			`SELECT namespace, agent, role, joined_at, COALESCE(last_seen_at, '') FROM region_members ORDER BY namespace, agent`); err == nil {
			for mRows.Next() {
				var m region.Member
				if scanErr := mRows.Scan(&m.Namespace, &m.Agent, &m.Role, &m.JoinedAt, &m.LastSeenAt); scanErr == nil {
					if n := byNS[m.Namespace]; n != nil {
						n.Members = append(n.Members, m)
					}
				}
			}
			_ = mRows.Close()
		}
		if cRows, err := reader.QueryContext(ctx, db.Rebind(
			`SELECT namespace, key, holder, claimed_at, expires_at FROM work_claims WHERE released_at IS NULL AND expires_at > $1 ORDER BY namespace, key`),
			store.TimeToDB(now)); err == nil {
			for cRows.Next() {
				var c region.Claim
				if scanErr := cRows.Scan(&c.Namespace, &c.Key, &c.Holder, &c.ClaimedAt, &c.ExpiresAt); scanErr == nil {
					if n := byNS[c.Namespace]; n != nil {
						n.Claims = append(n.Claims, c)
					}
				}
			}
			_ = cRows.Close()
		}
	}

	for _, name := range order {
		snap.Namespaces = append(snap.Namespaces, *byNS[name])
	}
	sortBrainNamespaces(snap.Namespaces)
	return snap, nil
}

func (s *Server) computeBrainSnapshotFallback(ctx context.Context, now time.Time) (brainSnapshot, error) {
	snap := brainSnapshot{Version: s.version, Now: now.Format(time.RFC3339), Namespaces: []brainNamespace{}}
	names, err := s.mem.Namespaces(ctx)
	if err != nil {
		return snap, err
	}
	for _, name := range names {
		n := brainNamespace{Name: name, Members: []region.Member{}, Claims: []region.Claim{}}
		if p, err := s.mem.Profile(ctx, name); err == nil && p != nil {
			n.Facts, n.Observations, n.Models = p.Facts, p.Observations, p.Models
		}
		if writes, last, err := s.mem.WriteActivity(ctx, name, now.Add(-brainActivityWindow)); err == nil {
			n.Writes5m = writes
			if last.IsZero() {
				_, last, _ = s.mem.WriteActivity(ctx, name, time.Time{})
			}
			if !last.IsZero() {
				n.LastWriteAt = last.UTC().Format(time.RFC3339)
			}
		}
		if tc, err := s.mem.TaskCounts(ctx, name); err == nil {
			n.Tasks = tc
		}
		if s.region != nil {
			if m, err := s.region.Members(ctx, name); err == nil && m != nil {
				n.Members = m
			}
			if c, err := s.region.ListClaims(ctx, name); err == nil && c != nil {
				n.Claims = c
			}
		}
		snap.Namespaces = append(snap.Namespaces, n)
	}
	sortBrainNamespaces(snap.Namespaces)
	return snap, nil
}

func sortBrainNamespaces(nss []brainNamespace) {
	sort.SliceStable(nss, func(i, j int) bool {
		a, b := nss[i], nss[j]
		if a.LastWriteAt != b.LastWriteAt {
			return a.LastWriteAt > b.LastWriteAt // RFC3339 sorts lexically; "" (never) sinks
		}
		return a.Name < b.Name
	})
}

func (s *Server) handleBrainSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := s.buildBrainSnapshot(r.Context(), verifiedSubject(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

// brainEvent is the wire envelope for one bus event on /v1/brain/events.
// Namespace and Key come from the bus key "ns:/key"; ledger task ids have
// no namespace and pass through as Key.
type brainEvent struct {
	TS        string            `json:"ts"`
	Kind      string            `json:"kind"`
	Namespace string            `json:"namespace"`
	Key       string            `json:"key"`
	Data      map[string]string `json:"data"`
}

// splitBusKey splits "ns:/key" at the first colon. Memory keys start with
// "/" so a namespace never contains one; a key with no colon is a ledger
// task id and has no namespace.
func splitBusKey(key string) (string, string) {
	i := strings.IndexByte(key, ':')
	if i < 0 {
		return "", key
	}
	return key[:i], key[i+1:]
}

// brainKeepalive is how often an SSE comment is written on an idle
// stream so proxies and browsers do not close it. A var (not a const) so
// tests can shorten it instead of waiting out the real interval.
var brainKeepalive = 15 * time.Second

func (s *Server) handleBrainEvents(w http.ResponseWriter, r *http.Request) {
	slots, ok := s.acquireStream(r, "", "brain-events")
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
	events, cancel := s.bus.Subscribe()
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	write := func(name string, v any) bool {
		raw, err := json.Marshal(v)
		if err != nil {
			return true
		}
		if _, err := w.Write([]byte("event: " + name + "\ndata: " + string(raw) + "\n\n")); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	if !write("hello", map[string]string{"version": s.version, "now": time.Now().UTC().Format(time.RFC3339)}) {
		return
	}

	tick := time.NewTicker(brainKeepalive)
	defer tick.Stop()
	subject := verifiedSubject(r)
	keyID := verifiedKeyID(r)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			// A02: the credential is otherwise only rechecked when an
			// event arrives, so a revoked key on an idle stream would
			// keep it open indefinitely; revalidate on every keepalive
			// tick too and end the stream once it fails.
			if !s.credentialActive(r.Context(), keyID) {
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
			ns, key := splitBusKey(e.Key)
			// A02: aggregate stream. A credential revoked mid-stream
			// ends the stream. Namespace-less events (the task ledger,
			// matching /v1/tasks and the global MCP task tools) stay
			// global; a namespaced event is delivered only while the
			// stream's verified subject may read that namespace,
			// rechecked at every delivery so a revoked grant stops
			// subsequent events without closing the stream.
			if !s.credentialActive(r.Context(), keyID) {
				return
			}
			if ns != "" && !s.allowNS(r.Context(), subject, ns, authz.OpRead) {
				continue
			}
			ev := brainEvent{TS: time.Now().UTC().Format(time.RFC3339), Kind: e.Kind, Namespace: ns, Key: key, Data: e.Data}
			if ev.Data == nil {
				ev.Data = map[string]string{}
			}
			if !write(e.Kind, ev) {
				return
			}
		}
	}
}
