package memory

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestTransferPreservesHistoryRankingAndLinks(t *testing.T) {
	ctx := t.Context()
	src, _, clock := newTest(t)
	src.SetEmbedder(&recordingEmbedder{dims: 4})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old, err := src.Remember(ctx, "original", "/plan", "draft", nil, "tester")
	must(err)
	plan := WriteInput{Namespace: "original", Key: "/plan", Body: "ready", Author: "owner",
		Attributes: map[string]any{"state": "accepted"}, TaskID: "task7", Writer: "agent:writer",
		SourceRef: "runbook:3", Confidence: .77, Importance: .85}
	head, err := src.Write(ctx, plan)
	must(err)
	_, err = src.Write(ctx, plan)
	must(err)
	must(src.TouchAccess(ctx, []string{head.ID}))
	must(src.RecordFeedback(ctx, "original", []string{head.ID}, 1))

	expiry := clock.Now().Add(time.Minute)
	_, err = src.Write(ctx, WriteInput{Namespace: "original", Key: "/temp", Body: "temporary", ExpiresAt: &expiry})
	must(err)
	_, err = src.Remember(ctx, "original", "/source", "retired", nil, "tester")
	must(err)
	must(src.AddLinkDescribed(ctx, "original", "/plan", "/source", "derived_from", .42, "runbook changed"))
	must(src.AddLink(ctx, "original", "/plan", "/temp", "relates_to"))
	before := clock.Now()
	must(src.InvalidateLink(ctx, "original", "/plan", "/source", "derived_from"))
	must(src.Forget(ctx, "original", "/source", "tester"))

	var buf bytes.Buffer
	must(src.ExportJSONL(ctx, "original", &buf))
	dst, db, destClock := newTest(t)
	destClock.Set(expiry)
	n, skipped, blocked, err := dst.ImportJSONL(ctx, "copy", bytes.NewReader(buf.Bytes()))
	must(err)
	if n != 7 || skipped != 0 || blocked != 0 {
		t.Errorf("5 revisions and 2 links: got %d imported, %d skipped, %d blocked", n, skipped, blocked)
	}
	must(dst.VerifyJSONL(ctx, "copy", bytes.NewReader(buf.Bytes())))
	facts, err := dst.Recall(ctx, "copy", "/", 0)
	must(err)
	if len(facts) != 1 || facts[0].ID != head.ID {
		t.Errorf("expected only plan head live after expiry and tombstone, got %+v", facts)
	} else if f := facts[0]; f.Writer != plan.Writer || f.Author != plan.Author || f.SourceRef != plan.SourceRef ||
		f.TaskID != plan.TaskID || f.Importance != .85 || f.Confidence != .77 || f.Reinforcements != 1 ||
		f.AccessCount != 1 || f.FeedbackWeight != .65 || f.Attributes["state"] != "accepted" {
		t.Errorf("lost provenance or ranking signals: %+v", f)
	}
	hist, err := dst.RecallAsOf(ctx, "copy", "/plan", old.CreatedAt, 0)
	must(err)
	if len(hist) != 1 || hist[0].ID != old.ID || hist[0].InvalidAt == nil || !hist[0].InvalidAt.Equal(head.CreatedAt) {
		t.Errorf("wrong draft interval: %+v", hist)
	}
	hist, err = dst.RecallAsOf(ctx, "copy", "/", before, 0)
	must(err)
	if len(hist) != 3 || hist[0].ID != head.ID || hist[2].ExpiresAt == nil || !hist[2].ExpiresAt.Equal(expiry) {
		t.Errorf("wrong point-in-time memory: %+v", hist)
	}
	liveLinks, err := dst.Neighbors(ctx, "copy", "/plan", "out")
	must(err)
	if len(liveLinks) != 1 || liveLinks[0].ToKey != "/temp" {
		t.Errorf("wrong live edges: %+v", liveLinks)
	}
	pastLinks, err := dst.NeighborsAsOf(ctx, "copy", "/plan", "out", before)
	must(err)
	if len(pastLinks) != 2 || pastLinks[0].LinkType != "derived_from" || pastLinks[0].Weight != .42 ||
		pastLinks[0].Description != "runbook changed" || pastLinks[0].Namespace != "copy" {
		t.Errorf("wrong historical edges: %+v", pastLinks)
	}
	var vectors int
	must(db.QueryRowContext(ctx, "SELECT (SELECT count(embedding) FROM memories) + (SELECT count(embedding) FROM memory_links)").Scan(&vectors))
	if vectors != 5 {
		t.Errorf("got %d vectors, want 4 fact and 1 relation", vectors)
	}
	n, skipped, blocked, err = dst.ImportJSONL(ctx, "copy", bytes.NewReader(buf.Bytes()))
	must(err)
	if n != 0 || skipped != 7 || blocked != 0 {
		t.Errorf("re-import = %d/%d/%d", n, skipped, blocked)
	}
	plan.Namespace = "copy"
	same, err := dst.Write(ctx, plan)
	must(err)
	if same.ID != head.ID || same.Reinforcements != 2 {
		t.Errorf("post-transfer duplicate write produced wrong revision: %+v", same)
	}
	if err := dst.VerifyJSONL(ctx, "copy", bytes.NewReader(buf.Bytes())); err == nil {
		t.Fatal("verification missed a changed reinforcement count")
	}
}

