package main

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
	"github.com/hypervisor-io/punk-records/internal/store"
	"github.com/hypervisor-io/punk-records/internal/taskboard"
)

func TestDemoRunsWithoutConfigOrPersistentState(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PUNK_DB_DRIVER", "postgres")
	t.Setenv("PUNK_DB_DSN", "unusable")
	t.Setenv("PUNK_AI_ENABLED", "invalid")
	t.Setenv("PUNK_URL", "http://127.0.0.1:1")
	t.Setenv("HOME", t.TempDir())
	for i := 0; i < 2; i++ {
		out, err := captureStdout(t, func() error { return run([]string{"demo"}) })
		if err != nil {
			t.Fatalf("demo: %v\n%s", err, out)
		}
		for _, want := range []string{"builder", "reviewer", "retrieved", "already claimed", "depends on", "handoff", "2/2 tasks done"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %s:\n%s", want, out)
			}
		}
	}
	if entries, err := os.ReadDir("."); err != nil || len(entries) > 0 {
		t.Fatalf("demo left files: %v (%v)", entries, err)
	}
	if err := run([]string{"demo", "--config", "real.yaml"}); err == nil {
		t.Fatal("demo must reject external configuration")
	}
}

// Check the stores behind the transcript. Acknowledging a message and
// finishing the task are separate writes by the receiving worker.
func TestDemoRecordedHandoff(t *testing.T) {
	db, err := store.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if _, err := db.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runDemo(ctx, db, &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	hits, err := memory.New(db, nil).Search(ctx, "demo", "receipts", 1)
	if err != nil || len(hits) != 1 {
		t.Fatalf("missing source fact: %v", err)
	}
	if !strings.Contains(out.String(), hits[0].CreatedAt.UTC().Format(time.RFC3339Nano)) {
		t.Errorf("source timestamp missing: %s", out.String())
	}
	var elapsed time.Duration
	for _, name := range []string{"Cross-session recall", "Verified handoff"} {
		match := regexp.MustCompile(name + ` after (\S+)`).FindStringSubmatch(out.String())
		if len(match) != 2 {
			t.Errorf("missing timing for %s in %s", name, out.String())
			continue
		}
		d, err := time.ParseDuration(match[1])
		if err != nil || d <= 0 || d < elapsed {
			t.Errorf("invalid elapsed time for %s: %s", name, match[1])
		}
		elapsed = d
	}
	reg := region.New(db, nil)
	board, err := taskboard.Build(ctx, memory.New(db, nil), reg, "demo")
	if err != nil || len(board.Members) != 2 || board.Counts.Done != 2 || strings.Join(board.Tasks[1].DependsOn, ",") != "build" {
		t.Fatalf("board: %+v, %v", board, err)
	}
	events, err := reg.Handoffs(ctx, "demo", 20)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range events {
		seen[e.Kind+" "+e.Actor+" "+e.Key] = true
	}
	for _, want := range []string{"claimed builder /tasks/build", "sent builder /tasks/review", "acknowledged reviewer /tasks/review", "claimed reviewer /tasks/review", "status reviewer /tasks/review", "released reviewer /tasks/review"} {
		if !seen[want] {
			t.Errorf("missing %q in %+v", want, events)
		}
	}
}
