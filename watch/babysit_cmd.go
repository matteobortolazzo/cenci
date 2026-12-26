package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// babysitUsage is the one-line usage hint for `cenci babysit <pr> --agent
// ...`, printed to stderr on a malformed-CLI invocation (exit 2).
const babysitUsage = "cenci babysit: usage: cenci babysit <pr> --agent <claude|codex> [--interval 15m] [--once | --json] [--backend herdr|tmux] [--session <name>] [--dir <path>] [--tmux-socket <path>]"

// babysitBackendError is the `--backend` rule of arm and reset (#1682), judged by
// which flags were given: herdr or tmux, and herdr takes neither tmux flag.
func babysitBackendError(fs *flag.FlagSet, backend string) error {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case !given["backend"] || backend == refinerun.BackendTmux:
		return nil
	case backend != refinerun.BackendHerdr:
		return fmt.Errorf("--backend must be tmux or herdr, got %q", backend)
	case given["session"] || given["tmux-socket"]:
		return errors.New("--session and --tmux-socket conflict with --backend herdr")
	}
	return nil
}

// parseBabysitArgs parses and validates the arguments for the main (non-
// "stop") `cenci babysit <pr> --agent <agent> ...` invocation. It performs no
// side effects (no os.Exit, no babysit.Run) so it can be exercised directly
// by tests without spawning a subprocess or touching the filesystem/network.
// On success it returns the parsed options and ok == true; on a malformed
// invocation it returns ok == false and the caller should print babysitUsage
// and exit 2.
func parseBabysitArgs(args []string) (babysit.Options, bool) {
	fs := flag.NewFlagSet("babysit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	agent := fs.String("agent", "", "agent to launch for actionable work (claude or codex; OpenCode is temporarily disabled)")
	interval := fs.Duration("interval", 15*time.Minute, "base polling interval")
	once := fs.Bool("once", false, "run one tick in the foreground")
	jsonOut := fs.Bool("json", false, "print the arm outcome as one JSON object (not with --once)")
	stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
	backend := fs.String("backend", "", "launch target: herdr (Herdr Core) or tmux (default: tmux from a tmux pane or with --session, else herdr)")
	session := fs.String("session", "", "tmux session every launch() call targets (default: resolved from the current tmux pane at arm time)")
	dir := fs.String("dir", "", "working directory every launch() call's window starts in (default: resolved from the local repo root at arm time)")
	tmuxSocket := fs.String("tmux-socket", "", "tmux server socket the --session lives on (absolute path; default: the arming pane's server)")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return babysit.Options{}, false
	}
	pr := strings.TrimPrefix(args[0], "#")
	if err := fs.Parse(args[1:]); err != nil {
		return babysit.Options{}, false
	}
	if len(fs.Args()) != 0 || (*agent != "claude" && *agent != "codex" && *agent != "opencode") {
		return babysit.Options{}, false
	}
	// --json reports an arm; a foreground --once tick has none (#1739).
	if *jsonOut && *once {
		return babysit.Options{}, false
	}
	// A shape-invalid socket is a usage error, never a silent fallback to the
	// ambient server (#1431).
	if *tmuxSocket != "" && !tmux.ValidSocket(*tmuxSocket) {
		return babysit.Options{}, false
	}
	if babysitBackendError(fs, *backend) != nil {
		return babysit.Options{}, false
	}
	return babysit.Options{PR: pr, Agent: *agent, Interval: *interval, Once: *once, StateDir: *stateDir, Backend: *backend, Session: *session, Dir: *dir, TmuxSocket: *tmuxSocket, JSON: *jsonOut}, true
}

// runBabysitArmJSON implements `cenci babysit <pr> --json` (#1739): it arms through
// babysit.Arm and prints exactly one object with the keys outcome, pr, repo,
// generation, where and reason (HTML escaping off, so a reason reads as written).
// Exit 0 for confirmed and duplicate, 1 for pending, unknown and refused. The
// human error text is not printed: the object carries the reason.
func runBabysitArmJSON(opts babysit.Options) {
	res, _ := babysit.Arm(opts)
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(res); err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit: %v\n", err)
		os.Exit(1)
	}
	if res.Outcome != babysit.OutcomeConfirmed && res.Outcome != babysit.OutcomeDuplicate {
		os.Exit(1)
	}
}

