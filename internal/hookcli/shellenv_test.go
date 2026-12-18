package hookcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteShellEnv(t *testing.T) {
	home := t.TempDir()
	env := filepath.Join(home, ".punk", "env")
	bashrc := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(bashrc, []byte("export FOO=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := WriteShellEnv(env, ShellRCFiles(home), "http://localhost:9090", "prk_it's")
	if err != nil || !res.EnvChanged || len(res.RCChanged) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if fi, _ := os.Stat(env); fi.Mode().Perm() != 0o600 {
		t.Fatalf("env mode %v, want 0600", fi.Mode().Perm())
	}
	rc, _ := os.ReadFile(bashrc)
	if !strings.HasPrefix(string(rc), "export FOO=1\n\n# >>> punk >>>") || strings.Contains(string(rc), "prk_") {
		t.Fatalf("bashrc must keep its content, gain only the source block, never the key:\n%s", rc)
	}
	// The rendered file is valid sh and round-trips a quote in the key.
	if sh, err := exec.LookPath("sh"); err == nil {
		out, err := exec.Command(sh, "-c", `. "$0" && printf '%s|%s' "$PUNK_URL" "$PUNK_API_KEY"`, env).CombinedOutput()
		if err != nil || string(out) != "http://localhost:9090|prk_it's" {
			t.Fatalf("sourced env = %q, %v", out, err)
		}
	}
	// Idempotent; a new key rewrites only the env file.
	if res, err := WriteShellEnv(env, ShellRCFiles(home), "http://localhost:9090", "prk_it's"); err != nil || res.EnvChanged || len(res.RCChanged) != 0 {
		t.Fatalf("rerun changed something: %+v %v", res, err)
	}
	if res, err := WriteShellEnv(env, ShellRCFiles(home), "http://h:9090", ""); err != nil || !res.EnvChanged || len(res.RCChanged) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(env); strings.Contains(string(b), "PUNK_API_KEY") {
		t.Fatalf("keyless server must not export a key:\n%s", b)
	}
	// zshrc only when it exists; a hand-written env file is refused.
	if got := ShellRCFiles(home); len(got) != 1 {
		t.Fatalf("rc files %v", got)
	}
	other := filepath.Join(home, "other-env")
	if err := os.WriteFile(other, []byte("export X=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteShellEnv(other, nil, "http://h", ""); err == nil {
		t.Fatal("overwrote an env file punk did not write")
	}
}

func TestShellQuoteAndEnvPathQuoting(t *testing.T) {
	home := t.TempDir()
	env := filepath.Join(home, "dir ' $(id);x", "env")
	bashrc := filepath.Join(home, ".bashrc")
	if _, err := WriteShellEnv(env, []string{bashrc}, "https://punk.example.com", "prk_it's;$(id)"); err != nil {
		t.Fatal(err)
	}
	rc, err := os.ReadFile(bashrc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rc), ShellQuote(env)) {
		t.Fatalf("bashrc did not single-quote envPath: %s", rc)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		out, err := exec.Command(sh, "-c", `. "$0" && printf '%s|%s' "$PUNK_URL" "$PUNK_API_KEY"`, bashrc).CombinedOutput()
		if err != nil || string(out) != "https://punk.example.com|prk_it's;$(id)" {
			t.Fatalf("sourced bashrc = %q, %v", out, err)
		}
	}
	if got := ShellQuote(""); got != "''" {
		t.Fatalf("ShellQuote(\"\") = %q, want ''", got)
	}
}

func TestShellEnvOmitsCleartextRemoteAPIKey(t *testing.T) {
	for _, tc := range []struct {
		url     string
		wantKey bool
	}{
		{"http://remote.example:9090", false},
		{"HTTP://10.0.0.5:9090", false},
		{"https://remote.example:9090", true},
		{"http://localhost:9090", true},
		{"http://127.0.0.1:9090", true},
		{"http://[::1]:9090", true},
	} {
		content := ShellEnvContent(tc.url, "prk_secret")
		hasKey := strings.Contains(content, "PUNK_API_KEY")
		if hasKey != tc.wantKey {
			t.Errorf("ShellEnvContent(%q): hasKey=%v want %v\n%s", tc.url, hasKey, tc.wantKey, content)
		}
		if !strings.Contains(content, "export PUNK_URL=") {
			t.Errorf("ShellEnvContent(%q) missing PUNK_URL:\n%s", tc.url, content)
		}
	}
}

func TestRemoveShellEnv(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing-env")
	removed, err := RemoveShellEnv(missing)
	if err != nil || removed {
		t.Fatalf("missing: removed=%v err=%v", removed, err)
	}

	managed := filepath.Join(dir, "managed-env")
	if _, err := WriteShellEnv(managed, nil, "https://punk.example.com", "prk_1"); err != nil {
		t.Fatal(err)
	}
	removed, err = RemoveShellEnv(managed)
	if err != nil || !removed {
		t.Fatalf("managed: removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(managed); !os.IsNotExist(err) {
		t.Fatalf("managed env file still exists after RemoveShellEnv")
	}

	foreign := filepath.Join(dir, "foreign-env")
	if err := os.WriteFile(foreign, []byte("export FOO=bar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err = RemoveShellEnv(foreign)
	if err != nil || removed {
		t.Fatalf("foreign: removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign env file was removed or altered: %v", err)
	}
}
