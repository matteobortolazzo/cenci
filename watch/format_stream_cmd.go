package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/streamfmt"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// formatStreamUsage is the usage line of `cenci format-stream`; a usage error
// prints it on one stderr line with exit 2, per docs/cli-conventions.md.
const formatStreamUsage = "usage: cenci format-stream [--sandbox] [--agent claude|codex] -- <command> [args...]"

// formatStreamHelp is what -h/--help prints to stdout.
const formatStreamHelp = formatStreamUsage + `

Run a finite worker that emits an event stream (Claude print mode with
stream-json, or codex exec --json), render its stream as readable text, and stop
it once it has reported its result so the terminal or tmux window it runs in
closes. cenci run wraps the built-in ci-repair, babysit-review and merge-repair
workers in it (Codex has no merge-repair); a custom template that sets args or
sandboxArgs is launched verbatim, without it.

Everything after the first -- is the command to run. Flags are read only
before it.

  --sandbox   also stop the in-container agent of this worker's launch before
              the host client is signaled. Inside tmux the launch is read from
              the pane's own launch tags. Outside tmux it comes from the
              verified Herdr Core run record of $CENCI_RUN_LAUNCH_ID
  --agent     whose stream the command prints: claude (default) or codex

The agent runs with stdin on /dev/null. A result that is not an error exits 0.
A Codex result is turn.completed, or turn.failed for an error.
Without a result (the stream ended or a signal came first), with an error
result, or when the command cannot start, it exits 1. When stdin is a terminal,
echo is turned off for the run and restored afterwards.

When stdout is a Herdr Core terminal (not a tmux pane or a pipe), the run's
state (working, then done or error) is reported to Core, and the command exits
no sooner than 500ms after the last report.

Exit codes: 0 success result, 1 error or no result, 2 usage error.
`

// runFormatStream is the
// `cenci format-stream [--sandbox] [--agent claude|codex] -- <argv>` verb
// (#1604).
func runFormatStream(args []string) {
	if code := formatStream(args, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

// formatStream is runFormatStream's testable core: it parses args, runs the
// agent under the formatter and returns the exit code (0 success result, 1 error
// result, no result or a start failure, 2 usage error) instead of exiting. Flags
// are parsed only before the first literal `--`; a missing `--`, an empty argv
// after it, an unknown flag or an unknown --agent value is one stderr hint and
// exit 2. The agent child, its stderr and the rendered stream are streamfmt's;
// this wires in the process signals, the terminal check and the real tmux, run
// record, sandbox and stty seams.
func formatStream(args []string, stdout, stderr io.Writer) int {
	flagArgs, argv := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		flagArgs, argv = args[:i], args[i+1:]
	}

	fs := flag.NewFlagSet("format-stream", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sandboxMode := fs.Bool("sandbox", false, "also stop the in-container agent of this worker's launch")
	agent := fs.String("agent", streamfmt.AgentClaude, "whose stream the command prints: claude or codex")
	err := fs.Parse(flagArgs)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stdout, formatStreamHelp)
		return 0
	}
	knownAgent := *agent == streamfmt.AgentClaude || *agent == streamfmt.AgentCodex
	if err != nil || fs.NArg() != 0 || len(argv) == 0 || !knownAgent {
		_, _ = fmt.Fprintln(stderr, "cenci format-stream: "+formatStreamUsage)
		return 2
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	// KillGrace is the TERM -> KILL window; streamfmt bounds its KillLaunch call at
	// KillGrace + sandbox.CloseKillMargin, the bound `cenci close` uses per window.
	return streamfmt.Run(context.Background(), streamfmt.Options{
		Argv:         argv,
		Agent:        *agent,
		Sandbox:      *sandboxMode,
		Stdout:       stdout,
		Stderr:       stderr,
		Report:       reportsStatus(stdout),
		KillGrace:    sandbox.GraceFromEnv(),
		Signals:      signals,
		Terminal:     stdinIsTerminal(),
		Getenv:       os.Getenv,
		ListPanes:    tmux.ListWindowPaneProcs,
		LookupLaunch: lookupSandboxLaunch,
		KillLaunch:   sandbox.KillLaunch,
	})
}

// lookupSandboxLaunch is streamfmt's LookupLaunch over the host's run record
// store, opened on each call, for a print worker outside tmux (#2105). The
// record's terminal is verified on the Core at $HC_TERMINAL_SOCKET, whatever
// $HC_SOCKET points at. With it unset, the default Core is asked; the record's
// identity check still applies.
func lookupSandboxLaunch(ctx context.Context, launchID string) (rt, container string, err error) {
	var seams refinerun.Seams
	if socket := os.Getenv("HC_TERMINAL_SOCKET"); socket != "" {
		seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
			return herdr.InspectAt(ctx, socket, address)
		}
	}
	store := refinerun.New(refinerun.Dir(), refinerun.Options{Seams: seams})
	return sandboxLaunchTarget(store.LookupLaunch(ctx, launchID))
}

// sandboxLaunchTarget turns a run record lookup into the runtime and container
// a print worker may stop. Only a Herdr run's match is verified: a tmux record
// is not (watch/docs/herdr-run-identity.md). The errors are the store's fixed,
// path-free reasons.
func sandboxLaunchTarget(match refinerun.LaunchMatch, err error) (rt, container string, _ error) {
	switch {
	case err != nil:
		return "", "", err
	case !match.Matched:
		return "", "", errors.New(match.Reason)
	case match.Backend != refinerun.BackendHerdr:
		return "", "", errors.New("the launch id belongs to a run outside Herdr Core")
	}
	return match.Runtime, match.Container, nil
}

// reportsStatus says whether the run's state goes to Herdr Core: only when
// stdout itself is a terminal and it is a Core one (#2100). A tmux pane and a
// pipe get no status report.
func reportsStatus(stdout io.Writer) bool {
	f, ok := stdout.(*os.File)
	return ok && fdIsTerminal(f.Fd()) && herdr.InTerminal()
}