// babysitResetArgs is what parseBabysitResetArgs returns: the PR (without a
// leading #), the state directory override and the launch target flags.
type babysitResetArgs struct {
	PR       string
	StateDir string
	Target   babysit.ResetTarget
}

// parseBabysitResetArgs parses and validates `cenci babysit reset <pr>
// [--backend herdr|tmux] [--session <name>] [--tmux-socket <path>]
// [--state-dir <dir>]` (#1711, #1682). Like
// parseBabysitArgs it has no side effects, so a usage error (the caller prints it
// with babysitResetUsage and exits 2) happens before any state is read or
// signalled. --session and --tmux-socket reuse the arm flags' names and
// validation: a flag that is given must not be empty, and a socket must pass
// tmux.ValidSocket (an absolute path with no tab or newline), never a silent
// fallback to the ambient server (#1431).
func parseBabysitResetArgs(args []string) (babysitResetArgs, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return babysitResetArgs{}, errors.New("missing <pr>")
	}
	pr := strings.TrimPrefix(args[0], "#")
	if n, err := strconv.Atoi(pr); err != nil || n <= 0 {
		return babysitResetArgs{}, fmt.Errorf("PR must be a positive integer, got %q", args[0])
	}
	fs := flag.NewFlagSet("babysit reset", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
	backend := fs.String("backend", "", "launch target to re-arm on: herdr or tmux (default: the recorded one)")
	session := fs.String("session", "", "tmux session to re-arm on (default: the recorded session, else the enrolled one)")
	tmuxSocket := fs.String("tmux-socket", "", "tmux server socket the session lives on (absolute path; default: the recorded socket)")
	if err := fs.Parse(args[1:]); err != nil {
		return babysitResetArgs{}, err
	}
	if rest := fs.Args(); len(rest) > 0 {
		return babysitResetArgs{}, fmt.Errorf("unexpected argument %q", rest[0])
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["session"] && strings.TrimSpace(*session) == "" {
		return babysitResetArgs{}, errors.New("--session needs a session name")
	}
	if given["tmux-socket"] && !tmux.ValidSocket(*tmuxSocket) {
		return babysitResetArgs{}, fmt.Errorf("--tmux-socket must be an absolute path with no tab or newline, got %q", *tmuxSocket)
	}
	if err := babysitBackendError(fs, *backend); err != nil {
		return babysitResetArgs{}, err
	}
	return babysitResetArgs{
		PR:       pr,
		StateDir: *stateDir,
		Target:   babysit.ResetTarget{Session: strings.TrimSpace(*session), TmuxSocket: *tmuxSocket, Backend: *backend},
	}, nil
}

// babysitAgentRefusal returns the reason `cenci babysit` must refuse to arm
// agent, or "" when arming may proceed. A disabled agent (OpenCode) keeps its
// own disabled reason; otherwise the agent must provide every arm-time workflow
// according to has (#1215). runBabysit passes run.BuiltinCapability; tests
// inject a stub predicate.
func babysitAgentRefusal(agent string, has func(agent, workflow string) bool) string {
	if reason := sandbox.AgentDisabledReason(agent); reason != "" {
		return reason
	}
	return babysit.CapabilityRefusal(agent, has)
}

// babysitStatusUsage is the usage line for `cenci babysit status <pr>`,
// printed to stderr on a malformed invocation (exit 2).
const babysitStatusUsage = "cenci babysit status: usage: cenci babysit status <pr> [--state-dir <dir>] [--json] | cenci babysit status <pr> --require-idle --json"

// runBabysitStatus implements `cenci babysit status <pr>` (#1390): one JSON
// object describing the supervisor for the PR, read from the host state file
// or, inside a sandbox, from the host daemon. When the state records a hold
// (#1711) stdout also carries holdReason and holdDetail and stderr gets one
// `hold: <reason> — <detail>` line; --json keeps stdout identical and leaves that
// line out, for a caller that decodes stdout and wants a quiet stderr. Usage
// errors exit 2, runtime failures (no supervisor, unreadable state, an
// unreachable daemon) exit 1.
func runBabysitStatus(args []string) {
	fs := flag.NewFlagSet("babysit status", flag.ExitOnError)
	stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
	jsonOnly := fs.Bool("json", false, "print only the JSON object on stdout, with no stderr hold line")
	requireIdle := fs.Bool("require-idle", false, "verify absent or explicitly stopped supervision (host only, requires --json and the default state directory)")
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, babysitStatusUsage)
		os.Exit(2)
	}
	pr := args[0]
	_ = fs.Parse(args[1:])
	rejectExtra("cenci babysit status", fs.Args())
	if n, err := strconv.Atoi(strings.TrimPrefix(pr, "#")); err != nil || n <= 0 {
		fmt.Fprintf(os.Stderr, "cenci babysit status: PR must be a positive integer, got %q\n%s\n", pr, babysitStatusUsage)
		os.Exit(2)
	}
	var err error
	if *requireIdle {
		// Reject even an explicit empty --state-dir. This check is only
		// authoritative against the host's default supervision store.
		overridden := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "state-dir" {
				overridden = true
			}
		})
		if !*jsonOnly || overridden {
			fmt.Fprintln(os.Stderr, babysitStatusUsage)
			os.Exit(2)
		}
		err = babysit.RequireIdle(pr)
	} else {
		err = babysit.StatusWith(pr, *stateDir, *jsonOnly)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit status: %v\n", err)
		os.Exit(1)
	}
}

