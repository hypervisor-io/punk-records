package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/region"
	"github.com/hypervisor-io/punk-records/internal/store"
	"github.com/hypervisor-io/punk-records/internal/taskboard"
)

// The demo deliberately bypasses config, saved credentials and the network.
// Each scripted worker has its own view of the same transient database.
func cmdDemo(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: punk demo")
	}
	started := time.Now()
	db, err := store.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.MigrateUp(ctx); err != nil {
		return err
	}
	return runDemo(ctx, db, os.Stdout, started)
}

func runDemo(ctx context.Context, db *store.DB, out io.Writer, started time.Time) error {
	const ns = "demo"
	const builder, reviewer = "builder", "reviewer"
	const first, second = "/tasks/build", "/tasks/review"
	const decision = "Retain checkout receipts for 30 days."
	buildMem, reviewMem := memory.New(db, nil), memory.New(db, nil)
	buildTeam, reviewTeam := region.New(db, nil), region.New(db, nil)

	fmt.Fprintln(out, "Two scripted agents in a temporary SQLite database. No server or model required.")
	if err := buildTeam.Register(ctx, ns, builder, "worker"); err != nil {
		return err
	}
	if err := reviewTeam.Register(ctx, ns, reviewer, "worker"); err != nil {
		return err
	}
	for _, fact := range []struct{ key, body string }{
		{"/decisions/retention", decision},
		{first, "Set the checkout retention period"},
		{second, "Check the retention period against the decision\ndepends_on: build"},
	} {
		if _, err := buildMem.Write(ctx, memory.WriteInput{Namespace: ns, Key: fact.key, Body: fact.body, Writer: builder}); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "1. %s saved a decision. %s\n", builder, decision)
	board, err := taskboard.Build(ctx, reviewMem, reviewTeam, ns)
	if err != nil {
		return err
	}
	if len(board.Members) != 2 || board.Next != "build" || len(board.Tasks) != 2 || board.Tasks[1].Ready {
		return errors.New("expected two members and only the build task ready")
	}
	fmt.Fprintf(out, "2. The board offers %s first. Review depends on build.\n", board.Next)
	if _, err := buildTeam.ClaimWork(ctx, ns, first, builder, time.Minute); err != nil {
		return err
	}
	_, err = reviewTeam.ClaimWork(ctx, ns, first, reviewer, time.Minute)
	var conflict *region.ErrClaimed
	if !errors.As(err, &conflict) || conflict.Holder != builder {
		return fmt.Errorf("expected a conflicting claim for %s, got %v", first, err)
	}
	fmt.Fprintf(out, "3. %s tried to claim the same task. %s was already claimed by %s.\n", reviewer, conflict.Key, conflict.Holder)
	if _, err := buildMem.Write(ctx, memory.WriteInput{Namespace: ns, Key: first + "/status", Body: "done: set checkout retention to 30 days", Writer: builder}); err != nil {
		return err
	}
	if err := buildTeam.ReleaseWork(ctx, ns, first, builder); err != nil {
		return err
	}
	msg, err := buildTeam.SendMessage(ctx, region.MessageInput{Namespace: ns, Sender: builder, Recipient: reviewer, TaskID: "review", Body: "Build complete. Check the receipts policy."})
	if err != nil {
		return err
	}
	inbox, err := reviewTeam.ReadMessages(ctx, ns, reviewer, 1)
	if err != nil {
		return err
	}
	if len(inbox) != 1 || inbox[0].ID != msg.ID || inbox[0].Sender != builder {
		return errors.New("reviewer did not receive the handoff")
	}
	acked, err := reviewTeam.AckMessages(ctx, ns, reviewer, []string{inbox[0].ID})
	if err != nil {
		return err
	}
	if acked != 1 {
		return errors.New("expected the reviewer to acknowledge one message")
	}
	fmt.Fprintf(out, "4. %s acknowledged the handoff from %s. %s\n", reviewer, inbox[0].Sender, inbox[0].Body)
	board, err = taskboard.Build(ctx, reviewMem, reviewTeam, ns)
	if err != nil {
		return err
	}
	if board.Next != "review" || board.Next != inbox[0].TaskID {
		return errors.New("review did not become ready after build")
	}
	if _, err := reviewTeam.ClaimWork(ctx, ns, second, reviewer, time.Minute); err != nil {
		return err
	}
	hits, err := reviewMem.Search(ctx, ns, "receipts", 1)
	if err != nil {
		return err
	}
	if len(hits) != 1 || hits[0].Body != decision || hits[0].Writer != builder {
		return errors.New("reviewer could not retrieve the builder's decision")
	}
	fmt.Fprintf(out, "5. %s claimed %s and retrieved %s's decision. %s\n", reviewer, board.Next, hits[0].Writer, hits[0].Body)
	fmt.Fprintf(out, "   Cross-session recall after %s (source %s saved %s)\n", time.Since(started), hits[0].Key, hits[0].CreatedAt.UTC().Format(time.RFC3339Nano))
	if _, err := reviewMem.Write(ctx, memory.WriteInput{Namespace: ns, Key: second + "/status", Body: "done: retention matches the decision", Writer: reviewer}); err != nil {
		return err
	}
	if err := reviewTeam.ReleaseWork(ctx, ns, second, reviewer); err != nil {
		return err
	}
	board, err = taskboard.Build(ctx, buildMem, buildTeam, ns)
	if err != nil {
		return err
	}
	if board.Counts.Done != 2 || board.Counts.Total != 2 || board.Next != "" || board.Tasks[0].Holder != "" || board.Tasks[1].Holder != "" {
		return errors.New("expected two completed tasks and no active claims")
	}
	fmt.Fprintf(out, "6. %d/%d tasks done. Both claims released.\n", board.Counts.Done, board.Counts.Total)
	fmt.Fprintf(out, "   Verified handoff after %s (elapsed time for this local run)\n", time.Since(started))
	return nil
}
