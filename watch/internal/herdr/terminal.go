// Package herdr identifies direct Herdr Core terminal sessions.
package herdr

import "os"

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