// babysitResetUsage is the usage line for `cenci babysit reset <pr>`, printed
// to stderr on a malformed invocation (exit 2).
const babysitResetUsage = "cenci babysit reset: usage: cenci babysit reset <pr> [--backend herdr|tmux] [--session <name>] [--tmux-socket <path>] [--state-dir <dir>]"

// runBabysitReset implements the host-only `cenci babysit reset <pr>` (#1391):
// zero the PR's retry budget and re-arm with the recorded settings. With
// --backend, --session and/or --tmux-socket (#1711, #1682) it re-arms on that
// launch target; with none it keeps a recorded Herdr Core or a live tmux target,
// takes the live enrolled session when the recorded one is gone, and otherwise
// refuses naming both tmux flags. A malformed
// invocation (a relative --tmux-socket included) or a refused agent exits 2;
// every runtime refusal or failure (inside a sandbox, no supervisor, unreadable
// state, no live target, a supervisor that will not stop, a failed re-arm) exits 1.
func runBabysitReset(args []string) {
	parsed, err := parseBabysitResetArgs(args)
	if err != nil {
		if len(args) > 0 {
			fmt.Fprintf(os.Stderr, "cenci babysit reset: %v\n", err)
		}
		fmt.Fprintln(os.Stderr, babysitResetUsage)
		os.Exit(2)
	}
	refusal := func(agent string) string { return babysitAgentRefusal(agent, run.BuiltinCapability) }
	if err := babysit.ResetTo(parsed.PR, parsed.StateDir, parsed.Target, refusal); err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit reset: %v\n", err)
		if errors.Is(err, babysit.ErrAgentRefused) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// babysitWakeUsage is the usage line for `cenci babysit wake <pr>`, printed to
// stderr on a malformed invocation (exit 2).
const babysitWakeUsage = "cenci babysit wake: usage: cenci babysit wake <pr> [--state-dir <dir>]"

// runBabysitWake implements the host-only `cenci babysit wake <pr>` (#1712): ask
// the running supervisor for the PR to end its sleep within one marker poll and
// run a full tick. It writes only the wake marker. A malformed invocation exits
// 2; every runtime refusal or failure (inside a sandbox, no supervisor, an
// unreadable state, one that is not running or predates wake, a marker that
// cannot be written) exits 1.
func runBabysitWake(args []string) {
	fs := flag.NewFlagSet("babysit wake", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, babysitWakeUsage)
		os.Exit(2)
	}
	pr := args[0]
	if err := fs.Parse(args[1:]); err != nil || len(fs.Args()) != 0 {
		fmt.Fprintln(os.Stderr, babysitWakeUsage)
		os.Exit(2)
	}
	if n, err := strconv.Atoi(strings.TrimPrefix(pr, "#")); err != nil || n <= 0 {
		fmt.Fprintf(os.Stderr, "cenci babysit wake: PR must be a positive integer, got %q\n%s\n", pr, babysitWakeUsage)
		os.Exit(2)
	}
	if err := babysit.Wake(pr, *stateDir); err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit wake: %v\n", err)
		os.Exit(1)
	}
}

