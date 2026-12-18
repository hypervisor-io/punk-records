package memory

import (
	"context"
	"testing"
	"time"
)

// TestVectorSearchExcludesExpiredFacts proves liveVectorRows applies the
// same expiration_date predicate as every other live read path (Recall,
// liveByKeys, unified search): a fact past its per-fact expiration_date
// must not surface via VectorSearch or HybridSearchScored, even though it
// still has a live (non-tombstoned) revision. Without this predicate,
// expired facts - including 30d-TTL agent captures holding prompts and
// tool payloads - keep surfacing through the vector and hybrid arms.
func TestVectorSearchExcludesExpiredFacts(t *testing.T) {
	s, _, clk := newTest(t)
	ctx := t.Context()
	fe := &fakeEmbedder{m: map[string][]float32{
		"expired secret token":   {1, 0, 0},
		"still valid credential": {1, 0, 0},
		"secret":                 {1, 0, 0},
	}}
	s.SetEmbedder(fe)

	exp := clk.t.Add(time.Hour)
	if _, err := s.Write(ctx, WriteInput{
		Namespace: "ns", Key: "/expired", Body: "expired secret token",
		Author: "w", Writer: "w", ExpiresAt: &exp,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remember(ctx, "ns", "/keep", "still valid credential", nil, "w"); err != nil {
		t.Fatal(err)
	}

	clk.t = clk.t.Add(2 * time.Hour) // past /expired's expiration_date

	out, err := s.VectorSearch(ctx, "ns", "secret", 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out {
		if f.Key == "/expired" {
			t.Fatalf("VectorSearch returned expired fact: %+v", out)
		}
	}
	if len(out) != 1 || out[0].Key != "/keep" {
		t.Fatalf("VectorSearch = %+v, want only /keep", out)
	}

	scored, err := s.HybridSearchScored(ctx, "ns", "secret", 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, sf := range scored {
		if sf.Key == "/expired" {
			t.Fatalf("HybridSearchScored returned expired fact: %+v", scored)
		}
	}
	if len(scored) != 1 || scored[0].Key != "/keep" {
		t.Fatalf("HybridSearchScored = %+v, want only /keep", scored)
	}
}

type recordingEmbedder struct {
	inputs []string
	dims   int
}

func (r *recordingEmbedder) Dims() int { return r.dims }
func (r *recordingEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	r.inputs = append(r.inputs, texts...)
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = make([]float32, r.dims)
		out[i][0] = 1
	}
	return out, nil
}

func TestWriteEmbedsKeyedInput(t *testing.T) {
	s := newTestStore(t)
	rec := &recordingEmbedder{dims: 2}
	s.SetEmbedder(rec)
	if _, err := s.Write(context.Background(), WriteInput{Namespace: "ns", Key: "/svc/db", Body: "primary is pg14"}); err != nil {
		t.Fatal(err)
	}
	if len(rec.inputs) != 1 || rec.inputs[0] != "key: /svc/db\nprimary is pg14" {
		t.Fatalf("embed inputs = %q", rec.inputs)
	}
}

func TestBackfillAndReembedUseKeyedInput(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.Write(ctx, WriteInput{Namespace: "ns", Key: "/a", Body: "one"}); err != nil {
		t.Fatal(err)
	}
	rec := &recordingEmbedder{dims: 2}
	s.SetEmbedder(rec)
	n, err := s.BackfillEmbeddings(ctx, "ns", 64)
	if err != nil || n != 1 {
		t.Fatalf("backfill = %d %v", n, err)
	}
	if rec.inputs[0] != "key: /a\none" {
		t.Fatalf("backfill input = %q", rec.inputs[0])
	}
	rec.inputs = nil
	n, err = s.ReembedAll(ctx, "ns", 64)
	if err != nil || n != 1 {
		t.Fatalf("reembed = %d %v", n, err)
	}
	if len(rec.inputs) != 1 || rec.inputs[0] != "key: /a\none" {
		t.Fatalf("reembed inputs = %q", rec.inputs)
	}
	if n, _ := s.BackfillEmbeddings(ctx, "ns", 64); n != 0 {
		t.Fatalf("nothing should be missing after reembed, got %d", n)
	}
}

func TestLiveVectorRowsUsesReaderPoolAndQuarantinesCorruptRow(t *testing.T) {
	s, db, _ := newTest(t)
	if db.Driver != "sqlite" || db.Reader() == db.DB {
		t.Skip("requires file-backed sqlite with separate reader pool")
	}
	ctx := context.Background()
	fe := &fakeEmbedder{m: map[string][]float32{
		"good fact": {1, 0, 0},
		"good":      {1, 0, 0},
	}}
	s.SetEmbedder(fe)
	if _, err := s.Write(ctx, WriteInput{Namespace: "ns", Key: "/good", Body: "good fact"}); err != nil {
		t.Fatal(err)
	}
	var nsID int64
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT id FROM namespaces WHERE name = $1`), "ns").Scan(&nsID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, db.Rebind(`
		INSERT INTO memories (id, namespace_id, key, action, body, attributes, author, created_at)
		VALUES ('corrupt-vec', $1, '/bad', 'add', 'x', '{not-json', '', '2026-07-06T01:00:00.000000000Z')`),
		nsID); err != nil {
		t.Fatal(err)
	}

	// Verify liveVectorRows works even while the single writer connection is held
	// (when no quarantine write is needed).
	sClean, dbClean, _ := newTest(t)
	sClean.SetEmbedder(fe)
	if _, err := sClean.Write(ctx, WriteInput{Namespace: "ns", Key: "/good", Body: "good fact"}); err != nil {
		t.Fatal(err)
	}
	tx, err := dbClean.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	facts, _, err := sClean.liveVectorRows(ctx, "ns")
	_ = tx.Rollback()
	if err != nil || len(facts) != 1 {
		t.Fatalf("liveVectorRows under writer tx = %+v err=%v, want 1 fact via reader pool", facts, err)
	}

	// On the DB with the corrupt row, VectorSearch must succeed and quarantine it.
	hits, err := s.VectorSearch(ctx, "ns", "good", 5)
	if err != nil {
		t.Fatalf("VectorSearch failed on corrupt row: %v", err)
	}
	if len(hits) != 1 || hits[0].Key != "/good" {
		t.Fatalf("VectorSearch = %+v, want only /good", hits)
	}
	var qn int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM memories_quarantine WHERE namespace_id = ?`, nsID).Scan(&qn); err != nil || qn != 1 {
		t.Fatalf("quarantine count = %d %v, want 1", qn, err)
	}
}
