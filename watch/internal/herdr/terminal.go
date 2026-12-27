// Package herdr identifies direct Herdr Core terminal sessions.
package herdr

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// RunRepoEnvName and GHRepoEnvName make up the repository pin: the two variables
// `cenci run --repo` hands a worker, both holding <owner>/<name> (#2124).
const (
	RunRepoEnvName = "CENCI_RUN_REPO"
	GHRepoEnvName  = "GH_REPO"
)

// repoPinKeys is the one rule for which variables to drop so that a long-lived
// process started from a worker does not keep its repository pin (#2135), given
// the current values of the two. CENCI_RUN_REPO always goes. GH_REPO goes with it
// only when it holds the same non-empty value, so one the user set to anything
// else stays. The rule is repeated outside Go in internal/run's Core launch script
// and in herdr.mjs and open.sh under flow/skills/orchestrate/scripts/.
func repoPinKeys(runRepo, ghRepo string) []string {
	if runRepo != "" && ghRepo == runRepo {
		return []string{RunRepoEnvName, GHRepoEnvName}
	}
	return []string{RunRepoEnvName}
}

// EnvValue returns the last value of key in env (os/exec's own duplicate rule),
// or "" when env does not hold it.
func EnvValue(env []string, key string) string {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			value = v
		}
	}
	return value
}

// WithoutRepoPin returns a copy of env without the repository pin, leaving env
// unchanged.
func WithoutRepoPin(env []string) []string {
	drop := repoPinKeys(EnvValue(env, RunRepoEnvName), EnvValue(env, GHRepoEnvName))
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return slices.Contains(drop, key)
	})
}

// ClearRepoPin removes the repository pin from this process's environment.
func ClearRepoPin() {
	for _, key := range repoPinKeys(os.Getenv(RunRepoEnvName), os.Getenv(GHRepoEnvName)) {
		_ = os.Unsetenv(key)
	}
}

// InTerminal excludes nested tmux panes, which inherit Core's terminal ID.
func InTerminal() bool {
	return os.Getenv("HC_TERMINAL_ID") != "" && os.Getenv("TMUX") == "" && os.Getenv("TMUX_PANE") == ""
}
