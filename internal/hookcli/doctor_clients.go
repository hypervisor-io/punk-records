package hookcli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Inspect only the selected scope. Never run commands or load credentials
// or network destinations from client files (which may be checked in).
type doctorFiles struct {
	capture string
	mcp     string
}

func clientFiles(client string, o DoctorOptions) (doctorFiles, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return doctorFiles{}, err
	}
	root := home
	if o.Project {
		root = o.Dir
	}
	var f doctorFiles
	switch client {
	case "claude-code":
		f.capture = filepath.Join(root, ".claude", "settings.json")
		f.mcp = filepath.Join(home, ".claude.json")
		if o.Project {
			f.mcp = filepath.Join(root, ".mcp.json")
		}
	case "cursor":
		f.capture = filepath.Join(root, ".cursor", "hooks.json")
		f.mcp = filepath.Join(root, ".cursor", "mcp.json")
	case "antigravity":
		dir := filepath.Join(home, ".gemini", "config")
		if o.Project {
			dir = filepath.Join(root, ".agents")
		}
		f.capture = filepath.Join(dir, "hooks.json")
		f.mcp = filepath.Join(dir, "mcp_config.json")
	case "copilot":
		dir := os.Getenv("COPILOT_HOME")
		if dir == "" {
			dir = filepath.Join(root, ".copilot")
		}
		f.capture = filepath.Join(dir, "hooks", "punk.json")
		if o.Project {
			f.capture = filepath.Join(root, ".github", "hooks", "punk.json")
		}
		f.mcp = filepath.Join(dir, "mcp-config.json")
	case "cline":
		f.capture = filepath.Join(root, "Documents", "Cline", "Hooks")
		if o.Project {
			f.capture = filepath.Join(root, ".clinerules", "hooks")
		}
		f.mcp = ClineMCPSettingsPath(home)
	case "pi":
		dir := filepath.Join(home, ".pi", "agent")
		if o.Project {
			dir = filepath.Join(root, ".pi")
		}
		f.capture = filepath.Join(dir, "extensions", "punk-memory.ts")
	case "openclaw":
		f.mcp = filepath.Join(home, ".openclaw", "config.json")
		if o.ConfigPath != "" {
			f.mcp = o.ConfigPath
		}
		f.capture = filepath.Join(filepath.Dir(f.mcp), "plugins", OpenClawPluginID, "index.js")
		return f, nil
	case "opencode":
		f.capture, f.mcp = OpenCodePaths(o.Project, os.Getenv("XDG_CONFIG_HOME"), home)
		if o.Project {
			f.capture = filepath.Join(o.Dir, f.capture)
			f.mcp = filepath.Join(o.Dir, f.mcp)
		}
		if o.ConfigPath != "" {
			f.mcp = o.ConfigPath
			f.capture = filepath.Join(filepath.Dir(f.mcp), "plugins", "punk-memory.js")
		} else {
			f.mcp, err = ResolveOpenCodeConfigPath(f.mcp)
		}
		return f, err
	}
	if o.ConfigPath != "" {
		f.capture = o.ConfigPath
		// An arbitrary hook path doesn't identify a separate MCP file.
		f.mcp = ""
	}
	return f, nil
}

func (r *DoctorReport) add(status, name, format string, args ...any) {
	r.Checks = append(r.Checks, DoctorCheck{Status: status, Name: name, Message: fmt.Sprintf(format, args...)})
}

// Doctor inspects static artifacts separately from probing the CLI's
// resolved server. Neither can establish that a running client loaded them.
func doctorClient(ctx context.Context, client string, o DoctorOptions) (DoctorReport, error) {
	rep := DoctorReport{Client: client}
	f, err := clientFiles(client, o)
	if err != nil {
		rep.add(DoctorFail, "config", "cannot resolve %s files: %v", client, err)
		return rep, nil
	}
	server, resolveErr := ResolveServer(o.URLFlag)
	wiring, installErr := inspectClient(client, f, server.URL)
	if installErr != nil {
		rep.add(DoctorFail, "config", "%v. Check the installation with punk connect %s", installErr, client)
	} else {
		rep.add(DoctorPass, "config", "%s in %s", wiring.detail, f.capture)
	}
	if client != "pi" {
		rep.inspectMCP(f.mcp, server.URL)
	}
	ok := doctorCredentialsCheck(rep.add, o.URLFlag, server, resolveErr, "", "")
	doctorServerCheck(ctx, rep.add, server.URL, server.APIKey, ok)
	if client == "pi" && ok {
		ns, err := VerifyHTTP(ctx, server.URL, server.APIKey, o.Dir)
		if err != nil {
			rep.add(DoctorFail, "http", "namespace lookup failed: %v", err)
		} else {
			rep.add(DoctorPass, "http", "HTTP namespace lookup returned %s for %s. A project extension may pin another namespace.", ns, o.Dir)
		}
	}
	switch {
	case installErr != nil:
		rep.add(DoctorWarn, "messaging", "cannot determine local wiring")
	case wiring.missingInbox != "":
		rep.add(DoctorFail, "messaging", "missing inbox hook for %s. %s", wiring.missingInbox, wiring.enable)
	case !wiring.messaging:
		status := DoctorPass
		if o.Messaging {
			status = DoctorFail
		}
		rep.add(status, "messaging", "delivery not configured. %s", wiring.enable)
	case client == "pi":
		rep.add(DoctorWarn, "messaging", "PUNK_MESSAGING=1 in this shell. Pi uses native HTTP tools. Check the running extension for inbox delivery.")
	case !ok:
		rep.add(DoctorFail, "messaging", "cannot check server tools without a usable URL")
	default:
		tools, err := doctorListTools(ctx, mcpEndpoint(server.URL), server.APIKey)
		if err != nil {
			rep.add(DoctorFail, "messaging", "listing MCP tools failed: %v", err)
		} else if names, err := CheckMessagingTools(tools); err != nil {
			rep.add(DoctorFail, "messaging", "%v", err)
		} else {
			rep.add(DoctorPass, "messaging", "server advertises %s. Live delivery was not tested.", names)
		}
	}
	doctorDiagnosticCheck(ctx, rep.add, server.URL, server.APIKey, o.Dir, ok, client, wiring.pin)
	return rep, nil
}

