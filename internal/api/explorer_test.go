package api

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
)

func readConsole(t *testing.T, s *Server, path string, target any) {
	t.Helper()
	r := do(t, s, "GET", "/v1/namespaces/demo/"+path, "")
	if r.Code != 200 {
		t.Fatalf("%s status %d %s", path, r.Code, r.Body)
	}
	if err := json.Unmarshal(r.Body.Bytes(), target); err != nil {
		t.Fatal(err)
	}
}

func TestExplorerSessionsFilteredBeforePaging(t *testing.T) {
	s := testServer(t)
	write := func(k, b string) {
		if _, err := s.mem.Write(t.Context(), memory.WriteInput{Namespace: "demo", Key: k, Body: b}); err != nil {
			t.Fatal(err)
		}
	}
	write("/decisions/rollout", "A longer zephyr decision about migrating our billing worker and API after staging tests")
	write("/decisions/second", "zephyr deployment notes")
	for i := 0; i < 55; i++ {
		write(fmt.Sprintf("/agent-sessions/%02d/log", i), fmt.Sprintf("zephyr %d", i))
	}
	var p struct {
		Facts []struct {
			Key   string
			Score float64
		}
		More   bool
		Method string
	}
	readConsole(t, s, "memories/explore?q=zephyr&limit=1", &p)
	if len(p.Facts) != 1 || p.Facts[0].Score <= 0 || !p.More || p.Method == "" {
		t.Fatalf("first page %+v", p)
	}
	// BM25 and ts_rank can order these two documents differently.
	first := p.Facts[0]
	readConsole(t, s, "memories/explore?q=zephyr&limit=1&offset=1", &p)
	if len(p.Facts) != 1 || p.Facts[0].Score > first.Score || p.More {
		t.Fatalf("second page %+v", p)
	}
	keys := map[string]bool{first.Key: true, p.Facts[0].Key: true}
	if !keys["/decisions/second"] || !keys["/decisions/rollout"] {
		t.Fatalf("wrong results across pages %v", keys)
	}
	readConsole(t, s, "memories/explore?q=zephyr&sessions=1&limit=100", &p)
	if len(p.Facts) != 57 {
		t.Fatalf("got %d with sessions", len(p.Facts))
	}
	var hits []memory.Fact
	readConsole(t, s, "memories/search?q=zephyr&limit=100", &hits)
	if len(hits) != 57 {
		t.Fatal("default API must keep sessions")
	}
}

func TestExplorerHistoryAndQuality(t *testing.T) {
	s := testServer(t)
	ctx := t.Context()
	for _, f := range []struct{ k, b string }{{"/observations/a", "the old rule"}, {"/a", "draft"}, {"/a", "published"}, {"/ab", "another key"}} {
		if _, err := s.mem.Write(ctx, memory.WriteInput{Namespace: "demo", Key: f.k, Body: f.b, SourceRef: "decision"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.mem.AddLink(ctx, "demo", "/a", "/ab", "contradicts"); err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Revisions []memory.Fact
		Links     []memory.Link
	}
	readConsole(t, s, "memories/detail?key=%2Fa", &detail)
	if len(detail.Revisions) != 2 || detail.Revisions[0].Body != "published" || detail.Revisions[1].Body != "draft" || detail.Revisions[0].SourceRef != "decision" || len(detail.Links) != 1 || detail.Links[0].ToKey != "/ab" {
		t.Fatalf("%+v", detail)
	}
	readConsole(t, s, "memories/detail?key=%2Fab", &detail)
	if len(detail.Links) != 1 || detail.Links[0].FromKey != "/a" {
		t.Fatal("incoming relation missing")
	}
	var q struct {
		Stale, Conflicts, Unused struct {
			Count int
			Keys  []string
		}
	}
	readConsole(t, s, "memories/quality", &q)
	if q.Stale.Count != 1 || q.Conflicts.Count != 1 || q.Unused.Count != 3 || len(q.Unused.Keys) != 3 {
		t.Fatalf("%+v", q)
	}
	if err := s.mem.Forget(ctx, "demo", "/ab", "tester"); err != nil {
		t.Fatal(err)
	}
	readConsole(t, s, "memories/quality", &q)
	if q.Unused.Count != 2 || q.Conflicts.Count != 0 {
		t.Fatalf("tombstone counted: %+v", q)
	}
}

func TestConsoleHandoffs(t *testing.T) {
	s, m, r := brainTestServer(t)
	ctx := t.Context()
	for _, name := range []string{"alice", "bob"} {
		if err := r.Register(ctx, "demo", name, "worker"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.ClaimWork(ctx, "demo", "/tasks/T1", "alice", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SendMessage(ctx, region.MessageInput{Namespace: "demo", TaskID: "T1", Sender: "alice", Recipient: "bob", Body: "review ready"}); err != nil {
		t.Fatal(err)
	}
	if err := r.ReleaseWork(ctx, "demo", "/tasks/T1", "alice"); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"other", "demo"} {
		if _, err := m.Write(ctx, memory.WriteInput{Namespace: ns, Key: "/tasks/T1/status", Body: "done: tested", Author: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	var out struct {
		Events []struct{ Kind, Key, Actor, At string }
	}
	readConsole(t, s, "handoffs", &out)
	seen := map[string]int{}
	for i, e := range out.Events {
		seen[e.Kind]++
		if e.Actor != "alice" || e.Key != "/tasks/T1" || e.At == "" || i > 0 && e.At > out.Events[i-1].At {
			t.Fatalf("bad event %+v", e)
		}
	}
	for _, k := range []string{"claimed", "released", "sent", "status"} {
		if seen[k] != 1 {
			t.Fatalf("missing or duplicate %s: %+v", k, out)
		}
	}
	if n, err := r.CountUnreadMessages(ctx, "demo", "bob"); err != nil || n != 1 {
		t.Fatalf("read changed inbox %d %v", n, err)
	}
}

func TestBoardColumns(t *testing.T) {
	s, mem, reg := brainTestServer(t)
	seedOverview(t, mem, reg)
	var b struct {
		Tasks  []struct{ State string }
		Counts struct{ Total int }
	}
	r := do(t, s, "GET", "/v1/namespaces/board/tasks?state=open&columns=1&limit=1", "")
	if err := json.Unmarshal(r.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Tasks) != 4 || b.Counts.Total < 6 {
		t.Fatalf("expected one page per open state, got %+v", b)
	}
	states := map[string]bool{}
	for _, row := range b.Tasks {
		if row.State == "done" || states[row.State] {
			t.Fatalf("unexpected state %+v", row)
		}
		states[row.State] = true
	}
}
