package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/authz"
	"github.com/hypervisor-io/punk-records/internal/bus"
	"github.com/hypervisor-io/punk-records/internal/region"
	"github.com/hypervisor-io/punk-records/internal/store"
)

// messagingRig wires the messaging surface with no auth (unit tests):
// region store plus the in-process bus the SSE stream hints from.
type messagingRig struct {
	s      *Server
	region *region.Store
	bus    *bus.Bus
}

func messagingServer(t *testing.T) *messagingRig {
	t.Helper()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "msg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	clk := time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clk = clk.Add(time.Millisecond)
		return clk
	}
	rig := &messagingRig{region: region.New(db, now), bus: bus.New()}
	rig.s = New(testLogger(), Deps{Region: rig.region, Bus: rig.bus})
	return rig
}

func (g *messagingRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	rec := httptest.NewRecorder()
	g.s.Router().ServeHTTP(rec, req)
	return rec
}

func (g *messagingRig) register(t *testing.T, ns, agent string) {
	t.Helper()
	rec := g.do(t, http.MethodPost, "/v1/namespaces/"+ns+"/members", `{"agent":"`+agent+`","role":"test"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register %s@%s = %d: %s", agent, ns, rec.Code, rec.Body)
	}
}

// openMessagingStream starts an SSE request against any Server and
// reuses the A02 stream drain helpers (same package).
func openMessagingStream(t *testing.T, s *Server, path, token string) *streamHandle {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	pr, pw := io.Pipe()
	rec := &streamRecorder{ResponseRecorder: httptest.NewRecorder(), w: pw}
	done := make(chan struct{})
	go func() {
		s.Router().ServeHTTP(rec, req)
		_ = pw.Close()
		close(done)
	}()
	h := &streamHandle{frames: make(chan sseFrame, 64), cancel: cancel, done: done}
	go func() {
		defer close(h.frames)
		r := bufio.NewReader(pr)
		for {
			ev, data, err := readFrameOrEOF(r)
			h.frames <- sseFrame{event: ev, data: data, err: err}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return h
}

func TestMessagingMembersRegisterAndList(t *testing.T) {
	g := messagingServer(t)

	rec := g.do(t, http.MethodPost, "/v1/namespaces/ns-x/members", `{"agent":"alice","role":"worker"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Namespace string `json:"namespace"`
		Agent     string `json:"agent"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Namespace != "ns-x" || out.Agent != "alice" || out.Status != "registered" {
		t.Fatalf("register body = %+v", out)
	}

	// Registration is idempotent (re-join updates role).
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/members", `{"agent":"alice","role":"worker2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-register = %d: %s", rec.Code, rec.Body)
	}
	// Background hook/plugin re-registration with preserve_role keeps worker2 intact.
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/members", `{"agent":"alice","role":"claude-code session /mnt/micron/handsfree","preserve_role":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preserve_role re-register = %d: %s", rec.Code, rec.Body)
	}
	if members, err := g.s.region.Members(context.Background(), "ns-x"); err != nil || len(members) != 1 || members[0].Role != "worker2" {
		t.Fatalf("preserve_role overwrote role: %+v %v", members, err)
	}

	rec = g.do(t, http.MethodGet, "/v1/namespaces/ns-x/members", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("members = %d: %s", rec.Code, rec.Body)
	}
	var list struct {
		Members []region.Member `json:"members"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Members) != 1 || list.Members[0].Agent != "alice" {
		t.Fatalf("members = %+v", list.Members)
	}

	// Validation: agent is required.
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/members", `{"role":"x"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("register without agent = %d, want 400: %s", rec.Code, rec.Body)
	}
}