type clientWiring struct {
	detail, enable, pin, missingInbox string
	messaging                         bool
}

func inspectClient(client string, f doctorFiles, serverURL string) (clientWiring, error) {
	w := clientWiring{enable: "Run punk connect " + client + " --messaging"}
	inbox := map[string]bool{}
	var required []string
	switch client {
	case "pi", "opencode", "openclaw":
		src, err := os.ReadFile(f.capture)
		if err != nil {
			return w, err
		}
		marker := map[string]string{"pi": piExtensionMarker, "opencode": openCodePluginMarker, "openclaw": openClawPluginMarker}[client]
		if !bytes.HasPrefix(src, []byte(marker+"\n")) && !bytes.HasPrefix(src, []byte(marker+"\r\n")) {
			return w, fmt.Errorf("missing managed marker in %s", f.capture)
		}
		if !bytes.Contains(src, []byte("const punkConnection = punkResolveConnection(")) {
			return w, fmt.Errorf("missing connection setup in %s", f.capture)
		}
		w.detail = "managed " + client + " plugin marker and connection setup"
		w.messaging = os.Getenv("PUNK_MESSAGING") == "1"
		if client == "opencode" {
			installed := bytes.Contains(src, []byte(openCodeMessagingOnLine))
			w.detail += fmt.Sprintf(" (messaging default %t)", installed)
			if os.Getenv("PUNK_MESSAGING") == "" {
				w.messaging = installed
			}
			if os.Getenv("PUNK_MESSAGING") != "" && !w.messaging {
				w.enable = "PUNK_MESSAGING in this shell overrides the plugin default. Check the OpenCode environment."
			}
		} else {
			w.enable = "Start " + client + " with PUNK_MESSAGING=1. This check sees only the current shell."
		}
		if client == "openclaw" {
			cfg, _, err := loadSettings(f.mcp)
			if err != nil {
				return w, err
			}
			plugins, _ := cfg["plugins"].(map[string]any)
			entries, _ := plugins["entries"].(map[string]any)
			p, _ := entries[OpenClawPluginID].(map[string]any)
			hooks, _ := p["hooks"].(map[string]any)
			if plugins["enabled"] != true || p["enabled"] != true || hooks["allowConversationAccess"] != true || hooks["allowPromptInjection"] != true {
				return w, fmt.Errorf("plugin or its required permissions disabled in %s", f.mcp)
			}
		}
	case "cline":
		required = []string{"TaskStart", "UserPromptSubmit"}
		for _, ev := range clineHookEvents {
			name := ev
			if runtime.GOOS == "windows" {
				name += ".ps1"
			}
			path := filepath.Join(f.capture, name)
			st, err := os.Lstat(path)
			if err != nil {
				return w, err
			}
			if !st.Mode().IsRegular() || (runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0) {
				return w, fmt.Errorf("disabled or non-regular Cline hook %s", path)
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return w, err
			}
			cmd := strings.ReplaceAll(string(src), "'", "")
			if !strings.Contains(cmd, clineHookMarker) || !strings.Contains(cmd, " hook --from cline --url ") {
				return w, fmt.Errorf("missing managed Cline hook in %s", path)
			}
			if err := w.checkCommand(cmd, serverURL); err != nil {
				return w, fmt.Errorf("%s: %w", path, err)
			}
			if strings.Contains(cmd, " --messaging") {
				inbox[ev] = true
			}
		}
		w.detail = "managed Cline file hooks (catch-up only)"
	default:
		exe, err := os.Executable()
		if err != nil {
			return w, err
		}
		settings, raw, err := loadSettings(f.capture)
		if err != nil {
			return w, err
		}
		if raw == nil {
			return w, fmt.Errorf("missing hooks file %s", f.capture)
		}
		key := "hooks"
		events := hookEvents
		switch client {
		case "claude-code":
			for _, ie := range claudeInboxEvents {
				required = append(required, ie.event)
			}
		case "cursor":
			events = cursorHookEvents
			required = []string{"sessionStart", "stop"}
		case "copilot":
			events = copilotHookEvents
			required = []string{"SessionStart", "Stop"}
		case "antigravity":
			events = append(append([]string{}, antigravityGroupEvents...), antigravityFlatEvents...)
			key = antigravityHookName
			required = []string{"PreInvocation", "Stop"}
		}
		hooks, _ := settings[key].(map[string]any)
		for _, ev := range events {
			entries, _ := hooks[ev].([]any)
			found := false
			for _, entry := range entries {
				m, _ := entry.(map[string]any)
				cmd, _ := m["command"].(string)
				if client == "claude-code" || (client == "antigravity" && ev == "PostToolUse") {
					cmd = doctorGroupFirstCommand(entry)
				}
				if isPunkManagedInbox(cmd, exe, client) {
					inbox[ev] = true
				} else if isCapture(client, cmd, exe) {
					found = true
				} else {
					continue
				}
				if err := w.checkCommand(cmd, serverURL); err != nil {
					return w, fmt.Errorf("%s in %s: %w", ev, f.capture, err)
				}
			}
			if !found {
				return w, fmt.Errorf("missing punk %s hook in %s", ev, f.capture)
			}
		}
		w.detail = fmt.Sprintf("managed hooks on %d events", len(events))
	}
	if len(inbox) > 0 {
		w.messaging = true
		for _, ev := range required {
			if !inbox[ev] {
				w.missingInbox = ev
				break
			}
		}
	}
	return w, nil
}

