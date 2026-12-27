package babysit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// Branch writers on Herdr Core (#2046). A Core-armed supervisor starts
// ci-repair, merge-repair and babysit-review through `cenci run --reservation`
// on the endpoint recorded at arm time, and reads no pane: a worker is live for
// as long as its ledger entry is held, which the run evidence decides. The
// attention session (#2125) goes to the same endpoint, untracked.

// errCoreRunElsewhere is `cenci run` answering that another run holds the PR:
// nothing was launched and no other writer may start on this tick.
var errCoreRunElsewhere = errors.New("another run holds this PR on Herdr Core")

// reasonCoreRunElsewhere is the wait recorded for errCoreRunElsewhere.
const reasonCoreRunElsewhere = "another run holds this PR on Herdr Core; no new worker was started"

// noteRunElsewhere records a launch another run made unnecessary.
func noteRunElsewhere(s *State, workflow, detail string) {
	fmt.Printf("PR #%s: %s (%s)\n", s.PR, reasonCoreRunElsewhere, workflow)
	recordWait(s, reasonCoreRunElsewhere, detail, "")
}

// launchCore is launch() for a Core target. A nil permit is the attention session
// (launchCoreAttention). For a branch writer the ledger's launch mark is written
// before anything is spawned (without it nothing is run and the slot is given
// back), then `cenci run` decides what the slot becomes:
//
//   - never started: released;
//   - `launched`, exit 3, or no exit status (killed or timed out): the worker
//     started or may have, so the slot is confirmed and nil is returned;
//   - `active` or `starting`: released, errCoreRunElsewhere;
//   - anything else: the run evidence of this launch ID decides. A row, or
//     evidence that cannot be read, confirms the slot and returns nil; a
//     complete read with no row releases it and returns the failure.
func launchCore(s *State, workflow, arg string, permit *capacity.Permit) error {
	if permit == nil {
		return launchCoreAttention(s, workflow, arg)
	}
	args, err := coreRunArgs(s, workflow, arg, permit.HolderID)
	if err == nil {
		if markErr := capacityLedgerFn().MarkLaunch(*permit); markErr != nil {
			err = fmt.Errorf("launch %s: writing the launch mark: %w", workflow, markErr)
		}
	}
	if err != nil {
		settlePermit(s, workflow, permit, launchNotRun)
		return err
	}
	stdout, stderr, runErr := runCenci(coreRunEnv(s.LaunchEndpoint), os.Args[0], args...)
	var result struct {
		State    string `json:"state"`
		Recovery string `json:"recovery"` // an unknown run's only explanation
	}
	if json.Unmarshal([]byte(stdout), &result) != nil {
		result.State = ""
	}
	var exit *exec.ExitError
	windowSpawned := errors.As(runErr, &exit) && exit.ExitCode() == cenciRunExitWindowSpawned
	cause := "exit status 0"
	if runErr != nil {
		cause = sanitizeBounded(runErr.Error(), workerNoteMaxLen)
	}
	note := sanitizeBounded(strings.TrimSpace(result.Recovery+" "+strings.TrimSpace(stderr)), workerNoteMaxLen)
	switch {
	case errors.Is(runErr, errCenciNotStarted):
		settlePermit(s, workflow, permit, launchNotRun)
		return fmt.Errorf("launch %s: %w", workflow, runErr)
	case !endedWithExitStatus(runErr) || windowSpawned || result.State == "launched":
		settlePermit(s, workflow, permit, launchMayHaveStarted)
		if runErr != nil {
			fmt.Printf("PR #%s: warning: %s: cenci run ended with %s; counting the worker as started: %s\n", s.PR, workflow, cause, note)
		}
		return nil
	case result.State == "active" || result.State == "starting":
		settlePermit(s, workflow, permit, launchNotRun)
		return errCoreRunElsewhere
	}
	if settlePermit(s, workflow, permit, launchEvidenceDecides) {
		fmt.Printf("PR #%s: warning: %s: cenci run ended with %s; a run of this launch may exist, counting the worker as started: %s\n", s.PR, workflow, cause, note)
		return nil
	}
	// Printed whole: callers cut the error to detailMaxLen, short of the recovery's command.
	// The status takes the recovery alone: stderr may name host paths.
	recordWait(s, reasonWorkflowLaunchFailed+" (cenci run started no worker)", result.Recovery, "")
	fmt.Printf("PR #%s: warning: %s: cenci run started no worker: %s: %s\n", s.PR, workflow, cause, note)
	return fmt.Errorf("launch %s: cenci run started no worker: %s: %s", workflow, cause, note)
}

