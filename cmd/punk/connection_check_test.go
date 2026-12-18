package main

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A real MCP handshake with independently selectable messaging capability.
// Health and namespace resolution are also available for HTTP-only clients.
func connectionServer(t *testing.T, messaging bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/v1/agent/namespace", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"namespace":"agent-probe"}`))
	})
	srv := mcp.NewServer(&mcp.Implementation{Name: "punk", Version: "test"}, nil)
	type result struct {
		Namespace string `json:"namespace"`
		Source    string `json:"source"`
	}
	add := func(name string) {
		mcp.AddTool(srv, &mcp.Tool{Name: name, Description: name}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, result, error) {
			return nil, result{"agent-probe", "default"}, nil
		})
	}
	add("whoami")
	if messaging {
		for _, name := range []string{"send_message", "read_messages", "ack_messages", "await_messages"} {
			add(name)
		}
	}
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func isolatedConnections(t *testing.T) {
	t.Helper()
	home, _ := doctorHomeFixture(t)
	for _, k := range []string{"CLINE_DIR", "CLINE_DATA_DIR", "CLINE_MCP_SETTINGS_PATH", "PUNK_MESSAGING", "COPILOT_HOME", "CODEX_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
}

func TestVerifyRequestedMessaging(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, false)
	for _, client := range []string{"opencode", "claude-code", "cursor", "antigravity", "copilot", "hermes", "cline", "codex", "verify"} {
		t.Run(client, func(t *testing.T) {
			args := []string{"connect", client, "--url", ts.URL, "--messaging"}
			if client != "verify" {
				args = append(args, "--no-skill", "--no-shell-env", "--verify")
			}
			out, err := captureStdout(t, func() error { return run(args) })
			if err == nil || !strings.Contains(err.Error(), "send_message") || !strings.Contains(err.Error(), "PUNK_MESSAGING") || strings.Contains(out, "punk: verified:") {
				t.Fatalf("%s must reject missing messaging tools before reporting success: err=%v\n%s", client, err, out)
			}
		})
	}
}

func TestOpenCodeVerifyAdvice(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, true)
	for _, flag := range []string{"--messaging", ""} {
		args := []string{"connect", "opencode", "--url", ts.URL, "--no-skill", "--no-shell-env", "--verify"}
		if flag != "" {
			args = append(args, flag)
		}
		out, err := captureStdout(t, func() error { return run(args) })
		if err != nil || strings.Contains(strings.ToLower(out), "codex") || !strings.Contains(out, "send_message") || !strings.Contains(out, "agent-probe") || !strings.Contains(out, "punk doctor opencode") {
			t.Fatalf("OpenCode verification should describe the probed endpoint and installed messaging default: err=%v\n%s", err, out)
		}
	}
}

func TestDoctorClientInstallations(t *testing.T) {
	ts := connectionServer(t, true)
	for _, client := range []string{"opencode", "claude-code", "cursor", "antigravity", "copilot", "openclaw", "cline", "pi"} {
		t.Run(client, func(t *testing.T) {
			isolatedConnections(t)
			args := []string{"connect", client, "--url", ts.URL, "--no-skill", "--no-shell-env"}
			doctor := []string{"doctor", client, "--url", ts.URL}
			if client != "openclaw" {
				args = append(args, "--project")
				doctor = append(doctor, "--project")
			}
			if client != "pi" && client != "openclaw" {
				args = append(args, "--messaging")
			}
			out, err := captureStdout(t, func() error { return run(doctor) })
			if err == nil || !strings.Contains(out, "FAIL config:") {
				t.Fatalf("missing install: %v\n%s", err, out)
			}
			if out, err := captureStdout(t, func() error { return run(args) }); err != nil {
				t.Fatalf("connect: %v\n%s", err, out)
			}
			out, err = captureStdout(t, func() error { return run(doctor) })
			if err != nil || !strings.Contains(out, "PASS config:") || !strings.Contains(out, "PASS server:") || strings.Contains(strings.ToLower(out), "codex") {
				t.Fatalf("doctor: %v\n%s", err, out)
			}
			if client == "pi" {
				if !strings.Contains(out, "agent-probe") || strings.Contains(out, "PASS mcp:") {
					t.Fatalf("pi needs HTTP namespace verification: %s", out)
				}
			} else if !strings.Contains(out, "PASS mcp:") {
				t.Fatalf("doctor did not inspect MCP config: %s", out)
			}
			if client != "pi" && client != "openclaw" && !strings.Contains(out, "send_message") {
				t.Fatalf("missing messaging check: %s", out)
			}
		})
	}
}