// InstalledInbox catches a retained inbox on reconnect when the original
// --messaging flag is omitted. Codex handles its layered scopes separately.
func InstalledInbox(client, path, serverURL string) (bool, error) {
	if client == "hermes" {
		exe, err := os.Executable()
		if err != nil {
			return false, err
		}
		doc, _, err := loadHermesConfig(path)
		if err != nil {
			return false, err
		}
		return len(doctorReadHermesWiring(doc.Content[0], exe).inbox) > 0, nil
	}
	w, err := inspectClient(client, doctorFiles{capture: path}, serverURL)
	return w.messaging, err
}

func isCapture(client, cmd, exe string) bool {
	switch client {
	case "cursor":
		return isPunkManagedCursor(cmd, exe)
	case "copilot":
		return isPunkManagedCopilot(cmd, exe)
	case "antigravity":
		return isPunkManagedAntigravity(cmd, exe)
	default:
		return isPunkManaged(cmd, exe)
	}
}

func (w *clientWiring) checkCommand(cmd, serverURL string) error {
	m := hookURLFlagRe.FindStringSubmatch(cmd)
	if len(m) < 2 || strings.Trim(m[1], `"'`) != serverURL {
		return fmt.Errorf("hook URL differs from the server being checked")
	}
	if m := hookNSFlagRe.FindStringSubmatch(cmd); len(m) > 1 {
		w.pin = strings.Trim(m[1], `"'`)
	}
	return nil
}

func (rep *DoctorReport) inspectMCP(path, serverURL string) {
	if path == "" {
		rep.add(DoctorWarn, "mcp", "separate MCP configuration not inspected with --config")
		return
	}
	var cfg map[string]any
	var err error
	if rep.Client == "opencode" {
		cfg, _, _, err = loadOpenCodeSettings(path)
	} else {
		cfg, _, err = loadSettings(path)
	}
	if err != nil {
		rep.add(DoctorFail, "mcp", "cannot parse %s: %v", path, err)
		return
	}
	container := "mcpServers"
	if rep.Client == "opencode" || rep.Client == "openclaw" {
		container = "mcp"
	}
	servers, _ := cfg[container].(map[string]any)
	if rep.Client == "openclaw" {
		servers, _ = servers["servers"].(map[string]any)
	}
	raw, ok := servers["punk"]
	if !ok {
		rep.add(DoctorWarn, "mcp", "no punk entry in %s. Expected with --no-mcp.", path)
		return
	}
	entry, _ := raw.(map[string]any)
	key := "url"
	if _, current := entry[key]; rep.Client == "antigravity" && !current {
		key = "serverUrl" // legacy configurations
	}
	switch rep.Client {
	case "opencode", "claude-code", "cline", "copilot":
		expected := map[string]string{"opencode": "remote", "claude-code": "http", "cline": "streamableHttp", "copilot": "http"}
		if entry["type"] != expected[rep.Client] {
			rep.add(DoctorFail, "mcp", "expected a %s entry in %s", expected[rep.Client], path)
			return
		}
	case "openclaw":
		if entry["transport"] != "streamable-http" {
			rep.add(DoctorFail, "mcp", "expected streamable-http in %s", path)
			return
		}
	}
	if entry[key] != mcpEndpoint(serverURL) || entry["disabled"] == true || entry["enabled"] == false {
		rep.add(DoctorFail, "mcp", "missing, disabled or mismatched punk endpoint in %s. Check --url and rerun punk connect %s.", path, rep.Client)
		return
	}
	rep.add(DoctorPass, "mcp", "endpoint matches %s in %s. Client credentials and runtime were not checked.", mcpEndpoint(serverURL), path)
}
