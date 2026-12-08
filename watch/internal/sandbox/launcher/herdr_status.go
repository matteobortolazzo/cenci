package launcher

import "strings"

func appendHerdrStatusCommand(argv []string, agent string, args []string) []string {
	if agent != "claude" && agent != "codex" {
		return argv
	}
	if !herdrInteractiveArgs(agent, args) {
		return argv
	}
	if agent == "claude" {
		agent = "claude-code"
	}
	return append(argv, "/bin/sh", "-c", herdrStatusCommand, agent)
}

// Recognize the default attach, interactive resume forms and clear prompts.
// Other argv may invoke a finite command such as "exec resume" or "--print".
func herdrInteractiveArgs(agent string, args []string) bool {
	if len(args) == 0 {
		return true
	}
	first := args[0]
	if agent == "claude" && (first == "--continue" || first == "-c") {
		return len(args) == 1
	}
	if (agent == "claude" && (first == "--resume" || first == "-r")) || (agent == "codex" && first == "resume") {
		switch len(args) {
		case 1:
			return true
		case 2:
			target := args[1]
			return (target != "" && !strings.HasPrefix(target, "-")) || (agent == "codex" && target == "--last")
		}
	}
	return len(args) == 1 && !strings.HasPrefix(first, "-") &&
		(strings.ContainsAny(first, " \t\r\n") || strings.HasPrefix(first, "/") || strings.HasPrefix(first, "$cenci:"))
}

// All command arguments stay positional. Run the client in the foreground
// with the sandbox's original PTY, so it receives terminal queries, replies,
// resizes and keyboard signals and owns all subsequent OSC 7501 states.
// Core clears status on terminal exit and when the foreground program returns
// to its interactive shell. exec preserves the PID targeted by the runtime.
const herdrStatusCommand = `if [ -t 0 ] && [ -t 1 ] && [ -x "$1" ]; then printf '\033]7501;state=idle:app=%s\007' "$0"; fi
exec "$@"`