// TestMessagingDeleteMember covers the happy path and the not-found case.
// The agent address contains a colon (a real opencode session address),
// so the {agent} path segment must come through DELETE-decoded, not
// truncated at the colon.
func TestMessagingDeleteMember(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "opencode:ses_x")

	rec := g.do(t, http.MethodDelete, "/v1/namespaces/ns-x/members/opencode:ses_x", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Namespace string `json:"namespace"`
		Agent     string `json:"agent"`
		Removed   bool   `json:"removed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Namespace != "ns-x" || out.Agent != "opencode:ses_x" || !out.Removed {
		t.Fatalf("delete body = %+v", out)
	}

	members, err := g.region.Members(context.Background(), "ns-x")
	if err != nil || len(members) != 0 {
		t.Fatalf("member not removed: %v %v", members, err)
	}

	// Deleting again: no such member, 404 in the same {"error":...} shape
	// as every other messaging error.
	rec = g.do(t, http.MethodDelete, "/v1/namespaces/ns-x/members/opencode:ses_x", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete again = %d, want 404: %s", rec.Code, rec.Body)
	}
	var errBody struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody.Error == "" {
		t.Fatalf("404 body = %s (%v)", rec.Body, err)
	}
}

// TestMessagingDeleteListeningMember: a member holding an open inbox
// stream is protected from deletion unless the caller passes force=1.
func TestMessagingDeleteListeningMember(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "opencode:s1")

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-x/messages/events?agent=opencode:s1", "")
	if _, ok := h.nextFrame(3 * time.Second); !ok {
		t.Fatal("no initial hint")
	}

	rec := g.do(t, http.MethodDelete, "/v1/namespaces/ns-x/members/opencode:s1", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete listening member = %d, want 409: %s", rec.Code, rec.Body)
	}
	var errBody struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if errBody.Error != "member is listening; stop its stream or pass force=1" {
		t.Fatalf("409 error = %q", errBody.Error)
	}

	// force=1 bypasses the listening guard.
	rec = g.do(t, http.MethodDelete, "/v1/namespaces/ns-x/members/opencode:s1?force=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("forced delete = %d: %s", rec.Code, rec.Body)
	}

	h.cancel()
	if _, closed := h.closedWithin(3 * time.Second); !closed {
		t.Fatal("stream did not close after cancel")
	}
}

func TestMessagingSendReadAckRoundtrip(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "alice")
	g.register(t, "ns-x", "bob")

	rec := g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages",
		`{"sender":"alice","recipient":"bob","body":"hi bob","idempotency_key":"k1"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	var msg region.Message
	if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.ID == "" || msg.Namespace != "ns-x" || msg.Sender != "alice" || msg.Recipient != "bob" ||
		msg.Body != "hi bob" || msg.CreatedAt == "" || msg.AckedAt != "" {
		t.Fatalf("message = %+v", msg)
	}

	// Threaded reply referencing the first message.
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages",
		fmt.Sprintf(`{"sender":"bob","recipient":"alice","body":"re: hi","reply_to":%q}`, msg.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("reply = %d: %s", rec.Code, rec.Body)
	}

	// Idempotent retry: same key + same payload returns the stored
	// message, no duplicate.
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages",
		`{"sender":"alice","recipient":"bob","body":"hi bob","idempotency_key":"k1"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("retry send = %d: %s", rec.Code, rec.Body)
	}
	var dup region.Message
	if err := json.Unmarshal(rec.Body.Bytes(), &dup); err != nil {
		t.Fatal(err)
	}
	if dup.ID != msg.ID {
		t.Fatalf("idempotent retry got id %q, want %q", dup.ID, msg.ID)
	}

	// Conflicting reuse of the key with a different payload: 409.
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages",
		`{"sender":"alice","recipient":"bob","body":"DIFFERENT","idempotency_key":"k1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflicting idempotency key = %d, want 409: %s", rec.Code, rec.Body)
	}

	read := func(agent string) []region.Message {
		t.Helper()
		rec := g.do(t, http.MethodGet, "/v1/namespaces/ns-x/messages?agent="+agent, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("read %s = %d: %s", agent, rec.Code, rec.Body)
		}
		var out struct {
			Messages []region.Message `json:"messages"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Messages
	}

	msgs := read("bob")
	if len(msgs) != 1 || msgs[0].ID != msg.ID {
		t.Fatalf("bob unread = %+v", msgs)
	}
	if got := read("alice"); len(got) != 1 {
		t.Fatalf("alice unread = %+v, want the reply", got)
	}

	// Read never acknowledges: bob's message is still there.
	if got := read("bob"); len(got) != 1 {
		t.Fatalf("read acknowledged: %+v", got)
	}

	// ACK only the supplied id, idempotently.
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages/ack",
		fmt.Sprintf(`{"agent":"bob","ids":[%q]}`, msg.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("ack = %d: %s", rec.Code, rec.Body)
	}
	var ackOut struct {
		Acked int64 `json:"acked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ackOut); err != nil {
		t.Fatal(err)
	}
	if ackOut.Acked != 1 {
		t.Fatalf("acked = %d, want 1", ackOut.Acked)
	}
	if got := read("bob"); len(got) != 0 {
		t.Fatalf("acked message still unread: %+v", got)
	}
	rec = g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages/ack",
		fmt.Sprintf(`{"agent":"bob","ids":[%q]}`, msg.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("re-ack = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ackOut); err != nil {
		t.Fatal(err)
	}
	if ackOut.Acked != 0 {
		t.Fatalf("re-ack = %d, want 0 (idempotent)", ackOut.Acked)
	}
}

func TestMessagingNamespaceIsolation(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-a", "alice")
	g.register(t, "ns-a", "bob")
	g.register(t, "ns-b", "alice")
	g.register(t, "ns-b", "bob")

	rec := g.do(t, http.MethodPost, "/v1/namespaces/ns-a/messages",
		`{"sender":"alice","recipient":"bob","body":"for ns-a only"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	rec = g.do(t, http.MethodGet, "/v1/namespaces/ns-b/messages?agent=bob", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read ns-b = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "for ns-a only") {
		t.Fatalf("ns-a message leaked into ns-b: %s", rec.Body)
	}
}

func TestMessagingValidation(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "alice")
	g.register(t, "ns-x", "bob")

	cases := []struct {
		name   string
		method string
		path   string
		body   string
		want   []int
	}{
		{"missing_recipient", http.MethodPost, "/v1/namespaces/ns-x/messages", `{"sender":"alice","body":"x"}`, []int{http.StatusBadRequest}},
		{"unregistered_recipient", http.MethodPost, "/v1/namespaces/ns-x/messages", `{"sender":"alice","recipient":"carol","body":"x"}`, []int{http.StatusBadRequest, http.StatusNotFound}},
		{"unregistered_sender", http.MethodPost, "/v1/namespaces/ns-x/messages", `{"sender":"carol","recipient":"bob","body":"x"}`, []int{http.StatusBadRequest, http.StatusNotFound}},
		{"oversize_body", http.MethodPost, "/v1/namespaces/ns-x/messages", `{"sender":"alice","recipient":"bob","body":"` + strings.Repeat("x", 16*1024+1) + `"}`, []int{http.StatusBadRequest}},
		{"reply_to_missing", http.MethodPost, "/v1/namespaces/ns-x/messages", `{"sender":"alice","recipient":"bob","body":"x","reply_to":"no-such-id"}`, []int{http.StatusBadRequest, http.StatusNotFound}},
		{"body_namespace_mismatch", http.MethodPost, "/v1/namespaces/ns-x/messages", `{"namespace":"ns-y","sender":"alice","recipient":"bob","body":"x"}`, []int{http.StatusBadRequest}},
		{"read_missing_agent", http.MethodGet, "/v1/namespaces/ns-x/messages", "", []int{http.StatusBadRequest}},
		{"ack_missing_agent", http.MethodPost, "/v1/namespaces/ns-x/messages/ack", `{"ids":["m1"]}`, []int{http.StatusBadRequest}},
		{"ack_too_many_ids", http.MethodPost, "/v1/namespaces/ns-x/messages/ack", `{"agent":"bob","ids":[` + strings.Repeat(`"x",`, 100) + `"x"]}`, []int{http.StatusBadRequest}},
		{"events_missing_agent", http.MethodGet, "/v1/namespaces/ns-x/messages/events", "", []int{http.StatusBadRequest}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := g.do(t, tc.method, tc.path, tc.body)
			for _, want := range tc.want {
				if rec.Code == want {
					return
				}
			}
			t.Fatalf("%s %s = %d, want one of %v: %s", tc.method, tc.path, rec.Code, tc.want, rec.Body)
		})
	}

	// Limit is bounded, not an error: a huge limit clamps.
	rec := g.do(t, http.MethodGet, "/v1/namespaces/ns-x/messages?agent=bob&limit=99999", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read with huge limit = %d: %s", rec.Code, rec.Body)
	}
}

// TestMessagingSenderDefault: an explicit sender is the contract, but an
// empty sender resolves to the verified credential subject (the same
// identity default the MCP tools apply).
func TestMessagingSenderDefault(t *testing.T) {
	g := authzBoundaryServer(t, true)
	ctx := context.Background()
	if err := g.region.Register(ctx, "ns-a", "alice", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.region.Register(ctx, "ns-a", "bob", ""); err != nil {
		t.Fatal(err)
	}
	rec := g.do(t, http.MethodPost, "/v1/namespaces/ns-a/messages", `{"recipient":"bob","body":"no sender field"}`, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	var msg region.Message
	if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Sender != "alice" {
		t.Fatalf("sender = %q, want verified subject alice", msg.Sender)
	}
}

func TestMessageEventsInitialHintAndBusWake(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "alice")
	g.register(t, "ns-x", "bob")

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-x/messages/events?agent=bob", "")
	f, ok := h.nextFrame(3 * time.Second)
	if !ok || f.event != "inbox" {
		t.Fatalf("initial hint = %+v (ok=%v), want inbox", f, ok)
	}
	if !strings.Contains(f.data, `"agent":"bob"`) {
		t.Fatalf("initial hint data = %q", f.data)
	}

	// A send through the HTTP surface publishes the bus hint AFTER the
	// durable write; the stream wakes without any model polling.
	rec := g.do(t, http.MethodPost, "/v1/namespaces/ns-x/messages",
		`{"sender":"alice","recipient":"bob","body":"secret body never broadcast"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	f, ok = h.nextFrame(3 * time.Second)
	if !ok || f.event != "inbox" {
		t.Fatalf("bus hint = %+v (ok=%v), want inbox", f, ok)
	}
	if strings.Contains(f.data, "secret body never broadcast") {
		t.Fatalf("message body leaked onto the hint stream: %q", f.data)
	}
}

// TestMessageEventsReconciliation: the bus is lossy by design, so the
// stream rechecks durable storage on a bounded timer; a message written
// without a bus event (here: direct Store.SendMessage, bypassing the
// publishing surface) still produces a hint.
func TestMessageEventsReconciliation(t *testing.T) {
	old := messageReconcile
	messageReconcile = 30 * time.Millisecond
	t.Cleanup(func() { messageReconcile = old })

	g := messagingServer(t)
	g.register(t, "ns-x", "alice")
	g.register(t, "ns-x", "bob")

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-x/messages/events?agent=bob", "")
	if f, ok := h.nextFrame(3 * time.Second); !ok || f.event != "inbox" {
		t.Fatalf("initial hint = %+v (ok=%v)", f, ok)
	}

	if _, err := g.region.SendMessage(context.Background(), region.MessageInput{
		Namespace: "ns-x", Sender: "alice", Recipient: "bob", Body: "durable only",
	}); err != nil {
		t.Fatal(err)
	}
	f, ok := h.nextFrame(3 * time.Second)
	if !ok || f.event != "inbox" {
		t.Fatalf("reconciliation hint = %+v (ok=%v), want inbox", f, ok)
	}
}

// TestMessageEventsGrantRevocation: a revoked namespace grant stops
// delivery mid-stream; the next delivery attempt closes the stream
// instead of notifying.
func TestMessageEventsGrantRevocation(t *testing.T) {
	g := authzBoundaryServer(t, true)
	ctx := context.Background()
	if err := g.region.Register(ctx, "ns-a", "alice", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.region.Register(ctx, "ns-a", "bob", ""); err != nil {
		t.Fatal(err)
	}

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-a/messages/events?agent=bob", g.token)
	if f, ok := h.nextFrame(3 * time.Second); !ok || f.event != "inbox" {
		t.Fatalf("initial hint = %+v (ok=%v)", f, ok)
	}
	if err := g.az.Revoke(ctx, "alice", "ns-a", authz.OpRead); err != nil {
		t.Fatal(err)
	}
	g.bus.Publish(bus.Event{Kind: region.MessageEventKind, Key: region.MessageEventKey("ns-a", "bob")})
	f, closed := h.closedWithin(3 * time.Second)
	if !closed {
		t.Fatalf("stream not closed after grant revocation (frame %+v)", f)
	}
	if f.err != io.EOF {
		t.Fatalf("stream ended with err = %v, want io.EOF (server-side close)", f.err)
	}
}

// TestMessageEventsKeyRevocationOnKeepalive: a revoked API key on an
// idle stream is caught by the keepalive tick, which revalidates the
// credential and ends the stream.
func TestMessageEventsKeyRevocationOnKeepalive(t *testing.T) {
	old := messageKeepalive
	messageKeepalive = 50 * time.Millisecond
	t.Cleanup(func() { messageKeepalive = old })

	g := authzBoundaryServer(t, true)
	ctx := context.Background()
	if err := g.region.Register(ctx, "ns-a", "bob", ""); err != nil {
		t.Fatal(err)
	}

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-a/messages/events?agent=bob", g.token)
	if f, ok := h.nextFrame(3 * time.Second); !ok || f.event != "inbox" {
		t.Fatalf("initial hint = %+v (ok=%v)", f, ok)
	}
	if err := g.keys.Revoke(ctx, "alice-key"); err != nil {
		t.Fatal(err)
	}
	f, closed := h.closedWithin(3 * time.Second)
	if !closed {
		t.Fatalf("stream not closed after key revocation on an idle stream (frame %+v)", f)
	}
	if f.err != io.EOF {
		t.Fatalf("stream ended with err = %v, want io.EOF (server-side close)", f.err)
	}
}

// TestMessageEventsCancellation: client disconnect ends the handler
// (no leaked goroutine spinning on the bus channel).
func TestMessageEventsCancellation(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "bob")

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-x/messages/events?agent=bob", "")
	if f, ok := h.nextFrame(3 * time.Second); !ok || f.event != "inbox" {
		t.Fatalf("initial hint = %+v (ok=%v)", f, ok)
	}
	h.cancel()
	select {
	case <-h.done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler still running after client cancel")
	}
}

// TestMessageEventsMarksListening: an open inbox stream is what member
// discovery reports as listening, and it is released with the stream. A
// plain read counts as a sighting (last_seen_at moves) without listening.
func TestMessageEventsMarksListening(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-x", "opencode:s1")
	g.register(t, "ns-x", "claude-code:s2")

	members := func() map[string]region.MemberStatus {
		rec := g.do(t, http.MethodGet, "/v1/namespaces/ns-x/members", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("members = %d: %s", rec.Code, rec.Body)
		}
		var list struct {
			Members []region.MemberStatus `json:"members"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		out := map[string]region.MemberStatus{}
		for _, m := range list.Members {
			out[m.Agent] = m
		}
		return out
	}
	if m := members(); m["opencode:s1"].Listening || m["claude-code:s2"].Listening {
		t.Fatalf("nothing streaming, want no listener: %+v", m)
	}

	h := openMessagingStream(t, g.s, "/v1/namespaces/ns-x/messages/events?agent=opencode:s1", "")
	if _, ok := h.nextFrame(3 * time.Second); !ok {
		t.Fatal("no initial hint")
	}
	m := members()
	if !m["opencode:s1"].Listening || m["claude-code:s2"].Listening {
		t.Fatalf("stream open, want only opencode:s1 listening: %+v", m)
	}

	seenBefore := m["claude-code:s2"].LastSeenAt
	rec := g.do(t, http.MethodGet, "/v1/namespaces/ns-x/messages?agent=claude-code:s2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read = %d: %s", rec.Code, rec.Body)
	}
	m = members()
	if m["claude-code:s2"].Listening || m["claude-code:s2"].LastSeenAt <= seenBefore {
		t.Fatalf("read should touch last_seen without listening: before=%q now=%+v", seenBefore, m["claude-code:s2"])
	}

	h.cancel()
	if _, closed := h.closedWithin(3 * time.Second); !closed {
		t.Fatal("stream did not close after cancel")
	}
	if m := members(); m["opencode:s1"].Listening {
		t.Fatalf("stream closed, want released: %+v", m["opencode:s1"])
	}
}

func TestMessageLogShapeAndFilter(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-log", "alice")
	g.register(t, "ns-log", "bob")
	g.register(t, "ns-log", "carol")

	sendMsg := func(sender, recipient, body string) {
		rec := g.do(t, http.MethodPost, "/v1/namespaces/ns-log/messages",
			fmt.Sprintf(`{"sender":%q,"recipient":%q,"body":%q}`, sender, recipient, body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("send %s->%s = %d: %s", sender, recipient, rec.Code, rec.Body)
		}
	}
	sendMsg("alice", "bob", "one")
	sendMsg("bob", "alice", "two")
	sendMsg("alice", "carol", "three")

	rec := g.do(t, http.MethodGet, "/v1/namespaces/ns-log/messages/log", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("log = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Messages   []region.Message `json:"messages"`
		NextBefore int64            `json:"next_before"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) != 3 {
		t.Fatalf("messages len = %d, want 3: %+v", len(out.Messages), out.Messages)
	}
	if out.Messages[0].Body != "three" || out.Messages[2].Body != "one" {
		t.Fatalf("not newest first: %+v", out.Messages)
	}
	if out.NextBefore != out.Messages[len(out.Messages)-1].Seq {
		t.Fatalf("next_before = %d, want seq of last row %d", out.NextBefore, out.Messages[len(out.Messages)-1].Seq)
	}

	// agent filter matches either side
	rec = g.do(t, http.MethodGet, "/v1/namespaces/ns-log/messages/log?agent=carol", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered log = %d: %s", rec.Code, rec.Body)
	}
	var filtered struct {
		Messages []region.Message `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Messages) != 1 || filtered.Messages[0].Body != "three" {
		t.Fatalf("agent filter = %+v, want only the carol message", filtered.Messages)
	}

	// limit is honoured
	rec = g.do(t, http.MethodGet, "/v1/namespaces/ns-log/messages/log?limit=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("limited log = %d: %s", rec.Code, rec.Body)
	}
	var limited struct {
		Messages []region.Message `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &limited); err != nil {
		t.Fatal(err)
	}
	if len(limited.Messages) != 1 || limited.Messages[0].Body != "three" {
		t.Fatalf("limit=1 = %+v, want just the newest message", limited.Messages)
	}
}

func TestMessageLogEmptyNamespaceReturnsEmptyList(t *testing.T) {
	g := messagingServer(t)
	g.register(t, "ns-log-empty", "alice")

	rec := g.do(t, http.MethodGet, "/v1/namespaces/ns-log-empty/messages/log", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("log = %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"messages":null`) {
		t.Fatalf("messages must be [] not null: %s", rec.Body)
	}
	var out struct {
		Messages   []region.Message `json:"messages"`
		NextBefore int64            `json:"next_before"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Messages == nil || len(out.Messages) != 0 {
		t.Fatalf("messages = %#v, want empty non-nil slice", out.Messages)
	}
	if out.NextBefore != 0 {
		t.Fatalf("next_before = %d, want 0 for an empty log", out.NextBefore)
	}
}