func TestLegacyImportRebuildsIntervalsAcrossBatches(t *testing.T) {
	s, _, _ := newTest(t)
	ctx := t.Context()
	// Older branches and manually combined exports need not arrive in time order.
	for _, line := range []string{
		`{"id":"a","key":"/plan","action":"add","body":"draft","created_at":"2026-01-01T00:00:00.000000000Z"}`,
		`{"id":"c","key":"/plan","action":"tombstone","created_at":"2026-01-03T00:00:00.000000000Z"}`,
		`{"id":"b","key":"/plan","action":"update","body":"ready","created_at":"2026-01-02T00:00:00.000000000Z"}`,
	} {
		if _, _, _, err := s.ImportJSONL(ctx, "copy", strings.NewReader(line)); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []string{"draft", "ready", ""} {
		at := time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC)
		facts, err := s.RecallAsOf(ctx, "copy", "/", at, 0)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(facts) != 0 || want != "" && (len(facts) != 1 || facts[0].Body != want || facts[0].FeedbackWeight != .5) {
			t.Errorf("at %v want %q, got %+v", at, want, facts)
		}
	}
}

func TestImportDestinationDefenseAudit(t *testing.T) {
	ctx := t.Context()
	const line = `{"id":"f1","key":"/plan","action":"add","body":"password = dummyExample42","created_at":"2026-01-01T00:00:00.000000000Z"}`
	for _, tt := range []struct {
		global, mode, body string
		blocked, audits    int
	}{
		{"off", "block", "", 1, 1},
		{"off", "redact", "[REDACTED:password]", 0, 1},
		{"block", "off", "password = dummyExample42", 0, 0},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			s, _, _ := newTest(t)
			s.SetDefense(tt.global)
			s.SetDefensePolicy("dest", tt.mode)
			n, skipped, blocked, err := s.ImportJSONL(ctx, "dest", strings.NewReader(line))
			if err != nil || n != 1-tt.blocked || blocked != tt.blocked || skipped != 0 {
				t.Errorf("import = %d/%d/%d (%v)", n, skipped, blocked, err)
			}
			facts, err := s.Recall(ctx, "dest", "/", 0)
			if err != nil || len(facts) != 1-tt.blocked || len(facts) > 0 && facts[0].Body != tt.body {
				t.Errorf("wrong destination content: %+v (%v)", facts, err)
			}
			audits := 0
			_, err = s.DrainOutbox(ctx, 10, func(e OutboxEvent) error {
				if e.Kind == "defense" {
					audits++
					if e.Key != "dest:/plan" || e.Payload["namespace"] != "dest" || e.Payload["labels"] != "password" || e.Payload["fingerprints"] != "dumm…le42" {
						t.Errorf("wrong defense audit: %+v", e)
					}
					for _, value := range e.Payload {
						if strings.Contains(value, "dummyExample42") {
							t.Error("raw marker in audit")
						}
					}
				}
				return nil
			})
			if err != nil || audits != tt.audits {
				t.Errorf("got %d audits (%v), want %d", audits, err, tt.audits)
			}
		})
	}
}

