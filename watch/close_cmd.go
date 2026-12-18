package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/closecmd"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// registerPendingClose sends w to the daemon's default event socket as a
// pending-close registration so the daemon retries the close itself once it
// observes the window's session end (#522). Production wiring for
// closecmd.Opts.Register; the daemon read (which already succeeded before
// this branch runs) makes fire-and-forget acceptable here, matching the
// existing SendEvent pattern. The window's own recorded socket (w.Socket, which
// the daemon already checked at hook ingest) travels with the registration so
// the daemon keys it by (socket, pane) and kills on that server (#1430); it is
// never taken from this process's environment.
func registerPendingClose(w watch.WindowState) error {
	return ipc.SendPendingClose(ipc.DefaultEventSocketPath(), ipc.PendingClose{
		Socket:      w.Socket,
		PaneID:      w.PaneID,
		Session:     w.Session,
		WindowIndex: w.WindowIndex,
		WindowName:  w.WindowName,
	})
}

// windowProcKiller kills the process tree behind a tmux window target on the
// tmux server at socket (empty: the ambient server); production is
// *windowproc.Killer.
type windowProcKiller interface {
	KillWindowProcesses(ctx context.Context, socket, target string) error
}

// killProcessesFunc returns the production closecmd.Opts.KillProcesses. Each
// window's kill runs under its own deadline -- the SIGTERM->SIGKILL grace window
// plus sandbox.CloseKillMargin, the same bound the daemon's off-loop close uses
// -- so a hung runtime exec can never hang `cenci close`, while windows closed
// one after another each get the full bound instead of sharing one.
func killProcessesFunc(k windowProcKiller) func(socket, target string) error {
	return func(socket, target string) error {
		ctx, cancel := context.WithTimeout(context.Background(), sandbox.GraceFromEnv()+sandbox.CloseKillMargin)
		defer cancel()
		return k.KillWindowProcesses(ctx, socket, target)
	}
}

// babysitCloseGuard returns the production closecmd.Opts.Guard: a check for a
// live `cenci babysit` supervisor that still owns the ticket's PR with CI not
// green (#787). The repo root is resolved once per invocation and scopes the
// answer to this checkout; it is empty when the command runs outside a git
// repository, which degrades the guard to a ticket-only match rather than
// disabling it. babysit.BlocksClose itself makes no network calls and fails
// open on every read error except a refused state file (#1985), which holds
// the close with a path-free `babysit state refused` reason that --force
// bypasses, so a machine that never runs babysit is unaffected.
func babysitCloseGuard() func(string) (bool, string) {
	root := gitRepoRoot()
	return func(ticket string) (bool, string) {
		return babysit.BlocksClose(ticket, root, "")
	}
}

// gitRepoRoot returns the current checkout's root, or "" when it cannot be
// resolved (not a repository, no git binary). Never fails the close.
func gitRepoRoot() string {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// runClose implements `cenci close <ticket-number|window-name> [--force]
// [--dry-run] [--socket PATH]`. It resolves the target against the daemon's
// live window registry (never re-derives a tmux target itself) and closes
// every matched window that isn't running/waiting for input, unless --force
// is given. Each closed window's process tree is killed first (#1253). See
// internal/closecmd for the matching/kill/guard logic; this function only
// parses flags and renders the result.
func runClose(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "cenci close: usage: cenci close <ticket-number|window-name> [--force] [--dry-run] [--socket PATH]")
		os.Exit(2)
	}
	target := args[0]

	fs := flag.NewFlagSet("close", flag.ExitOnError)
	force := fs.Bool("force", false, "close windows even if the agent is running or needs input")
	dryRun := fs.Bool("dry-run", false, "print close/skip decisions without killing any window")
	socketPath := fs.String("socket", ipc.DefaultSocketPath(), "IPC broadcast socket path")
	_ = fs.Parse(args[1:])

	// The flag parser stops at the first non-flag token, so anything left in
	// fs.Args() after the target and recognized flags is unexpected — mirrors
	// the "dispatch"/"dispatch loop" trailing-positional guards above.
	rejectExtra("cenci close", fs.Args())

	// Each window's process tree is killed before the window itself (#1253).
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:        target,
		Force:         *force,
		DryRun:        *dryRun,
		SocketPath:    *socketPath,
		ReadSnapshot:  dispatch.ReadSnapshot,
		Killer:        &tmux.ExecClient{},
		Register:      registerPendingClose,
		Guard:         babysitCloseGuard(),
		KillProcesses: killProcessesFunc(windowproc.New(os.Stderr)),
	})
	if err != nil && len(decisions) == 0 {
		// Daemon unreachable (or every match failed to kill): fail safe, no
		// partial output.
		fmt.Fprintf(os.Stderr, "cenci close: %v\n", err)
		os.Exit(1)
	}

	printCloseDecisions(os.Stdout, target, decisions)

	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci close: %v\n", err)
		os.Exit(1)
	}
}

// printCloseDecisions renders the outcome of `cenci close`. Zero matches is a
// legitimate no-op (e.g. a card that never had an agent, or whose window was
// already closed) and produces no output at all — lazyboards surfaces any
// stdout as a visible message, so a quiet no-op avoids reading like a
// spurious warning (#522). Both the zero-match and has-matches cases exit 0
// since cleanup running after a window is already gone is expected
// (idempotent).
func printCloseDecisions(w io.Writer, target string, decisions []closecmd.Decision) {
	for _, d := range decisions {
		switch d.Action {
		case closecmd.ActionClosed:
			_, _ = fmt.Fprintf(w, "closed %s (%s:%s)\n", d.Window.WindowName, d.Window.Session, d.Window.WindowIndex)
		case closecmd.ActionWouldClose:
			_, _ = fmt.Fprintf(w, "would close %s (%s:%s)\n", d.Window.WindowName, d.Window.Session, d.Window.WindowIndex)
		case closecmd.ActionSkippedBusy:
			_, _ = fmt.Fprintf(w, "skip %s (%s:%s): status=%s, will retry automatically once the session ends (or use --force now)\n", d.Window.WindowName, d.Window.Session, d.Window.WindowIndex, d.Window.Status)
		case closecmd.ActionSkippedBabysit:
			if babysit.IsRefusedStateReason(d.Reason) {
				// A refused state file never clears by itself, so promise no later close.
				_, _ = fmt.Fprintf(w, "skip %s (%s:%s): %s — use --force to close it now\n", d.Window.WindowName, d.Window.Session, d.Window.WindowIndex, d.Reason)
				continue
			}
			_, _ = fmt.Fprintf(w, "skip %s (%s:%s): %s — will close once CI passes (or use --force now)\n", d.Window.WindowName, d.Window.Session, d.Window.WindowIndex, d.Reason)
		}
	}
}
