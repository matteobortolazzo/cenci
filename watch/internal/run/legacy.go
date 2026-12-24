package run

// The legacy check of `cenci run` (#1802). A Herdr Core launch is declined while
// a tmux worker, a tmux run record or an armed tmux supervisor may still hold the
// ticket. It only reads: nothing is changed, migrated, retargeted or deleted.
// #1748 removes tmux and, with it, this check.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// LegacySupervisor is babysit's claim on a launch; the zero value is none. PR is
// the supervised pull request of an armed supervisor with a tmux launch target,
// or, with Worker, of a repair worker that may be working on the issue.
// Unreadable marks a claim inferred from a state file that could not be read, and
// CustomDir a state outside the default directory.
type LegacySupervisor struct {
	PR                            string
	Unreadable, Worker, CustomDir bool
}

// LegacySupervisorReader reads what may launch or be doing work for number in
// repo: the supervised PR itself when byPR, else a PR closing that issue.
// repairPRs are the PRs whose repair worker is in the capacity ledger. The caller
// supplies it, so this package stays off babysit's state.
type LegacySupervisorReader func(repo string, number int, byPR bool, repairPRs ...int) (LegacySupervisor, error)

// errTmuxMissing is the refusal of an explicit tmux launch on a host without
// tmux.
var errTmuxMissing = errors.New("the tmux backend was selected but tmux is not on PATH; drop --backend tmux, --session and --tmux-socket to launch on Herdr Core")

// drainWithoutTmux ends a recovery line whose other steps need tmux.
const drainWithoutTmux = `; if tmux is gone, follow "Draining legacy tmux runs" in the cenci-watch README`

// checkTmuxInstalled refuses a tmux launch that cannot run at all.
func checkTmuxInstalled() error {
	if _, err := exec.LookPath("tmux"); err != nil {
		return errTmuxMissing
	}
	return nil
}

// ledgerRecovery is the recovery line of an unreadable capacity ledger, which no
// retry repairs.
const ledgerRecovery = `run cenci dispatch status for the cause, follow the manual recovery under "Shared worker limit and the admission ledger" in the cenci-watch README, then run this command again`

// LegacyRuns counts the unfinished legacy tmux work of repo (#1745): its tmux run
// records that may still be live plus its entries in the capacity ledger, where
// every dispatched worker is until #1681, Herdr Core entries excepted. It only
// reads and runs no tmux command. Either source being unreadable is an error,
// never a lower count.
func LegacyRuns(ctx context.Context, repo string) (int, error) {
	count, err := refinerun.New(refinerun.Dir(), refinerun.Options{}).LegacyRuns(ctx, repo)
	if err != nil {
		return 0, fmt.Errorf("read the tmux run records: %w", err)
	}
	snap, err := capacity.NewLedger(capacity.Dir(), capacity.Options{}).Peek()
	if err != nil {
		return 0, fmt.Errorf("read the capacity ledger: %w", err)
	}
	for _, e := range snap.Entries {
		if !e.Core() && strings.EqualFold(e.Repo, repo) {
			count++
		}
	}
	return count, nil
}