// launchCoreAttention starts the attention session of a hold (#2125). It takes no
// ledger entry and no run record, so the exit status of `cenci run` is the only
// evidence. Exit 0, exit 3 or no exit status (killed or timed out) means a
// terminal opened or may have, and nil is returned. A `cenci run` that never
// started, or ended with any other status, counts as having opened none. That
// includes a non-zero herdr-core exit, which a Core server killed mid-launch can
// also cause (docs/babysit.md, "Attention on Core").
func launchCoreAttention(s *State, workflow, arg string) error {
	args, err := coreRunArgs(s, workflow, arg, "")
	if err != nil {
		return err
	}
	_, stderr, runErr := runCenci(coreRunEnv(s.LaunchEndpoint), os.Args[0], args...)
	if runErr == nil {
		fmt.Printf("PR #%s: opened %s on Herdr Core\n", s.PR, workflow)
		return nil
	}
	if errors.Is(runErr, errCenciNotStarted) {
		return fmt.Errorf("launch %s: %w", workflow, runErr)
	}
	cause := sanitizeBounded(runErr.Error(), workerNoteMaxLen)
	note := sanitizeBounded(strings.TrimSpace(stderr), workerNoteMaxLen)
	var exit *exec.ExitError
	if !endedWithExitStatus(runErr) || errors.As(runErr, &exit) && exit.ExitCode() == cenciRunExitWindowSpawned {
		fmt.Printf("PR #%s: warning: %s: cenci run ended with %s; counting the session as opened: %s\n", s.PR, workflow, cause, note)
		return nil
	}
	return fmt.Errorf("launch %s: cenci run opened no session: %s: %s", workflow, cause, note)
}

// coreRunArgs is the `cenci run` command line of a Core worker. The ledger entry
// holder names gives a tracked run its launch ID and terminal name; an empty one
// is an untracked launch, which takes neither --reservation nor --json (`cenci
// run` refuses them there). `--unattended` stays last, as on tmux.
func coreRunArgs(s *State, workflow, arg, holder string) ([]string, error) {
	if s.LaunchEndpoint == "" {
		return nil, fmt.Errorf("launch %s: no Herdr Core endpoint was recorded at arm time", workflow)
	}
	agent, model, err := workerChoice(s, workflow)
	if err != nil {
		return nil, err
	}
	args := []string{"run", workflow, arg, "--agent", agent, "--backend", "herdr"}
	args = append(args, model...)
	if s.LaunchDir != "" {
		args = append(args, "--dir", s.LaunchDir)
	}
	args = append(args, "--repo", s.Repo)
	if holder != "" {
		args = append(args, "--reservation", holder, "--json")
	}
	return append(args, "--unattended"), nil
}

// coreRunEnv is the supervisor's environment with Core pinned to endpoint.
func coreRunEnv(endpoint string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "HC_SOCKET=") })
	return append(env, "HC_SOCKET="+endpoint)
}

// ledgerWorkers is the liveness of a target whose panes are not read: the PR's
// repair entries still held after the tick's reconcile, by kind, those a tmux
// arm left behind included. A ledger that cannot be read is an unknown writer.
func ledgerWorkers(held []capacity.Entry, known bool) workerLiveness {
	w := workerLiveness{unknown: !known}
	for _, e := range held {
		w.held = append(w.held, e.Kind)
	}
	return w
}

// coreRefusal asks Core's readiness on the recorded endpoint and reports a
// refusal, which is asked for only once per tick.
func coreRefusal(s *State) (herdr.CoreReadiness, bool) {
	if s.coreDown != nil {
		return *s.coreDown, true
	}
	r := coreReadiness(context.Background(), s.LaunchEndpoint)
	if r.Allows {
		return r, false
	}
	s.coreDown = &r
	return r, true
}