// babysitListUsage is the usage line for `cenci babysit list`, printed to stderr
// on a malformed invocation (exit 2).
const babysitListUsage = "cenci babysit list: usage: cenci babysit list [--json] [--state-dir <dir>]"

// inSandbox reports whether this process runs inside a cenci sandbox, where the
// babysit supervisors' state directory is not the host's.
func inSandbox() bool { return os.Getenv("CENCI_SANDBOX") == "1" }

// runBabysitList implements the host-only `cenci babysit list [--json]` (#1713):
// one row per supervisor state file with what it is waiting for and when it is
// checked next, read from the state files alone (no gh call, nothing written). A
// missing or empty directory prints `No armed babysit supervisors.` (`[]` with
// --json) and exits 0. A malformed invocation exits 2; every runtime refusal or
// failure (inside a sandbox, a directory that cannot be listed, any unreadable
// state file, whose row is still printed) exits 1.
func runBabysitList(args []string) {
	fs := flag.NewFlagSet("babysit list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "print one JSON array instead of one text line per supervisor")
	stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
	if err := fs.Parse(args); err != nil || len(fs.Args()) != 0 {
		fmt.Fprintln(os.Stderr, babysitListUsage)
		os.Exit(2)
	}
	if inSandbox() {
		fmt.Fprintln(os.Stderr, "cenci babysit list is host-only, because the babysit supervisors run on the host; run it from a host shell")
		os.Exit(1)
	}
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "cenci babysit list: %v\n", err)
		os.Exit(1)
	}
	rows, unreadable, err := babysit.List(*stateDir)
	if err != nil {
		fail(err)
	}
	if *jsonOut {
		data, err := babysit.RenderListJSON(rows)
		if err == nil {
			_, err = os.Stdout.Write(data)
		}
		if err != nil {
			fail(err)
		}
	} else {
		fmt.Print(babysit.RenderListText(rows))
	}
	if len(unreadable) > 0 {
		fmt.Fprintf(os.Stderr, "cenci babysit list: %d state file(s) unreadable: %s\n", len(unreadable), strings.Join(unreadable, ", "))
		os.Exit(1)
	}
}

// babysitResolveUsage is the usage line for `cenci babysit resolve <pr> <key>`,
// printed to stderr on a malformed invocation (exit 2).
const babysitResolveUsage = "cenci babysit resolve: usage: cenci babysit resolve <pr> discussion:<id>|comment:<id>|review:<id>|head:<sha> [--state-dir <dir>]"

