package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/closecmd"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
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

// currentRepo returns the `owner/name` of the checkout containing the working
// directory, resolved as `cenci run` keys its records. It is "" when there is
// confirmed to be no repository or GitHub origin, and with an error when the
// origin cannot be read; either way no Herdr run is stopped.
func currentRepo() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("the working directory cannot be read, so no Herdr run is stopped: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), repoResolveTimeout)
	defer cancel()
	id, github, err := ticketstate.ResolveLaunch(ctx, dir)
	switch {
	case errors.Is(err, ticketstate.ErrOriginUnreadable):
		msg := "the GitHub origin of this checkout cannot be read, so no Herdr run is stopped"
		if detail := ticketstate.FailureDetail(err); detail != "" {
			msg += ": " + detail
		}
		return "", errors.New(msg)
	case err != nil || !github:
		return "", nil
	}
	return id.Repo.Owner + "/" + id.Repo.Name, nil
}

// repoResolveTimeout bounds the git calls of currentRepo.
const repoResolveTimeout = 10 * time.Second

// runClose implements `cenci close <ticket-number|window-name> [--force]
// [--dry-run] [--socket PATH]`. It resolves the target against the daemon's
// live window registry (never re-derives a tmux target itself) and closes
// every matched window that isn't running/waiting for input, unless --force
// is given. Each closed window's process tree is killed first (#1253). It then
// stops the matching Herdr runs of the current repository that are finished
// (#1744). See internal/closecmd for the matching/kill/guard logic; this
// function only parses flags and renders the result. Exit 1 when the daemon
// cannot be read, a kill failed, the run store cannot be read or a real run
// leaves a Herdr run open.
func runClose(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "cenci close: usage: cenci close <ticket-number|window-name> [--force] [--dry-run] [--socket PATH]")
		os.Exit(2)
	}
	target := args[0]

	fs := flag.NewFlagSet("close", flag.ExitOnError)
	force := fs.Bool("force", false, "close even if the agent is busy, its status is unknown or babysit supervises it; a working agent is ended and loses its unsent work")
	dryRun := fs.Bool("dry-run", false, "print the planned decisions without closing anything")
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
	// Without a snapshot no run can be told busy, so nothing is stopped.
	if errors.Is(err, closecmd.ErrNoSnapshot) {
		fmt.Fprintf(os.Stderr, "cenci close: %v\n", err)
		os.Exit(1)
	}

	printCloseDecisions(os.Stdout, decisions)

	failed := false
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci close: %v\n", err)
		failed = true
	}

	// A failed window kill says nothing about the Herdr runs, so go on. An origin
	// that cannot be read leaves repo empty, which stops nothing and lists the
	// matching runs.
	repo, rerr := currentRepo()
	runs, err := closecmd.CloseRuns(context.Background(), closecmd.RunOpts{
		Target:       target,
		Repo:         repo,
		Force:        *force,
		DryRun:       *dryRun,
		SocketPath:   *socketPath,
		ReadSnapshot: dispatch.ReadSnapshot,
		Store:        refinerun.New(refinerun.Dir(), refinerun.Options{}),
		Babysit:      closecmd.BabysitHold(""),
		Timeout:      sandbox.GraceFromEnv() + sandbox.CloseKillMargin,
	})
	printRunDecisions(os.Stdout, *dryRun, runs)
	// With no matching run, the unreadable origin kept nothing from being closed.
	// It fails nothing by itself: a run it left open is counted below.
	if rerr != nil && len(runs) > 0 {
		fmt.Fprintf(os.Stderr, "cenci close: %v\n", rerr)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci close: %v\n", err)
		failed = true
	}
	if open := leftOpen(runs); open > 0 && !*dryRun {
		noun := "runs"
		if open == 1 {
			noun = "run"
		}
		fmt.Fprintf(os.Stderr, "cenci close: %d Herdr %s left open\n", open, noun)
		failed = true
	}
	if failed {
		os.Exit(1)
	}
}

// leftOpen counts the runs that were not closed.
func leftOpen(runs []closecmd.RunDecision) int {
	n := 0
	for _, d := range runs {
		if d.Outcome != refinerun.CloseClosed {
			n++
		}
	}
	return n
}

// printRunDecisions writes one line per Herdr run: the outcome, the run, the
// fixed reason and what a person can do about it. It carries no generation,
// launch ID, container or path.
func printRunDecisions(w io.Writer, dryRun bool, runs []closecmd.RunDecision) {
	for _, d := range runs {
		outcome := d.Outcome.String()
		if dryRun {
			outcome = "would be " + outcome
		}
		name := d.Name
		if name == "" {
			name = "unknown run"
		}
		if d.Address != "" {
			name += " (" + d.Address + ")"
		}
		_, _ = fmt.Fprintf(w, "%s %s: %s%s\n", outcome, name, d.Reason, runHint(d))
	}
}

// runHint is the end of a run's line. `cenci runs stop` is named for every run
// with a handle, followed by what it still waits for when it would refuse now. A
// kept shell's handle is named without that command, which refuses it, and only
// one running another process is said to be another run.
func runHint(d closecmd.RunDecision) string {
	switch {
	case d.Outcome == refinerun.CloseClosed:
		if d.Listed {
			return "; still listed, remove it with herdr-core rm " + d.Address
		}
		return ""
	case d.KeptShell:
		hint := " — no agent process was found and it may still be starting, so run this again; end it by hand only if it stays this way"
		if d.OtherProcess {
			hint = " — it is not the recorded run, so end it by hand"
		}
		if d.Handle != "" {
			hint += " (handle " + d.Handle + ")"
		}
		return hint
	case d.Handle == "":
		return " — cenci runs ls"
	}
	var waits []string
	if d.StoreUnreadable {
		waits = append(waits, "the unreadable record is repaired or removed")
	}
	// A reservation has no address.
	if d.Address == "" {
		waits = append(waits, "the run has a confirmed terminal")
	}
	hint := " — cenci runs stop " + d.Handle
	if len(waits) > 0 {
		hint += " once " + strings.Join(waits, " and ")
	}
	// A guard holds only a verified run of a readable store, so --force helps it.
	if d.Forceable {
		hint += ", or use --force"
	}
	return hint
}

// printCloseDecisions renders the outcome of `cenci close`. Zero matches is a
// legitimate no-op (e.g. a card that never had an agent, or whose window was
// already closed) and produces no output at all — lazyboards surfaces any
// stdout as a visible message, so a quiet no-op avoids reading like a
// spurious warning (#522). Both the zero-match and has-matches cases exit 0
// since cleanup running after a window is already gone is expected
// (idempotent).
func printCloseDecisions(w io.Writer, decisions []closecmd.Decision) {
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
