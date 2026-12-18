package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCmdVerifyTransfer(t *testing.T) {
	t.Setenv("PUNK_DB_DSN", "")
	t.Setenv("PUNK_DB_DRIVER", "")
	cfg, _ := ingestConfig(t)
	runWithInput := func(name, input string) error {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "transfer")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := f.WriteString(input); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		old := os.Stdin
		os.Stdin = f
		defer func() { os.Stdin = old }()
		return run([]string{name, "--ns", "dest", "--config", cfg})
	}
	const legacy = `{"id":"x","key":"/plan","action":"add","body":"ready","created_at":"2026-01-01T00:00:00.000000000Z"}`
	warning, err := captureStderr(t, func() error { return runWithInput("import", legacy) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warning, "legacy") || !strings.Contains(warning, "expiry") {
		t.Errorf("missing warning about legacy losses: %q", warning)
	}
	out, err := captureStdout(t, func() error { return run([]string{"export", "--ns", "dest", "--config", cfg}) })
	if err != nil {
		t.Fatal(err)
	}
	if err := runWithInput("verify", out); err != nil {
		t.Fatalf("exact export rejected: %v", err)
	}
	for _, bad := range []string{"", legacy, strings.Replace(out, "ready", "changed", 1), out + out} {
		if err := runWithInput("verify", bad); err == nil {
			t.Errorf("accepted a different transfer: %q", bad)
		}
	}
}

func TestCmdVerifyBackup(t *testing.T) {
	t.Setenv("PUNK_DB_DSN", "")
	t.Setenv("PUNK_DB_DRIVER", "")
	cfg, _ := ingestConfig(t)
	dir := t.TempDir()
	snap := filepath.Join(dir, "backup #1.db")
	args := []string{"verify", "--backup", snap}
	if err := run(args); err == nil {
		t.Fatal("accepted missing backup")
	}
	if err := run([]string{"backup", "--config", cfg, "--out", snap}); err != nil {
		t.Fatal(err)
	}
	if err := run(args); err != nil {
		t.Fatalf("valid backup rejected: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("backup verification created extra files: %v (%v)", entries, err)
	}
	if err := os.Truncate(snap, 4096); err != nil {
		t.Fatal(err)
	}
	if err := run(args); err == nil {
		t.Fatal("accepted truncated backup")
	}
}
