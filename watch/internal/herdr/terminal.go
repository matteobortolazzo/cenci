// Package herdr identifies direct Herdr Core terminal sessions.
package herdr

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Only these display hints cross the sandbox boundary. Neither value grants
// access to Core or proves which process is running in a terminal.
const (
	TerminalEnv = "CENCI_HERDR_TERMINAL"
	ScopeEnv    = "CENCI_HERDR_SCOPE"
)

// TerminalScope distinguishes the same local address in different Core
// sessions without exposing the host socket path to the sandbox or hook IPC.
func TerminalScope(endpoint string) string {
	if !filepath.IsAbs(endpoint) || filepath.Clean(endpoint) != endpoint {
		return ""
	}
	hash := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(hash[:16])
}

var scopePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidLocator checks a display address against the original machine identity.
// In particular a sanitized name must never become a valid address prefix.
func ValidLocator(name string, local bool, address string) bool {
	if !validLocator(address) {
		return false
	}
	prefix, _, remote := strings.Cut(address, "/")
	if local {
		return name == "local" && !remote
	}
	return remote && name == prefix
}

// ValidTerminalHint accepts only a local address and endpoint fingerprint.
// The terminal number is at most 13 base-36 digits.
func ValidTerminalHint(terminal, scope string) bool {
	return len(terminal) <= 14 && ValidAddress(terminal) && scopePattern.MatchString(scope)
}

// MatchesAgent compares a hook's agent with the app reported by Core.
func MatchesAgent(hook, app string) bool {
	return hook != "unknown" && (hook == app || hook == "claude" && app == "claude-code")
}

// TerminalHint returns the direct terminal's display hint for the host
// launcher or a hook. A nested tmux session inherits the outer environment.
func TerminalHint() (terminal, scope string) {
	if os.Getenv("TMUX") != "" || os.Getenv("TMUX_PANE") != "" || os.Getenv("TERM_PROGRAM") == "tmux" {
		return "", ""
	}
	if os.Getenv("CENCI_SANDBOX") == "1" {
		if os.Getenv("CENCI_TMUX_SOCKET") != "" {
			return "", ""
		}
		terminal, scope = os.Getenv(TerminalEnv), os.Getenv(ScopeEnv)
	} else {
		terminal = os.Getenv("HC_TERMINAL_ID")
		scope = TerminalScope(os.Getenv("HC_TERMINAL_SOCKET"))
	}
	if !ValidTerminalHint(terminal, scope) {
		return "", ""
	}
	return terminal, scope
}

// ClearInheritedTmux drops the Core server's stale pane identity before CLI
// routing, pane tagging or spawning a child that could inherit it. Core sets
// TERM_PROGRAM=ghostty on its PTY; a nested tmux sets TERM_PROGRAM=tmux.
func ClearInheritedTmux() {
	if os.Getenv("HC_TERMINAL_ID") == "" || os.Getenv("HC_TERMINAL_SOCKET") == "" || os.Getenv("TERM_PROGRAM") != "ghostty" {
		return
	}
	for _, key := range []string{"TMUX", "TMUX_PANE", "CENCI_TMUX_SOCKET"} {
		_ = os.Unsetenv(key)
	}
}

// InTerminal excludes nested tmux panes, which inherit Core's terminal ID.
func InTerminal() bool {
	return os.Getenv("HC_TERMINAL_ID") != "" && os.Getenv("TMUX") == "" && os.Getenv("TMUX_PANE") == ""
}
