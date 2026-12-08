package launcher

import "strings"

func appendHerdrStatusCommand(argv []string, agent string, args []string) []string {
	if agent != "claude" && agent != "codex" {
		return argv
	}
	// A bare word can also be a finite CLI subcommand. Only add the
	// bootstrap for the default attach, a slash command or a clear prompt.
	switch len(args) {
	case 0:
	case 1:
		arg := args[0]
		isPrompt := strings.ContainsAny(arg, " \t\r\n") || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "$cenci:")
		if !isPrompt || strings.HasPrefix(arg, "-") {
			return argv
		}
	default:
		return argv
	}
	if agent == "claude" {
		agent = "claude-code"
	}
	return append(argv, "/bin/sh", "-c", herdrStatusCommand, agent)
}

// All command arguments stay positional. Run the client in the foreground
// with the sandbox's original PTY, so it receives terminal queries, replies,
// resizes and keyboard signals and owns all subsequent OSC 7501 states.
// Core clears status on terminal exit and when the foreground program returns
// to its interactive shell. exec preserves the PID targeted by the runtime.
const herdrStatusCommand = `if [ -t 0 ] && [ -t 1 ] && [ -x "$1" ]; then printf '\033]7501;state=idle:app=%s\007' "$0"; fi
exec "$@"`
