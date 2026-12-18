package region

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hypervisor-io/punk-records/internal/store"
)

func TestRestoreArchivedMessagesHandlesIdempotencyCollision(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open("sqlite", filepath.Join(t.TempDir(), "restore-msg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	s := New(db, func() time.Time { return now })
	for _, a := range []string{"a", "b"} {
		if err := s.Register(ctx, "proj", a, ""); err != nil {
			t.Fatal(err)
		}
	}

	// Send and ACK an idempotent message, then archive it.
	m1, err := s.SendMessage(ctx, MessageInput{
		Namespace: "proj", Sender: "a", Recipient: "b", Body: "first", IdempotencyKey: "k1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AckMessages(ctx, "proj", "b", []string{m1.ID}); err != nil {
		t.Fatal(err)
	}
	if moved, err := s.ArchiveReadMessages(ctx, "proj", "proj-archive-20261028"); err != nil || moved != 1 {
		t.Fatalf("ArchiveReadMessages = %d %v, want 1", moved, err)
	}

	// MessageNamespaces must include the archive namespace even though it is not in regions.
	msgNS, err := s.MessageNamespaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(msgNS, "proj-archive-20261028") {
		t.Fatalf("MessageNamespaces = %v, want proj-archive-20261028 included", msgNS)
	}

	// Send a new message in live proj reusing the same (sender, idempotency_key).
	m2, err := s.SendMessage(ctx, MessageInput{
		Namespace: "proj", Sender: "a", Recipient: "b", Body: "second", IdempotencyKey: "k1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Restoring archived messages must succeed without violating agent_messages_idempotency,
	// preserving both m1 and m2 and keeping m2's live idempotency key intact.
	restored, err := s.RestoreArchivedMessages(ctx, "proj-archive-20261028", "proj")
	if err != nil {
		t.Fatalf("RestoreArchivedMessages failed on idempotency collision: %v", err)
	}
	if restored != 1 {
		t.Fatalf("restored = %d, want 1", restored)
	}
	msgs, err := s.ListMessages(ctx, "proj", MessageLogOptions{Limit: 10})
	if err != nil || len(msgs) != 2 {
		t.Fatalf("ListMessages = %+v err=%v, want 2 messages", msgs, err)
	}
	// Retry with k1 in proj still resolves to m2.
	retry, err := s.SendMessage(ctx, MessageInput{
		Namespace: "proj", Sender: "a", Recipient: "b", Body: "second", IdempotencyKey: "k1",
	})
	if err != nil || retry.ID != m2.ID {
		t.Fatalf("idempotency retry = %+v err=%v, want m2 (%s)", retry, err, m2.ID)
	}
}