// declineLegacy checks the tracked run id of a Herdr launch against the dispatch
// ledger, then its run record, then babysit's supervisors. refused is true when
// res is the launch's whole outcome: state unknown with a fixed reason and a
// recovery line, and nothing may be launched.
func declineLegacy(opts Opts, id remoteIdentity, name string) (res RemoteResult, refused bool) {
	rr := &remoteRun{opts: opts, id: id, key: id.key(), backend: refinerun.BackendHerdr, name: name, previous: PreviousNone}

	snap, err := rr.ledger().Peek()
	if err != nil {
		return rr.refuse(ledgerUnreadableReason, ledgerRecovery, refinerun.Record{}), true
	}
	// A Core entry of this number, the caller's own reservation included, is no tmux
	// work: the launch's admission judges it.
	tmuxWork := capacity.Snapshot{Entries: slices.DeleteFunc(slices.Clone(snap.Entries), capacity.Entry.Core)}
	if entry, held := heldBy(tmuxWork, rr.key); held {
		return rr.legacyWorker(entry, "a legacy tmux worker still holds this ticket in the dispatch capacity ledger", "the worker"), true
	}
	// A repair worker holds its PR's number, not the issues the PR closes, and
	// outlives a stopped supervisor: babysit's states say which issues those are.
	byPR := rr.key.Subject() == refinerun.SubjectPR
	var repairs []int
	for _, e := range snap.Entries {
		if !byPR && e.Kind.Repair() && strings.EqualFold(e.Repo, rr.key.Repo) {
			repairs = append(repairs, e.Ticket)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), remoteAdmitTimeout)
	defer cancel()
	// A record that cannot be read is left to the lookup, which reports it
	// unknown and launches nothing.
	rec, claimed, err := refinerun.New(refinerun.Dir(), refinerun.Options{}).LegacyClaim(ctx, rr.key)
	if err == nil && claimed {
		return rr.legacyRecord(rec), true
	}

	claim, err := opts.DeclineLegacy(rr.key.Repo, rr.key.Issue, byPR, repairs...)
	stateDir := ""
	if claim.CustomDir {
		stateDir = " --state-dir <the directory it was armed with>"
	}
	switch {
	// The error names the state directory, so it is not echoed.
	case err != nil:
		return rr.refuse("the babysit state cannot be read",
			"run cenci babysit list, fix what it reports, check that the babysit state directories (the default one, its state-dirs records and any --state-dir) can be read, then run this command again", refinerun.Record{}), true
	case claim.Worker:
		pr, _ := strconv.Atoi(claim.PR)
		entry, _ := heldBy(snap, refinerun.Key{Repo: rr.key.Repo, Issue: pr})
		if entry.Core() {
			return rr.coreRepairWorker(entry, claim.PR), true
		}
		return rr.legacyWorker(entry, "a legacy tmux repair worker that may be working on this issue is still in the dispatch capacity ledger", "the repair worker of PR #"+claim.PR), true
	case claim.Unreadable:
		return rr.refuse("a babysit state file of this repository cannot be read",
			fmt.Sprintf("run cenci babysit list%s, confirm no supervisor is running for PR #%s, then fix or remove its state and run this command again", stateDir, claim.PR), refinerun.Record{}), true
	case claim.PR != "":
		return rr.refuse("an armed babysit supervisor with a tmux target may launch work for this ticket",
			fmt.Sprintf("let PR #%s finish, or run cenci babysit stop %s%s; a repair worker it already started keeps holding the ticket after the stop, so let that one finish or close its window and run cenci dispatch --reconcile; then run this command again", claim.PR, claim.PR, stateDir), refinerun.Record{}), true
	}
	return RemoteResult{}, false
}

// refuse is an unknown result with a recovery line of its own.
func (r *remoteRun) refuse(reason, recovery string, rec refinerun.Record) RemoteResult {
	res := r.unknown(reason, rec)
	res.Recovery = &recovery
	return res
}

// legacyWorker is the refusal of an issue a tmux worker, named who, holds in the
// ledger. A reserved entry may not name its window yet.
func (r *remoteRun) legacyWorker(e capacity.Entry, reason, who string) RemoteResult {
	window := "its window"
	if e.Window != "" {
		window = fmt.Sprintf("its window %q", e.Window)
	}
	res := r.refuse(reason,
		"let "+who+" finish or close "+window+", run cenci dispatch --reconcile, then run this command again"+drainWithoutTmux, refinerun.Record{})
	res.Runner = RunnerWorker
	return res
}

// coreRepairWorker is the refusal of an issue that the Core repair worker of pull
// request pr may be working on.
func (r *remoteRun) coreRepairWorker(e capacity.Entry, pr string) RemoteResult {
	res := r.refuse("a repair worker on Herdr Core that may be working on this issue is still in the dispatch capacity ledger",
		fmt.Sprintf("let the repair worker of PR #%s finish or close its terminal %q, run cenci dispatch --reconcile, then run this command again", pr, e.Window), refinerun.Record{})
	res.Runner = RunnerWorker
	return res
}

// legacyRecord is the refusal of a tmux run record that is not proven over.
func (r *remoteRun) legacyRecord(rec refinerun.Record) RemoteResult {
	return r.refuse("a legacy tmux run record may still hold this ticket",
		fmt.Sprintf("let the run finish or close its tmux window %q, then run this command again", rec.Name)+drainWithoutTmux, rec)
}
