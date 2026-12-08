// Package herdr identifies direct Herdr Core terminal sessions.
package herdr

import "os"

// InTerminal excludes nested tmux panes, which inherit Core's terminal ID.
func InTerminal() bool {
	return os.Getenv("HC_TERMINAL_ID") != "" && os.Getenv("TMUX") == "" && os.Getenv("TMUX_PANE") == ""
}
