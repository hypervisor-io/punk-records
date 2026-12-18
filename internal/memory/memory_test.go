package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
)

// fakeClock ticks one millisecond per call so revision ordering is
// deterministic without sleeps. The mutex makes concurrent pipeline
// stage tests (a fenced transaction in one goroutine, a competing write
// in another) safe under -race.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Millisecond)
	return c.t
}

// Set jumps the clock to t; the next Now() call ticks one millisecond
// past it, so tests can place facts at specific past dates while
// keeping revision ordering deterministic.
func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func newTest(t *testing.T) (*Store, *store.DB, *fakeClock) {
	t.Helper()
	driver, dsn := "sqlite", filepath.Join(t.TempDir(), "mem.db")
	if pg := os.Getenv("PUNK_TEST_PG_DSN"); pg != "" {
		driver, dsn = "postgres", pg
	}
	db, err := store.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if driver == "postgres" {
		for {
			n, err := db.MigrateDown(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				break
			}
		}
	}
	if _, err := db.MigrateUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC)}
	return New(db, clk.Now), db, clk
}

func TestRememberRecallLatestWins(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := context.Background()

	f1, err := s.Remember(ctx, "acme", "/service/payments/db", "primary is pg-1", nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if f1.Action != "add" {
		t.Errorf("first write action = %q, want add", f1.Action)
	}
	f2, err := s.Remember(ctx, "acme", "/service/payments/db", "primary is pg-2 after failover", nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if f2.Action != "update" {
		t.Errorf("second write action = %q, want update", f2.Action)
	}

	facts, err := s.Recall(ctx, "acme", "/service/payments", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("recall returned %d facts, want 1 (latest per key)", len(facts))
	}
	if facts[0].Body != "primary is pg-2 after failover" {
		t.Errorf("recall body = %q, want latest", facts[0].Body)
	}
}

func TestRecallUnknownNamespaceEmpty(t *testing.T) {
	s, _, _ := newTest(t)
	facts, err := s.Recall(context.Background(), "ghost", "/", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 0 {
		t.Fatalf("want empty, got %d", len(facts))
	}
}

// TestWriteRejectsColonNamespace pins the A02-review fix: namespace
// names must never contain ':' because bus keys are built as
// namespace+":"+key and the SSE handlers split on the first ':'. A
// namespace like "a:private" would otherwise let a subject with read on
// "a" receive its events.
func TestWriteRejectsColonNamespace(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := context.Background()

	if _, err := s.Write(ctx, WriteInput{Namespace: "a:private", Key: "/secrets/x", Body: "leak"}); err == nil {
		t.Fatal("write to a namespace containing ':' should error")
	}
	// the namespace must not have been created either
	if _, ok, err := s.namespaceID(ctx, "a:private"); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Fatal("namespace containing ':' must not be created")
	}
	// a colon-free namespace is unaffected
	if _, err := s.Write(ctx, WriteInput{Namespace: "a", Key: "/secrets/y", Body: "fine"}); err != nil {
		t.Fatalf("colon-free namespace write: %v", err)
	}
}

func TestForgetTombstones(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := context.Background()

	if _, err := s.Remember(ctx, "ns", "/a/b", "x", nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget(ctx, "ns", "/a/b", "tester"); err != nil {
		t.Fatal(err)
	}
	facts, err := s.Recall(ctx, "ns", "/a", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 0 {
		t.Fatalf("tombstoned key still recalled: %+v", facts)
	}

	// forgetting a dead or never-lived key errors (duckbrain poisoning bug)
	if err := s.Forget(ctx, "ns", "/a/b", "tester"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double forget err = %v, want ErrNotFound", err)
	}
	if err := s.Forget(ctx, "ns", "/never/lived", "tester"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("forget missing err = %v, want ErrNotFound", err)
	}

	// re-adding after tombstone starts a new chain
	f, err := s.Remember(ctx, "ns", "/a/b", "back", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if f.Action != "add" {
		t.Errorf("post-tombstone action = %q, want add", f.Action)
	}
}

func TestListKeys(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := context.Background()
	for _, k := range []string{"/svc/a", "/svc/b", "/other/c"} {
		if _, err := s.Remember(ctx, "ns", k, "v", nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Forget(ctx, "ns", "/svc/b", ""); err != nil {
		t.Fatal(err)
	}
	keys, err := s.ListKeys(ctx, "ns", "/svc")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "/svc/a" {
		t.Fatalf("keys = %v, want [/svc/a]", keys)
	}
}

func TestValidateKey(t *testing.T) {
	for _, bad := range []string{"", "nope", "/", "/a//b", "/a/"} {
		if err := ValidateKey(bad); err == nil {
			t.Errorf("ValidateKey(%q) accepted", bad)
		}
	}
	if err := ValidateKey("/a/b-c/d_e"); err != nil {
		t.Errorf("ValidateKey good key: %v", err)
	}
}

func TestQuarantineBadRowDoesNotBrickNamespace(t *testing.T) {
	s, db, _ := newTest(t)
	ctx := context.Background()

	if _, err := s.Remember(ctx, "ns", "/good", "fine", nil, ""); err != nil {
		t.Fatal(err)
	}
	// poison a row directly (bypassing the API, like a bug or bad import)
	var nsID int64
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT id FROM namespaces WHERE name = $1`), "ns").Scan(&nsID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, db.Rebind(
		`INSERT INTO memories (id, namespace_id, key, action, body, attributes, author, created_at)
		 VALUES ('poison1', $1, '/bad', 'add', 'x', 'NOT-JSON{', '', $2)`),
		nsID, store.TimeToDB(time.Date(2026, 7, 6, 1, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}

	facts, err := s.Recall(ctx, "ns", "/", 0)
	if err != nil {
		t.Fatalf("recall errored on poisoned row: %v", err)
	}
	if len(facts) != 1 || facts[0].Key != "/good" {
		t.Fatalf("facts = %+v, want only /good", facts)
	}

	var qn int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memories_quarantine`).Scan(&qn); err != nil {
		t.Fatal(err)
	}
	if qn != 1 {
		t.Fatalf("quarantine rows = %d, want 1", qn)
	}
	var left int
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT count(*) FROM memories WHERE id = $1`), "poison1").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatal("poisoned row still in memories")
	}
}

func TestSearch(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := context.Background()
	if _, err := s.Remember(ctx, "ns", "/svc/db", "postgres replication lag spikes during vacuum", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remember(ctx, "ns", "/svc/net", "packet loss on edge router", nil, ""); err != nil {
		t.Fatal(err)
	}

	facts, err := s.Search(ctx, "ns", "replication", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].Key != "/svc/db" {
		t.Fatalf("search = %+v, want /svc/db", facts)
	}

	if _, err := s.Search(ctx, "ns", "   ", 10); err == nil {
		t.Fatal("empty query accepted")
	}
}

func TestSweepRetention(t *testing.T) {
	s, db, clk := newTest(t)
	ctx := context.Background()

	if _, err := s.Remember(ctx, "ns", "/k", "v1", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remember(ctx, "ns", "/k", "v2", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remember(ctx, "ns", "/dead", "x", nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget(ctx, "ns", "/dead", ""); err != nil {
		t.Fatal(err)
	}

	// jump the clock far past retention
	clk.t = clk.t.Add(48 * time.Hour)
	n, err := s.SweepRetention(ctx, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// v1 (superseded), /dead add (superseded), /dead tombstone = 3
	if n != 3 {
		t.Fatalf("swept %d rows, want 3", n)
	}

	facts, err := s.Recall(ctx, "ns", "/", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].Body != "v2" {
		t.Fatalf("latest live must survive sweep, got %+v", facts)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memories`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("memories rows = %d, want 1", rows)
	}
}

func TestReinforcementsColumnRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f, err := s.Write(ctx, WriteInput{Namespace: "ns", Key: "/r", Body: "b", Writer: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Reinforcements != 0 {
		t.Fatalf("new fact reinforcements = %d, want 0", f.Reinforcements)
	}
	got, err := s.Recall(ctx, "ns", "/r", 1)
	if err != nil || len(got) != 1 {
		t.Fatal(err, got)
	}
	if got[0].Reinforcements != 0 {
		t.Fatalf("recalled reinforcements = %d, want 0", got[0].Reinforcements)
	}
}

func TestDedupWriteBumpsReinforcements(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	in := WriteInput{Namespace: "ns", Key: "/d", Body: "same", Writer: "a"}
	if _, err := s.Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // two duplicate writes
		f, err := s.Write(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if f.Reinforcements != int64(i+1) {
			t.Fatalf("after dup %d: reinforcements = %d, want %d", i+1, f.Reinforcements, i+1)
		}
	}
	// still exactly one revision
	var n int
	if err := s.db.QueryRowContext(ctx, s.db.Rebind(
		`SELECT count(*) FROM memories WHERE key = $1`), "/d").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("revisions = %d, want 1", n)
	}
	// no extra outbox rows beyond the first write's
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM memory_outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("outbox rows = %d, want 1", n)
	}
	// recall reads the bumped value back (proves the column is read, not defaulted)
	got, err := s.Recall(ctx, "ns", "/d", 1)
	if err != nil || len(got) != 1 {
		t.Fatal(err, got)
	}
	if got[0].Reinforcements != 2 {
		t.Fatalf("recalled reinforcements = %d, want 2", got[0].Reinforcements)
	}
}

func TestOutboxCarriesStateAttribute(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := context.Background()
	if _, err := s.Write(ctx, WriteInput{Namespace: "ns", Key: "/tasks/T1/status", Body: "done: x", Attributes: map[string]any{"state": "done", "sha": "abc"}, Writer: "w"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(ctx, WriteInput{Namespace: "ns", Key: "/notes/a", Body: "plain", Writer: "w"}); err != nil {
		t.Fatal(err)
	}
	var got []OutboxEvent
	if _, err := s.DrainOutbox(ctx, 10, func(e OutboxEvent) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Payload["state"] != "done" || got[0].Payload["sha"] != "" {
		t.Fatalf("payloads = %+v", got)
	}
	if _, ok := got[1].Payload["state"]; ok {
		t.Fatalf("plain fact must not carry state: %+v", got[1].Payload)
	}
}

func TestTieBreakOnSameCreatedAt(t *testing.T) {
	s, db, clk := newTest(t)
	ctx := context.Background()
	fe := &fakeEmbedder{m: map[string][]float32{
		"tie needle":       {1, 0, 0},
		"alive tie needle": {0.9, 0.1, 0},
		"needle":           {1, 0, 0},
	}}
	s.SetEmbedder(fe)

	if _, err := s.Write(ctx, WriteInput{Namespace: "ns", Key: "/seed", Body: "seed"}); err != nil {
		t.Fatal(err)
	}
	var nsID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM namespaces WHERE name = 'ns'`).Scan(&nsID); err != nil {
		t.Fatal(err)
	}

	tieTime := store.TimeToDB(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	emb := encodeVector([]float32{1, 0, 0}, false)
	insert := func(id, key, action, body, attrs string, withEmb bool) {
		t.Helper()
		var e any
		if withEmb {
			e = emb
		}
		if _, err := db.ExecContext(ctx, db.Rebind(`
			INSERT INTO memories (id, namespace_id, key, action, body, attributes, author, created_at, valid_at, embedding)
			VALUES ($1, $2, $3, $4, $5, $6, 'w', $7, $7, $8)`),
			id, nsID, key, action, body, attrs, tieTime, e); err != nil {
			t.Fatal(err)
		}
	}
	// Clear /seed's embedding so MissingEmbeddings should be exactly 1 (/seed), not 2 (/seed + a1-dead).
	if _, err := db.ExecContext(ctx, `UPDATE memories SET embedding = NULL WHERE key = '/seed'`); err != nil {
		t.Fatal(err)
	}

	// Live row ("a1") followed by tombstone ("z2") at identical created_at -> tombstoned.
	insert("a1-dead", "/dead-tie", "add", "tie needle", `{}`, false)
	insert("z2-dead", "/dead-tie", "tombstone", "", `{}`, false)

	// Tombstone ("a1") followed by live row ("z2") at identical created_at -> live.
	insert("a1-alive", "/alive-tie", "tombstone", "", `{}`, false)
	insert("z2-alive", "/alive-tie", "add", "alive tie needle", `{}`, true)

	// Task key tied with tombstone -> tombstoned.
	insert("a1-task", "/tasks/dead-t", "add", "do thing", `{}`, true)
	insert("z2-task", "/tasks/dead-t", "tombstone", "", `{}`, false)

	// Skill key tied with tombstone -> tombstoned.
	insert("a1-skill", "/skills/tied/1", "add", "tied needle skill", `{"skill_name":"tied","skill_version":"1","skill_description":"needle","skill_source":"authored","skill_active":true}`, true)
	insert("z2-skill", "/skills/tied/1", "tombstone", "", `{}`, false)

	// Consolidation mark tied with tombstone -> not archived/consolidated.
	insert("a1-mark", ConsolidatedStatusKey, "add", "status", `{}`, true)
	insert("z2-mark", ConsolidatedStatusKey, "tombstone", "", `{}`, false)

	// 1. Recall / RecallPrefixRange / liveByKeys / ListKeys
	recalled, err := s.Recall(ctx, "ns", "/", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range recalled {
		if f.Key == "/dead-tie" || f.Key == "/tasks/dead-t" || f.Key == "/skills/tied/1" {
			t.Fatalf("Recall returned tombstoned tied key %s", f.Key)
		}
	}
	byKey, err := s.liveByKeys(ctx, "ns", []string{"/dead-tie", "/alive-tie"})
	if err != nil || len(byKey) != 1 || byKey[0].Key != "/alive-tie" {
		t.Fatalf("liveByKeys = %+v err=%v, want only /alive-tie", byKey, err)
	}
	keys, err := s.ListKeys(ctx, "ns", "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if k == "/dead-tie" || k == "/tasks/dead-t" || k == "/skills/tied/1" {
			t.Fatalf("ListKeys returned tombstoned tied key %s", k)
		}
	}

	// The console and agent must agree on the same latest revision.
	explored, err := s.Explore(ctx, "ns", "needle", false, 20, 0)
	if err != nil || len(explored.Facts) != 1 || explored.Facts[0].Key != "/alive-tie" {
		t.Fatalf("explorer returned stale facts %+v: %v", explored, err)
	}
	report, err := s.Quality(ctx, "ns")
	if err != nil || report.Unused.Count != 2 {
		t.Fatalf("quality should include only the seed and live tie: %+v %v", report, err)
	}

	// 2. FTS Search & Skill FTS
	hits, err := s.Search(ctx, "ns", "needle", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Key == "/dead-tie" {
			t.Fatalf("Search returned tombstoned tied key /dead-tie")
		}
	}
	skHits, err := s.SearchSkills(ctx, "ns", "needle", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(skHits) != 0 {
		t.Fatalf("SearchSkills returned tombstoned tied skill: %+v", skHits)
	}

	// 3. Vector / embeddingsByKeys / ReembedAll / Diagnose
	vecHits, err := s.VectorSearch(ctx, "ns", "needle", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range vecHits {
		if h.Key == "/dead-tie" {
			t.Fatalf("VectorSearch returned tombstoned tied key /dead-tie")
		}
	}
	embs, err := s.embeddingsByKeys(ctx, "ns", []string{"/dead-tie", "/alive-tie"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := embs["/dead-tie"]; ok {
		t.Fatal("embeddingsByKeys returned tombstoned /dead-tie")
	}
	if _, ok := embs["/alive-tie"]; !ok {
		t.Fatal("embeddingsByKeys missed live /alive-tie")
	}
	diag, err := s.Diagnose(ctx, "ns")
	if err != nil {
		t.Fatal(err)
	}
	// Only /seed is missing an embedding (/dead-tie is tombstoned, /alive-tie has emb).
	if diag.MissingEmbeddings != 1 {
		t.Fatalf("Diagnose MissingEmbeddings = %d, want 1", diag.MissingEmbeddings)
	}

	// 4. TaskCounts / NamespaceTaskStates / ListTasks / LiveFactsPage / RecentFacts / NamespaceSummaries / NamespaceMarks
	tc, err := s.TaskCounts(ctx, "ns")
	if err != nil || tc.Total != 0 {
		t.Fatalf("TaskCounts = %+v err=%v, want Total=0", tc, err)
	}
	tStates, err := s.NamespaceTaskStates(ctx)
	if err != nil || tStates["ns"].Total() != 0 {
		t.Fatalf("NamespaceTaskStates = %+v err=%v, want 0", tStates, err)
	}
	taskRows, err := s.ListTasks(ctx, "ns")
	if err != nil || len(taskRows) != 0 {
		t.Fatalf("ListTasks = %+v err=%v, want empty", taskRows, err)
	}
	page, _, err := s.LiveFactsPage(ctx, "ns", "/", "", 100, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range page {
		if f.Key == "/dead-tie" {
			t.Fatalf("LiveFactsPage returned tombstoned /dead-tie")
		}
	}
	recent, err := s.RecentFacts(ctx, "ns", 100, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range recent {
		if f.Key == "/dead-tie" {
			t.Fatalf("RecentFacts returned tombstoned /dead-tie")
		}
	}
	sums, err := s.NamespaceSummaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sum := range sums {
		if sum.Name == "ns" && sum.Facts != 2 {
			t.Fatalf("NamespaceSummaries facts = %d, want 2 (/seed and /alive-tie)", sum.Facts)
		}
	}
	marks, err := s.NamespaceMarks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !marks["ns"].ConsolidatedAt.IsZero() {
		t.Fatalf("NamespaceMarks reported tombstoned tied status: %+v", marks["ns"])
	}

	// 5. SweepRetention must delete BOTH rows of /dead-tie (never resurrect a1-dead)
	// and keep z2-alive while dropping superseded a1-alive.
	clk.Set(time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC))
	if _, err := s.SweepRetention(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	var deadCount, aliveCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memories WHERE key = '/dead-tie'`).Scan(&deadCount); err != nil {
		t.Fatal(err)
	}
	if deadCount != 0 {
		t.Fatalf("/dead-tie rows after SweepRetention = %d, want 0 (must not resurrect live row)", deadCount)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memories WHERE key = '/alive-tie'`).Scan(&aliveCount); err != nil {
		t.Fatal(err)
	}
	if aliveCount != 1 {
		t.Fatalf("/alive-tie rows after SweepRetention = %d, want 1", aliveCount)
	}

	// 6. Consolidate and ReembedAll also respect (created_at, id) ties.
	if _, err := s.Write(ctx, WriteInput{Namespace: "ns-con", Key: "/init", Body: "init"}); err != nil {
		t.Fatal(err)
	}
	var nsConID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM namespaces WHERE name = 'ns-con'`).Scan(&nsConID); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, key, action, body string }{
		{"a1-cd", "/dead-con", "add", "dead"},
		{"z2-cd", "/dead-con", "tombstone", ""},
		{"a1-ca", "/alive-con", "tombstone", ""},
		{"z2-ca", "/alive-con", "add", "alive"},
	} {
		if _, err := db.ExecContext(ctx, db.Rebind(`
			INSERT INTO memories (id, namespace_id, key, action, body, attributes, author, created_at, valid_at)
			VALUES ($1, $2, $3, $4, $5, '{}', 'w', $6, $6)`),
			row.id, nsConID, row.key, row.action, row.body, tieTime); err != nil {
			t.Fatal(err)
		}
	}
	reembedded, err := s.ReembedAll(ctx, "ns-con", 64)
	if err != nil {
		t.Fatal(err)
	}
	if reembedded != 2 {
		t.Fatalf("ReembedAll = %d, want 2 (/init and /alive-con, not /dead-con)", reembedded)
	}
	if _, err := s.Consolidate(ctx, "ns-con", 24*time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	var deadCon, aliveCon int
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT count(*) FROM memories WHERE namespace_id = $1 AND key = '/dead-con'`), nsConID).Scan(&deadCon); err != nil || deadCon != 0 {
		t.Fatalf("/dead-con after Consolidate = %d %v, want 0", deadCon, err)
	}
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT count(*) FROM memories WHERE namespace_id = $1 AND key = '/alive-con'`), nsConID).Scan(&aliveCon); err != nil || aliveCon != 1 {
		t.Fatalf("/alive-con after Consolidate = %d %v, want 1", aliveCon, err)
	}
}

func TestRevisionOrderingWithFixedClock(t *testing.T) {
	s, _, clock := newTest(t)
	ctx := t.Context()
	fixed := clock.Now()
	s.now = func() time.Time { return fixed }
	first, err := s.Remember(ctx, "flat", "/plan", "first", nil, "agent")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.Remember(ctx, "flat", "/plan", "second", nil, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !next.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("new revision did not advance past %s", first.CreatedAt)
	}
	if err = s.Forget(ctx, "flat", "/plan", "agent"); err != nil {
		t.Fatal(err)
	}
	history, err := s.History(ctx, "flat", "/plan", 10, 0)
	if err != nil || len(history) != 3 || history[0].Action != "tombstone" || !history[0].CreatedAt.After(next.CreatedAt) {
		t.Fatalf("wrong revision order %+v %v", history, err)
	}
	for i := 1; i < len(history); i++ {
		if history[i].InvalidAt == nil || !history[i].InvalidAt.Equal(history[i-1].ValidAt) {
			t.Fatalf("broken validity %+v", history)
		}
	}
	if facts, err := s.Recall(ctx, "flat", "/", 10); err != nil || len(facts) > 0 {
		t.Fatalf("deleted fact returned %+v %v", facts, err)
	}
}