func TestImportRejectsUnknownVersionOrBadFieldsAtomically(t *testing.T) {
	s, _, _ := newTest(t)
	const first = `{"id":"a","key":"/a","action":"add","created_at":"2026-01-01T00:00:00.000000000Z"}` + "\n"
	for _, extra := range []string{`"version":99`, `"expires_at":"bogus"`, `"invalid_at":"bogus"`, `"attributes":[]`} {
		line := `{"id":"b","key":"/b","action":"add","created_at":"2026-01-01T00:00:00.000000000Z",` + extra + "}"
		n, _, _, err := s.ImportJSONL(t.Context(), "copy", strings.NewReader(first+line))
		if err == nil || !strings.Contains(err.Error(), "line 2") || n != 0 {
			t.Errorf("accepted or misreported %s: n=%d err=%v", extra, n, err)
		}
	}
	if got, err := s.Recall(t.Context(), "copy", "/", 0); err != nil || len(got) != 0 {
		t.Errorf("partial import: %v (%v)", got, err)
	}
}

func TestTransferCoOccurrenceCounts(t *testing.T) {
	ctx := t.Context()
	s, _, _ := newTest(t)
	if _, err := s.Remember(ctx, "src", "/a", "hello", nil, "tester"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.bumpCoOccurs(ctx, "src", "/a", "/b"); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := s.ExportJSONL(ctx, "src", &buf); err != nil {
		t.Fatal(err)
	}
	dst, _, _ := newTest(t)
	if _, _, _, err := dst.ImportJSONL(ctx, "dst", &buf); err != nil {
		t.Fatal(err)
	}
	links, err := dst.Neighbors(ctx, "dst", "/a", "out")
	if err != nil || len(links) != 1 || links[0].Weight != 2 {
		t.Errorf("lost co-occurrence count: %+v, %v", links, err)
	}
}

func TestTransferLinkOnlyNamespace(t *testing.T) {
	ctx := t.Context()
	s, _, _ := newTest(t)
	if err := s.AddLink(ctx, "graph", "/a", "/b", "leads_to"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := s.ExportJSONL(ctx, "graph", &buf); err != nil {
		t.Fatal(err)
	}
	if n, _, _, err := s.ImportJSONL(ctx, "copy", &buf); err != nil || n != 1 {
		t.Errorf("link-only transfer: got %d imported, %v", n, err)
	}
}

func TestImportRedactsLinkDescriptionAndDropsSensitiveVectors(t *testing.T) {
	ctx := t.Context()
	src, _, _ := newTest(t)
	src.SetEmbedder(&recordingEmbedder{dims: 4})
	const marker = "password = dummyExample42"
	if _, err := src.Remember(ctx, "src", "/a", marker, nil, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := src.AddLinkDescribed(ctx, "src", "/a", "/b", "leads_to", .5, marker); err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if err := src.ExportJSONL(ctx, "src", &raw); err != nil {
		t.Fatal(err)
	}

	dst, db, _ := newTest(t)
	dst.SetDefensePolicy("dest", "redact")
	report, err := dst.ImportJSONLWithReport(ctx, "dest", bytes.NewReader(raw.Bytes()))
	if err != nil || report.Imported != 2 || report.Redacted != 2 || report.Blocked != 0 {
		t.Fatalf("redacted transfer: %+v (%v)", report, err)
	}
	links, err := dst.Neighbors(ctx, "dest", "/a", "out")
	if err != nil || len(links) != 1 || links[0].Description != "[REDACTED:password]" {
		t.Fatalf("wrong imported edge: %+v (%v)", links, err)
	}
	var vectors int
	if err := db.QueryRowContext(ctx, "SELECT (SELECT count(embedding) FROM memories) + (SELECT count(embedding) FROM memory_links)").Scan(&vectors); err != nil || vectors != 0 {
		t.Errorf("kept %d vectors after redaction (%v)", vectors, err)
	}
	same, err := dst.Remember(ctx, "dest", "/a", marker, nil, "tester")
	if err != nil || same.Reinforcements != 1 {
		t.Errorf("deduplication did not use redacted body: %v (%v)", same, err)
	}
	if err := dst.VerifyJSONL(ctx, "dest", &raw); err == nil {
		t.Fatal("verification missed redactions")
	}
}