func TestDoctorOpenCodeChecksPluginAndServer(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, false)
	if _, err := captureStdout(t, func() error {
		return run([]string{"connect", "opencode", "--no-skill", "--no-shell-env", "--url", ts.URL, "--messaging"})
	}); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		out, err := captureStdout(t, func() error { return run([]string{"doctor", "opencode", "--url", ts.URL}) })
		if err == nil || !strings.Contains(out, want) || strings.Contains(out, "DO_NOT_PRINT") {
			t.Fatalf("want %s: %v\n%s", want, err, out)
		}
	}
	check("FAIL messaging:")
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "opencode")
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), []byte(`{"mcp":{"punk":{"type":"remote","url":"https://example.invalid/mcp","headers":{"Authorization":"Bearer DO_NOT_PRINT"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	check("FAIL mcp:")
	if err := os.Remove(filepath.Join(dir, "plugins", "punk-memory.js")); err != nil {
		t.Fatal(err)
	}
	check("FAIL config:")
}

func TestDoctorRequiresLocalOptInAndCompleteInbox(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, true)
	check := func(client string) {
		t.Helper()
		out, err := captureStdout(t, func() error { return run([]string{"doctor", client, "--messaging", "--url", ts.URL}) })
		if err == nil || !strings.Contains(out, "FAIL messaging:") {
			t.Fatalf("incomplete %s messaging passed: %v\n%s", client, err, out)
		}
	}
	for _, client := range []string{"codex", "hermes", "opencode", "openclaw", "pi", "cursor"} {
		if _, err := captureStdout(t, func() error { return run([]string{"connect", client, "--no-skill", "--no-shell-env", "--url", ts.URL}) }); err != nil {
			t.Fatal(err)
		}
		check(client)
	}
	if _, err := captureStdout(t, func() error {
		return run([]string{"connect", "cursor", "--no-skill", "--no-shell-env", "--messaging", "--url", ts.URL})
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(os.Getenv("HOME"), ".cursor", "hooks.json")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the stop hook in place but remove the sessionStart inbox entry.
	partial := strings.Replace(string(src), "hook inbox --client cursor --mode context", "hook inbox --client other --mode context", 1)
	if err := os.WriteFile(path, []byte(partial), 0600); err != nil {
		t.Fatal(err)
	}
	check("cursor")
}

func TestDoctorOpenCodeRejectsBrokenRemote(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, true)
	if _, err := captureStdout(t, func() error {
		return run([]string{"connect", "opencode", "--no-skill", "--no-shell-env", "--url", ts.URL})
	}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "opencode")
	path := filepath.Join(dir, "opencode.json")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(src), `"remote"`, `"local"`, 1)
	if err := os.WriteFile(path, []byte(broken), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return run([]string{"doctor", "opencode", "--url", ts.URL}) })
	if err == nil || !strings.Contains(out, "FAIL mcp:") {
		t.Fatalf("bad MCP transport passed: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugins", "punk-memory.js"), []byte("// managed by punk connect opencode\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return run([]string{"doctor", "opencode", "--url", ts.URL}) })
	if err == nil || !strings.Contains(out, "FAIL config:") {
		t.Fatalf("truncated plugin passed: %v\n%s", err, out)
	}
}

func TestVerifyReadsRetainedInboxChoice(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, false)
	for _, client := range []string{"claude-code", "cursor", "antigravity", "copilot", "hermes", "cline", "codex"} {
		t.Run(client, func(t *testing.T) {
			args := []string{"connect", client, "--no-shell-env", "--no-skill", "--url", ts.URL}
			if _, err := captureStdout(t, func() error { return run(append(args, "--messaging")) }); err != nil {
				t.Fatal(err)
			}
			out, err := captureStdout(t, func() error { return run(append(args, "--verify")) })
			if err == nil || !strings.Contains(err.Error(), "send_message") {
				t.Fatalf("reconnect skipped enabled inbox: %v\n%s", err, out)
			}
		})
	}
}

func TestConnectReportsFailureStage(t *testing.T) {
	isolatedConnections(t)
	ts := connectionServer(t, false)
	for _, tc := range []struct {
		args  []string
		stage string
	}{
		{[]string{"--url", "://oops"}, "setup failed"},
		{[]string{"--url", ts.URL, "--messaging", "--verify"}, "verification failed"},
		{[]string{"--url", ts.URL, "--api-key-env", "NO_SUCH_PUNK_KEY", "--verify"}, "verification failed"},
	} {
		_, err := captureStdout(t, func() error {
			return run(append([]string{"connect", "opencode", "--no-shell-env", "--no-skill"}, tc.args...))
		})
		if err == nil || !strings.Contains(err.Error(), tc.stage) {
			t.Errorf("%v: wanted %s, got %v", tc.args, tc.stage, err)
		}
	}
}

// Compare the public matrix with the flags that each connector accepts.
// A new client or changed installation option must stay discoverable.
func TestReadmeClientCapabilities(t *testing.T) {
	raw, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(raw), "| Target | Capture hooks |")
	if !ok {
		t.Fatal("missing client matrix")
	}
	table, _, _ = strings.Cut(table, "\n\n")
	_, names, _ := strings.Cut(usage, "(connect ")
	names, _, _ = strings.Cut(names, " ")
	for _, name := range strings.Split(names, "|") {
		help, err := captureStderr(t, func() error { return cmdConnectTarget(name, []string{"--help"}) })
		if !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("missing help for %s: %v", name, err)
		}
		_, row, found := strings.Cut(table, "| "+name+" |")
		row, _, _ = strings.Cut(row, "\n")
		if !found {
			t.Errorf("missing client %s", name)
			continue
		}
		for _, opt := range []string{"messaging", "wake", "project", "verify"} {
			if strings.Contains(help, "\n  -"+opt+"\n") != strings.Contains(row, "--"+opt) {
				t.Errorf("%s: --%s differs between help and matrix", name, opt)
			}
		}
	}
}

func TestVerifyProjectNamespaceAdvice(t *testing.T) {
	ts := connectionServer(t, true)
	for _, client := range []string{"antigravity", "claude-code", "cursor"} {
		t.Run(client, func(t *testing.T) {
			isolatedConnections(t)
			out, err := captureStdout(t, func() error {
				return run([]string{"connect", client, "--url", ts.URL, "--no-skill", "--no-shell-env", "--verify"})
			})
			if err != nil || strings.Contains(strings.ToLower(out), "codex") || !strings.Contains(out, "punk connect "+client+" --project") {
				t.Fatalf("expected advice for %s when the namespace differs: %v\n%s", client, err, out)
			}
		})
	}
}
