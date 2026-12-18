package store

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBackupSQLiteRejectsOrphanedMemory(t *testing.T) {
	t.Setenv("PUNK_TEST_PG_DSN", "")
	db := openTest(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys=OFF;
		INSERT INTO memories (id, namespace_id, key, action, created_at)
		VALUES ('orphan', 72, '/plan', 'add', '2026-01-01T00:00:00.000000000Z');
		PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "invalid.db")
	if err := db.BackupSQLite(ctx, dst); err == nil {
		t.Error("accepted a snapshot with a missing parent namespace")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("failed backup left destination behind: %v", err)
	}
}

func TestBackupSQLiteRejectsUninitializedStore(t *testing.T) {
	db, err := Open("sqlite", filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.BackupSQLite(t.Context(), filepath.Join(t.TempDir(), "snap.db")); err == nil {
		t.Fatal("accepted a snapshot of an uninitialized database")
	}
}

func TestBackupSQLiteTreatsDestinationAsLiteralPath(t *testing.T) {
	t.Setenv("PUNK_TEST_PG_DSN", "")
	t.Chdir(t.TempDir())
	db := openTest(t)
	const dst = "file:backup.db"
	if runtime.GOOS == "windows" {
		t.Skip("colon in a filename is not portable to Windows")
	}
	if err := db.BackupSQLite(t.Context(), dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("backup.db"); !os.IsNotExist(err) {
		t.Errorf("unexpected write to URI target: %v", err)
	}
}
