package hookcli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Shell environment: punk connect and punk login export the resolved
// PUNK_URL and PUNK_API_KEY to new shells, so CLI hooks, `punk` commands
// and clients launched from a terminal reach the same server with the
// same key. The values go in a private env file next to the credentials
// file (~/.punk/env, mode 0600); each shell rc file gets a marked block
// that only sources it, so the key itself never lands in .bashrc, which
// is often world-readable or kept in a dotfiles repository.

const (
	shellEnvHeader   = "# managed by punk connect / punk login; rewritten on every run\n"
	shellBlockBegin  = "# >>> punk >>>"
	shellBlockEnd    = "# <<< punk <<<"
	shellBlockSource = `[ -f %[1]s ] && . %[1]s`
)

// ShellEnvPath is the private env file the rc blocks source: env next to
// the credentials file (PUNK_CREDENTIALS's directory when that is set).
func ShellEnvPath() string {
	return filepath.Join(filepath.Dir(CredentialsPath()), "env")
}

// ShellQuote single-quotes s for POSIX sh whenever s is empty or contains
// bytes outside the safe unquoted POSIX word set [A-Za-z0-9_./:-].
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		safe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '.' || c == '/' || c == ':' || c == '-'
		if !safe {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return s
}

func shellEnvCleartextRemote(serverURL string) bool {
	if c, err := canonicalBaseURL(strings.TrimSpace(serverURL)); err == nil {
		return isCleartextRemote(c)
	}
	return isCleartextRemote(strings.ToLower(strings.TrimSpace(serverURL)))
}

// ShellEnvContent renders the env file: PUNK_URL always, PUNK_API_KEY
// only when there is a key and the URL is not a cleartext remote http
// endpoint (matching ResolveServer's refusal to transmit saved keys
// over plain http to non-loopback hosts).
func ShellEnvContent(serverURL, apiKey string) string {
	var b strings.Builder
	b.WriteString(shellEnvHeader)
	fmt.Fprintf(&b, "export PUNK_URL=%s\n", ShellQuote(serverURL))
	if apiKey != "" && !shellEnvCleartextRemote(serverURL) {
		fmt.Fprintf(&b, "export PUNK_API_KEY=%s\n", ShellQuote(apiKey))
	}
	return b.String()
}

// ShellRCFiles are the rc files that get the source block: ~/.bashrc
// always (created if missing), ~/.zshrc only when it already exists.
func ShellRCFiles(home string) []string {
	files := []string{filepath.Join(home, ".bashrc")}
	if _, err := os.Stat(filepath.Join(home, ".zshrc")); err == nil {
		files = append(files, filepath.Join(home, ".zshrc"))
	}
	return files
}

// ShellEnvResult says what WriteShellEnv changed.
type ShellEnvResult struct {
	EnvPath    string
	EnvChanged bool
	RCChanged  []string // rc files that gained the source block
}

// WriteShellEnv writes the private env file and makes sure every rc file
// sources it. Idempotent: unchanged content is not rewritten, and an rc
// file that already has the punk block keeps it as is.
func WriteShellEnv(envPath string, rcFiles []string, serverURL, apiKey string) (ShellEnvResult, error) {
	res := ShellEnvResult{EnvPath: envPath}
	content := []byte(ShellEnvContent(serverURL, apiKey))
	existing, err := os.ReadFile(envPath)
	if err != nil && !os.IsNotExist(err) {
		return res, fmt.Errorf("read %s: %w", envPath, err)
	}
	if err == nil && !bytes.HasPrefix(existing, []byte(shellEnvHeader)) {
		return res, fmt.Errorf("%s exists and is not managed by punk; refusing to overwrite", envPath)
	}
	if !bytes.Equal(existing, content) || privateModeNeedsRepair(envPath) {
		if err := writePrivatePreservingSymlinkAndMode(envPath, content); err != nil {
			return res, err
		}
		res.EnvChanged = true
	}
	block := shellBlockBegin + "\n" + fmt.Sprintf(shellBlockSource, ShellQuote(envPath)) + "\n" + shellBlockEnd + "\n"
	for _, rc := range rcFiles {
		raw, err := os.ReadFile(rc)
		if err != nil && !os.IsNotExist(err) {
			return res, fmt.Errorf("read %s: %w", rc, err)
		}
		if bytes.Contains(raw, []byte(shellBlockBegin)) {
			continue
		}
		var out []byte
		out = append(out, raw...)
		if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
			out = append(out, '\n')
		}
		if len(out) > 0 {
			out = append(out, '\n')
		}
		out = append(out, block...)
		if err := writePreservingSymlinkAndMode(rc, out, 0o644); err != nil {
			return res, err
		}
		res.RCChanged = append(res.RCChanged, rc)
	}
	return res, nil
}

// RemoveShellEnv removes envPath when it exists and starts with
// shellEnvHeader. A missing file or a file not managed by punk is left
// alone and returns (false, nil).
func RemoveShellEnv(envPath string) (bool, error) {
	raw, err := os.ReadFile(envPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read %s: %w", envPath, err)
	}
	if !bytes.HasPrefix(raw, []byte(shellEnvHeader)) {
		return false, nil
	}
	if err := os.Remove(envPath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("remove %s: %w", envPath, err)
	}
	return true, nil
}
