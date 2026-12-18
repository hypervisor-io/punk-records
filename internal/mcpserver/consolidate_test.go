package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hypervisor-io/punk-records/internal/authz"
	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
)

func callConsolidate(t *testing.T, cs *mcp.ClientSession, args map[string]any) (consolidateOut, *mcp.CallToolResult) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "consolidate", Arguments: args})
	if err != nil {
		t.Fatalf("consolidate %v: %v", args, err)
	}
	var out consolidateOut
	if !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("consolidate output: %v", err)
		}
	}
	return out, res
}

// TestConsolidateToolDigestAndApply walks /punk-consolidate end to end:
// overview, a facts page, a messages page, the confirm guard, then apply
// - summary and open work stay live, everything else and the read mail
// move to the archive, unread mail stays, and the namespace is marked.
func TestConsolidateToolDigestAndApply(t *testing.T) {
	var mem *memory.Store
	cs, reg := unreadSession(t, "user@host", "", func(d *Deps) { mem = d.Mem })
	ctx := context.Background()
	for k, v := range map[string]string{
		"/tasks/A": "Ship it", "/tasks/A/status": "done: abc shipped",
		"/tasks/B": "Docs", "/decisions/x": "use WAL", "/plan/summary": "the plan",
	} {
		if _, err := mem.Write(ctx, memory.WriteInput{Namespace: "proj", Key: k, Body: v, Writer: "planner"}); err != nil {
			t.Fatal(err)
		}
	}
	seedUnread(t, reg, "proj", "w1", "planner", 2)
	msgs, err := reg.ListMessages(ctx, "proj", region.MessageLogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.AckMessages(ctx, "proj", "planner", []string{msgs[0].ID}); err != nil {
		t.Fatal(err)
	}

	ov, _ := callConsolidate(t, cs, map[string]any{"namespace": "proj"})
	o := ov.Overview
	if o == nil || o.LiveKeys != 5 || strings.Join(o.OpenTasks, ",") != "B" || o.Messages == nil || o.Messages.Total != 2 || o.Messages.Unread != 1 {
		t.Fatalf("overview = %+v", o)
	}
	if !strings.HasPrefix(o.Plan.Archive, "proj-archive-") || o.Plan.KeepKeys != 1 {
		t.Fatalf("plan = %+v", o.Plan)
	}
	fp, _ := callConsolidate(t, cs, map[string]any{"namespace": "proj", "section": "facts", "prefix": "/decisions/"})
	if len(fp.Facts) != 1 || fp.Facts[0].Key != "/decisions/x" || fp.NextCursor != "" {
		t.Fatalf("facts page = %+v", fp)
	}
	mp, _ := callConsolidate(t, cs, map[string]any{"namespace": "proj", "section": "messages"})
	if len(mp.Messages) != 2 || !strings.Contains(mp.Note, "untrusted") {
		t.Fatalf("messages page = %+v", mp)
	}

	if _, res := callConsolidate(t, cs, map[string]any{"namespace": "proj", "action": "apply", "summary": "# S", "confirm": "other"}); !res.IsError {
		t.Fatal("apply without a matching confirm must fail")
	}
	if _, res := callConsolidate(t, cs, map[string]any{"namespace": "", "action": "digest"}); !res.IsError {
		t.Fatal("an empty namespace must fail, never fall back to the session's")
	}

	ap, res := callConsolidate(t, cs, map[string]any{"namespace": "proj", "action": "apply", "summary": "# Summary\nall done", "confirm": "proj"})
	if res.IsError || ap.Result == nil || ap.Result.MovedMessages != 1 {
		t.Fatalf("apply = %+v %v", ap.Result, textItems(res))
	}
	keys, _ := mem.ListKeys(ctx, "proj", "/")
	if got := strings.Join(keys, ","); got != "/consolidated/status,/consolidated/summary,/tasks/B" {
		t.Fatalf("live after apply = %s", got)
	}
	archived, _ := mem.ListKeys(ctx, ap.Result.Archive, "/")
	if got := strings.Join(archived, ","); got != "/archive/source,/decisions/x,/plan/summary,/tasks/A,/tasks/A/status" {
		t.Fatalf("archive = %s", got)
	}
	left, _ := reg.ListMessages(ctx, "proj", region.MessageLogOptions{})
	if len(left) != 1 || left[0].AckedAt != "" {
		t.Fatalf("messages left = %+v, want only the unread one", left)
	}
	marks, err := mem.NamespaceMarks(ctx)
	if err != nil || marks["proj"].ConsolidatedAt.IsZero() || !marks[ap.Result.Archive].Archive {
		t.Fatalf("marks = %+v %v", marks, err)
	}
}

func TestConsolidateEnforcesArchiveWriteAndReadGate(t *testing.T) {
	g := mcpAuthzRigNew(t, true)
	ctx := context.Background()
	for k, v := range map[string]string{
		"/decisions/x": "secret",
		"/tasks/B":     "open work",
		"/plan/summary": "plan",
	} {
		if _, err := g.mem.Write(ctx, memory.WriteInput{Namespace: "ns-a", Key: k, Body: v}); err != nil {
			t.Fatal(err)
		}
	}

	alice := g.connect(t)
	ov, res := callConsolidate(t, alice, map[string]any{"namespace": "ns-a"})
	if res.IsError || ov.Overview == nil || ov.Overview.Plan == nil {
		t.Fatalf("digest overview failed: err=%v out=%v", res.IsError, text(t, res))
	}
	archiveNS := ov.Overview.Plan.Archive

	// Alice has read+write on ns-a only (not on archiveNS): apply must deny.
	if out, denied, _ := call(t, alice, "consolidate", map[string]any{
		"namespace": "ns-a", "action": "apply", "summary": "# Summary", "confirm": "ns-a",
	}); !denied {
		t.Fatalf("consolidate apply without write on %s must be denied, got %s", archiveNS, out)
	}
	if keys, err := g.mem.ListKeys(ctx, "ns-a", "/"); err != nil || len(keys) != 3 {
		t.Fatalf("denied consolidate apply mutated ns-a keys: %v (%v)", keys, err)
	}

	// Bob has write-only on ns-a + write on archiveNS (NO read on ns-a): apply
	// succeeds, and KeptKeys / OpenTasks must be omitted behind OpRead.
	bobTok, err := g.keys.Create(ctx, "bob-write", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.az.Grant(ctx, "bob", "ns-a", authz.OpWrite); err != nil {
		t.Fatal(err)
	}
	if err := g.az.Grant(ctx, "bob", archiveNS, authz.OpWrite); err != nil {
		t.Fatal(err)
	}
	g.token = bobTok
	bob := g.connect(t)

	ap, apRes := callConsolidate(t, bob, map[string]any{
		"namespace": "ns-a", "action": "apply", "summary": "# Approved", "confirm": "ns-a",
	})
	if apRes.IsError || ap.Result == nil || ap.Result.Archive != archiveNS {
		t.Fatalf("write-authorized consolidate apply failed: %s", text(t, apRes))
	}
	if len(ap.Result.KeptKeys) != 0 || len(ap.Result.OpenTasks) != 0 {
		t.Fatalf("write-only caller leaked kept_keys/open_tasks without OpRead: %+v", ap.Result)
	}
	if !strings.Contains(ap.Note, "omitted") {
		t.Fatalf("expected omission note for write-only caller, got %q", ap.Note)
	}
}