// runBabysitResolve implements the host-only, attended-only `cenci babysit
// resolve <pr> discussion:<id>|comment:<id>|review:<id>|head:<sha>`: with
// discussion:<id> (#1472), record one pending discussion comment as addressed by a
// human (receipt source human-cli); with comment:<id> or review:<id> (#862), attest
// the actor that resolved or dismissed a key held for its resolution actor; with
// head:<sha> (#1539, a 40 or 64 character lowercase hex SHA), clear the head-move
// hold recorded at that head. Each re-arms the supervisor with its recorded
// settings, unless it was stopped. A malformed invocation (a comment:/review: id
// that is not a positive integer, or a head:<sha> that is not 40 or 64 lowercase
// hex, included) or a refused agent exits 2; every runtime refusal or failure
// (inside a sandbox, an unattended session, a comment: or review: key that is not
// held for its actor, a discussion key that is not pending, a head:<sha> that is
// not the recorded head or with no hold recorded, no supervisor, an unreadable
// state, a supervisor that will not stop, a failed re-arm) exits 1.
func runBabysitResolve(args []string) {
	fs := flag.NewFlagSet("babysit resolve", flag.ExitOnError)
	stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, babysitResolveUsage)
		os.Exit(2)
	}
	pr, key := args[0], args[1]
	_ = fs.Parse(args[2:])
	rejectExtraWithUsage("cenci babysit resolve", fs.Args(), babysitResolveUsage)
	if n, err := strconv.Atoi(strings.TrimPrefix(pr, "#")); err != nil || n <= 0 {
		fmt.Fprintf(os.Stderr, "cenci babysit resolve: PR must be a positive integer, got %q\n%s\n", pr, babysitResolveUsage)
		os.Exit(2)
	}
	if !babysit.ValidResolveKey(key) {
		fmt.Fprintf(os.Stderr, "cenci babysit resolve: key must be discussion:<id>, comment:<id>, review:<id> or head:<sha> (40 or 64 lowercase hex characters), got %q\n%s\n", key, babysitResolveUsage)
		os.Exit(2)
	}
	refusal := func(agent string) string { return babysitAgentRefusal(agent, run.BuiltinCapability) }
	if err := babysit.Resolve(pr, key, *stateDir, refusal); err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit resolve: %v\n", err)
		if errors.Is(err, babysit.ErrAgentRefused) || errors.Is(err, babysit.ErrResolveUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func runBabysit(args []string) {
	if len(args) > 0 && args[0] == "stop" {
		fs := flag.NewFlagSet("babysit stop", flag.ExitOnError)
		stateDir := fs.String("state-dir", "", "state directory (default: $XDG_STATE_HOME/cenci/babysit)")
		stopArgs := args[1:]
		if len(stopArgs) == 0 {
			fmt.Fprintln(os.Stderr, "cenci babysit stop: usage: cenci babysit stop <pr>")
			os.Exit(2)
		}
		pr := stopArgs[0]
		_ = fs.Parse(stopArgs[1:])
		rejectExtra("cenci babysit stop", fs.Args())
		if err := babysit.Stop(pr, *stateDir); err != nil {
			fmt.Fprintf(os.Stderr, "cenci babysit stop: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] == "status" {
		runBabysitStatus(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "reset" {
		runBabysitReset(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "resolve" {
		runBabysitResolve(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "wake" {
		runBabysitWake(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "list" {
		runBabysitList(args[1:])
		return
	}

	opts, ok := parseBabysitArgs(args)
	if !ok {
		fmt.Fprintln(os.Stderr, babysitUsage)
		os.Exit(2)
	}
	if reason := babysitAgentRefusal(opts.Agent, run.BuiltinCapability); reason != "" {
		fmt.Fprintf(os.Stderr, "cenci babysit: %s\n", reason)
		os.Exit(2)
	}
	installBabysitCapability()
	if opts.JSON {
		runBabysitArmJSON(opts)
		return
	}
	if err := babysit.Run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit: %v\n", err)
		os.Exit(1)
	}
}

// installBabysitCapability wires run.BuiltinCapability as the predicate the
// supervisor consults before it admits a merge-repair (#1738). babysit cannot
// import internal/run itself, and an unwired supervisor fails closed and holds
// every conflicting PR. Every in-process tick runs under runBabysit, the
// foreground --once, the detached child, the daemon arm and the reset/resolve
// re-arms alike. The returned func restores the previous predicate.
func installBabysitCapability() (restore func()) {
	return babysit.SetWorkflowCapability(run.BuiltinCapability)
}
