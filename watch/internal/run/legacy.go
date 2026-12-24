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

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// LegacySupervisor is an armed babysit supervisor with a tmux launch target; the
// zero value is none. PR is the supervised pull request. Unreadable marks one
// inferred from a state file that could not be read.
type LegacySupervisor struct {
	PR         string
	Unreadable bool
}

// LegacySupervisorReader reads the armed supervisor that may launch work for
// number in repo: the supervised PR itself when byPR, else a PR closing that
// issue. The caller supplies it, so this package stays off babysit's state.
type LegacySupervisorReader func(repo string, number int, byPR bool) (LegacySupervisor, error)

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
	if entry, held := heldBy(snap, rr.key); held {
		return rr.legacyWorker(entry), true
	}

	ctx, cancel := context.WithTimeout(context.Background(), remoteAdmitTimeout)
	defer cancel()
	// A record that cannot be read is left to the lookup, which reports it
	// unknown and launches nothing.
	rec, claimed, err := refinerun.New(refinerun.Dir(), refinerun.Options{}).LegacyClaim(ctx, rr.key)
	if err == nil && claimed {
		return rr.legacyRecord(rec), true
	}

	claim, err := opts.DeclineLegacy(rr.key.Repo, rr.key.Issue, rr.key.Subject() == refinerun.SubjectPR)
	switch {
	// The error names the state directory, so it is not echoed: `babysit list`
	// shows it.
	case err != nil:
		return rr.refuse("the babysit state cannot be read",
			"run cenci babysit list, fix what it reports, then run this command again", refinerun.Record{}), true
	case claim.Unreadable:
		return rr.refuse("a babysit state file of this repository cannot be read",
			fmt.Sprintf("run cenci babysit list, confirm no supervisor is running for PR #%s, then fix or remove its state and run this command again", claim.PR), refinerun.Record{}), true
	case claim.PR != "":
		return rr.refuse("an armed babysit supervisor with a tmux target may launch work for this ticket",
			fmt.Sprintf("let PR #%s finish, or run cenci babysit stop %s, then run this command again", claim.PR, claim.PR), refinerun.Record{}), true
	}
	return RemoteResult{}, false
}

// refuse is an unknown result with a recovery line of its own.
func (r *remoteRun) refuse(reason, recovery string, rec refinerun.Record) RemoteResult {
	res := r.unknown(reason, rec)
	res.Recovery = &recovery
	return res
}

// legacyWorker is the refusal of an issue a tmux worker holds in the ledger. A
// reserved entry may not name its window yet.
func (r *remoteRun) legacyWorker(e capacity.Entry) RemoteResult {
	window := "its window"
	if e.Window != "" {
		window = fmt.Sprintf("its window %q", e.Window)
	}
	res := r.refuse("a legacy tmux worker still holds this ticket in the dispatch capacity ledger",
		"let the worker finish or close "+window+", run cenci dispatch --reconcile, then run this command again"+drainWithoutTmux, refinerun.Record{})
	res.Runner = RunnerWorker
	return res
}

// legacyRecord is the refusal of a tmux run record that is not proven over.
func (r *remoteRun) legacyRecord(rec refinerun.Record) RemoteResult {
	return r.refuse("a legacy tmux run record may still hold this ticket",
		fmt.Sprintf("let the run finish or close its tmux window %q, then run this command again", rec.Name)+drainWithoutTmux, rec)
}
