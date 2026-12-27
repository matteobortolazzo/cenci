package babysit

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// armSocketPath is a test seam over ipc.DefaultEventSocketPath (#1094),
// mirroring the package's existing command/execGh/startSupervisor seam
// style (restorable via t.Cleanup). No new --event-socket flag: #966
// decided no new CLI flags on babysit.
var armSocketPath = ipc.DefaultEventSocketPath

// forwardedArmedFmt is the human line for a forwarded arm. It stays here, the
// client's source of truth for outcome strings, which flow's
// babysit-host-supervisor-contract test reads.
const forwardedArmedFmt = "Babysitting PR #%d: request forwarded, the supervisor now runs on the host.\n"

// sendArmRequest is a test seam over ipc.SendArmRequest, like armSocketPath.
var sendArmRequest = ipc.SendArmRequest

// forwardedLaunch is the sandbox launch identity a forwarded request carries
// (#1135, #1835): the pane the client runs in, the tmux server socket that pane
// lives on and the launch's own ID. The daemon binds the request to the pane's
// host-written @cenci-launch-id (or, with no pane, to an active refine-run record
// for the launch ID); it never trusts these values beyond that comparison.
type forwardedLaunch struct {
	pane     string
	socket   string
	launchID string
}

// forwardedIdentity reads the identity every forwarded request (arm, stop and
// status) sends, from one place so the three kinds can never bind to different
// launches. TMUX_PANE is the pane; the sandbox launcher exports the host
// server's socket as CENCI_TMUX_SOCKET (the daemon validates it on receipt,
// #1431) and this launch's ID per exec as CENCI_LAUNCH_ID (#1252). An unset
// variable reads as empty.
func forwardedIdentity() forwardedLaunch {
	return forwardedLaunch{
		pane:     os.Getenv("TMUX_PANE"),
		socket:   os.Getenv("CENCI_TMUX_SOCKET"),
		launchID: os.Getenv(sandbox.LaunchIDEnvName),
	}
}

// armOnHost sends an arm request for o (with repo already resolved) to the
// host daemon over the event socket and maps the reply onto the user-visible
// outcomes (#1094, #1786):
//
//   - confirmed: nil error and a stdout message that the supervisor now runs on
//     the host. Only a confirmed outcome prints it.
//   - duplicate: an error starting "supervisor already running for PR #".
//   - not armed: a dial failure (ipc.ErrArmUndelivered, nothing was ever
//     written) or a daemon refusal -- a non-nil error; a refusal's reason is
//     relayed verbatim, never re-derived or re-worded.
//   - arm status unknown: a pending reply, a bare ack from a daemon that predates
//     the outcome, every other transport failure (write failure, clean EOF with
//     no response, read-deadline timeout, unparseable response) and any reply
//     that contradicts itself -- textually distinct from "not armed", naming the
//     `cenci babysit status` command that reads the record. It never says to
//     re-arm: whether a supervisor exists is for the record to answer.
func armOnHost(o Options, repo string) error {
	res, err := forwardArm(o, repo)
	if err == nil {
		announce(res)
	}
	return err
}

// forwardArm is armOnHost with its outcome as an ArmResult (#1739, where
// "forwarded"). The reply is mapped with a closed set: confirmed and duplicate
// need ok true; pending needs ok false; a nack (ok false) with outcome refused or
// none is refused with the daemon's reason verbatim; a bare ack (ok true, no
// outcome: an old daemon) is pending; a request that was never delivered is
// refused; no usable reply is unknown; and any other combination is unknown, so
// nothing the daemon says that is not exactly the contract is ever read as a
// success. The generation is the reply's. The error is what armOnHost returns.
func forwardArm(o Options, repo string) (ArmResult, error) {
	res := ArmResult{PR: prNumber(o.PR), Repo: repo, Where: WhereForwarded}
	id := forwardedIdentity()
	req := ipc.ArmRequest{
		PR:         o.PR,
		Repo:       repo,
		Agent:      o.Agent,
		Interval:   o.Interval,
		TmuxPane:   id.pane,
		TmuxSocket: id.socket,
		LaunchID:   id.launchID,
	}

	resp, err := sendArmRequest(armSocketPath(), req)
	if err != nil {
		if errors.Is(err, ipc.ErrArmUndelivered) {
			res.Outcome, res.Reason = OutcomeRefused, "no cenci daemon reachable on the host event socket"
			return res, fmt.Errorf("not armed: no cenci daemon reachable on the host event socket: %w", err)
		}
		// Every other failure, whatever its class, is unknown: the request may have
		// been read and acted on.
		res.Outcome, res.Reason = OutcomeUnknown, "no response from the host daemon before the deadline"
		return res, fmt.Errorf("arm status unknown: %s; check with `cenci babysit status %s`: %w", res.Reason, o.PR, err)
	}
	if resp.Generation > 0 {
		res.Generation = resp.Generation
	}

	switch {
	case resp.OK && resp.Outcome == OutcomeConfirmed:
		res.Outcome = OutcomeConfirmed
		return res, nil
	case resp.OK && resp.Outcome == OutcomeDuplicate:
		res.Outcome = OutcomeDuplicate
		return res, fmt.Errorf("supervisor already running for PR #%s on the host", o.PR)
	case !resp.OK && (resp.Outcome == "" || resp.Outcome == OutcomeRefused):
		reason := resp.Reason
		if reason == "" {
			reason = "the host daemon refused the request without a reason"
		}
		res.Outcome, res.Reason = OutcomeRefused, reason
		return res, fmt.Errorf("not armed: %s", reason)
	case !resp.OK && resp.Outcome == OutcomePending:
		reason := resp.Reason
		if reason == "" {
			reason = "the supervisor has not confirmed ownership yet"
		}
		return unsettledArm(res, o.PR, OutcomePending, reason)
	case resp.OK && resp.Outcome == "":
		return unsettledArm(res, o.PR, OutcomePending, "the host daemon accepted the request without reporting a supervisor")
	}
	// A reply that contradicts the contract (ok with a refusal or a pending
	// outcome, a nack that says confirmed, an outcome nobody defined) claims
	// nothing, and carries no generation either.
	res.Generation = 0
	return unsettledArm(res, o.PR, OutcomeUnknown, "the host daemon's reply was not understood")
}

// stopOnHost forwards a stop for (repo, pr) to the host daemon and maps the
// transport outcome onto three user-visible outcomes (#1390), mirroring
// armOnHost:
//
//   - stopped: nil error and the host-stop line on stdout.
//   - not stopped: a dial failure (nothing was written) or a daemon nack --
//     the reason is relayed verbatim -- with the host command to run.
//   - stop status unknown: every other transport failure, including a clean
//     EOF with no reply (a daemon that predates the kind) and the response
//     deadline; the supervisor may or may not have been stopped, so the host
//     command is printed. Re-running it is safe.
func stopOnHost(repo, pr string) error {
	hostCmd := "cenci babysit stop " + pr
	id := forwardedIdentity()
	resp, err := ipc.SendBabysitStop(armSocketPath(), ipc.BabysitStopRequest{
		PR: pr, Repo: repo, TmuxPane: id.pane, TmuxSocket: id.socket, LaunchID: id.launchID,
	})
	if err != nil {
		if errors.Is(err, ipc.ErrArmUndelivered) {
			return fmt.Errorf("not stopped: no cenci daemon reachable on the host event socket; run `%s` from a host tmux pane: %w", hostCmd, err)
		}
		return fmt.Errorf("stop status unknown: no response from the host daemon before the deadline; verify or stop from a host tmux pane: %s: %w", hostCmd, err)
	}
	if !resp.OK {
		return fmt.Errorf("not stopped: %s; run `%s` from a host tmux pane", resp.Reason, hostCmd)
	}
	fmt.Printf("Stopped babysitting PR #%s on the host.\n", pr)
	return nil
}

// statusOnHost forwards a status read for (repo, pr) to the host daemon and
// prints the reply as the same one JSON line the host command prints (#1390).
// Every failure -- an unreachable daemon, a nack, no reply, an ack without a
// status object -- is an error naming the host command. The daemon relays a hold's
// reason but never its detail (a host path), so the stderr hold line is the bare
// reason (#1711); jsonOnly leaves it out.
func statusOnHost(repo, pr string, jsonOnly bool) error {
	hostCmd := "cenci babysit status " + pr
	id := forwardedIdentity()
	resp, err := ipc.SendBabysitStatus(armSocketPath(), ipc.BabysitStatusRequest{
		PR: pr, Repo: repo, TmuxPane: id.pane, TmuxSocket: id.socket, LaunchID: id.launchID,
	})
	if err != nil {
		if errors.Is(err, ipc.ErrArmUndelivered) {
			return fmt.Errorf("status unavailable: no cenci daemon reachable on the host event socket; run `%s` from a host tmux pane: %w", hostCmd, err)
		}
		return fmt.Errorf("status unavailable: no response from the host daemon before the deadline; run `%s` from a host tmux pane: %w", hostCmd, err)
	}
	if !resp.OK {
		return fmt.Errorf("status unavailable: %s; run `%s` from a host tmux pane", resp.Reason, hostCmd)
	}
	if resp.Status == nil {
		return fmt.Errorf("status unavailable: the host daemon returned no status; run `%s` from a host tmux pane", hostCmd)
	}
	return printStatus(*resp.Status, jsonOnly)
}

// Arm is the structured host arm behind `cenci babysit <pr> --json` (#1739): the
// same path Run takes for an arm, reported as an ArmResult instead of prose. A
// determined outcome other than confirmed also comes with the human error text
// Run prints; an error with no outcome (a gh failure, say) is reported as refused.
// It never runs a supervisor: --once and the supervisor child are Run's.
func Arm(o Options) (ArmResult, error) {
	if o.Once || os.Getenv("CENCI_BABYSIT_SUPERVISOR") != "" {
		res := ArmResult{Outcome: OutcomeRefused, PR: prNumber(o.PR), Where: WhereHost, Reason: "arming is not available for --once or inside a supervisor"}
		return res, errors.New(res.Reason)
	}
	res, err := run(o)
	if err != nil && res.Outcome == "" {
		res = ArmResult{Outcome: OutcomeRefused, PR: prNumber(o.PR), Where: WhereHost, Reason: err.Error()}
	}
	return res, err
}

// startClaimed starts a supervisor for a recovery claim already written at gen
// (#1848): the host arm, run for the explicit repo with the request step skipped, so
// the child confirms exactly gen and nothing runs `gh repo view`. It is host-only and
// spawns only while the record is still the requested one at gen; anything else is
// refused with no write and no spawn. A start that then fails (the process cannot
// start, the child exits unconfirmed, the wait runs out) leaves the record pending,
// never refused or stopped, so a later claim can start again. The caller records
// the attempt in the recovery budget before calling, and gives it back when the
// result's spawned is false: nothing ran. exe is the binary the supervisor runs as
// (the caller resolved it with resolveSupervisorExe before claiming anything);
// empty keeps os.Args[0].
func startClaimed(o Options, repo string, gen int64, exe string) (ArmResult, error) {
	res := ArmResult{PR: prNumber(o.PR), Repo: repo, Generation: gen, Where: WhereHost}
	if o.Once || os.Getenv("CENCI_BABYSIT_SUPERVISOR") != "" || os.Getenv("CENCI_SANDBOX") == "1" {
		return refusedArm(res, reasonRecoveryHostOnly)
	}
	dir, err := stateDir(o.StateDir)
	if err != nil {
		return refusedArm(res, reasonRecordUnknown)
	}
	rec, exists, err := openSupervision(dir).read(repo, o.PR)
	if err != nil {
		return refusedArm(res, reasonRecordUnknown)
	}
	if !exists || rec.Generation != gen || rec.State != supRequested {
		return refusedArm(res, reasonClaimMovedOn)
	}
	started, err := runWith(o, armStart{repo: repo, claimed: gen, exe: exe})
	if err != nil && started.Outcome == "" {
		started, _ = refusedArm(res, reasonNotStarted)
	}
	return started, err
}

// announce prints the human line for an arm that is known to watch the PR: only a
// confirmed outcome prints one, the supervisor's own for a host arm and the
// forwarded line for a request the daemon confirmed. Pending, unknown, refused and
// duplicate print nothing here; their text is the error the arm returned.
func announce(res ArmResult) {
	if res.Outcome != OutcomeConfirmed {
		return
	}
	if res.Where == WhereForwarded {
		fmt.Printf(forwardedArmedFmt, res.PR)
		return
	}
	fmt.Printf("Babysitting PR #%d in the background (pid %d). Supervisor log: %s\n", res.PR, res.ownerPID, res.logPath)
}

// handoffEnv reads the generation and repo the arming parent handed this detached
// supervisor (#1739). ok is false for a supervisor started without them (a manual
// run, --once): it runs as before and writes no record. Only one of the two, or a
// malformed value, is an error: the supervisor never runs on a half handoff.
func handoffEnv(o Options) (gen int64, ok bool, err error) {
	g, r := os.Getenv(envGeneration), os.Getenv(envRepo)
	if o.Once || os.Getenv("CENCI_BABYSIT_SUPERVISOR") == "" || (g == "" && r == "") {
		return 0, false, nil
	}
	gen, perr := strconv.ParseInt(g, 10, 64)
	if perr != nil || gen < 1 || !repoKeyPattern.MatchString(r) {
		return 0, false, errors.New("invalid supervision handoff in the supervisor environment")
	}
	return gen, true, nil
}

// refusedArm reports a refusal. reason is stored and may reach a sandbox, so it is
// fixed and path-free.
func refusedArm(res ArmResult, reason string) (ArmResult, error) {
	res.Outcome, res.Reason = OutcomeRefused, reason
	return res, fmt.Errorf("not armed: %s", reason)
}

// armFailed ends a fresh arm that failed before a supervisor started: the record
// is refused, or left pending for a recovery start, with a fixed reason so it never
// reads as an arm in flight, and err is returned as it always was. A refusal that
// cannot be written leaves the record requested, which expires with its requester.
func armFailed(res ArmResult, sup *supervisionStore, repo, pr string, err error, reason string) (ArmResult, error) {
	_ = endFailedArm(res, sup, repo, pr, reason)
	res.Outcome, res.Reason = OutcomeRefused, reason
	return res, err
}

// endFailedArm records a failed arm in its record: refused with reason. A recovery
// start (#1848) is never refused: its record is marked pending, which the next claim
// supersedes once its child is gone, so the persisted attempt budget, not the
// record, bounds how often recovery starts again.
func endFailedArm(res ArmResult, sup *supervisionStore, repo, pr, reason string) error {
	if res.recovery {
		return sup.markPending(repo, pr, res.Generation)
	}
	return sup.refuse(repo, pr, res.Generation, reason)
}

// unsettledArm reports an arm that is not known to watch the PR (pending or
// unknown) as the human error Run prints.
func unsettledArm(res ArmResult, pr, outcome, reason string) (ArmResult, error) {
	res.Outcome, res.Reason = outcome, reason
	return res, fmt.Errorf("arm status unknown: %s; check with `cenci babysit status %s`", reason, pr)
}

// settleArm waits for the child's confirmation and maps the wait onto an outcome:
// the child exiting unconfirmed is a refusal, a wait that ran out is pending, and a
// record that cannot be read is unknown. A transition lost to the child's own
// confirmation is re-read and reported as confirmed.
func settleArm(res ArmResult, sup *supervisionStore, repo, pr string, cmd *exec.Cmd) (ArmResult, error) {
	gen := res.Generation
	switch awaitConfirmation(sup, repo, pr, gen, cmd) {
	case waitChildExited:
		if endFailedArm(res, sup, repo, pr, reasonChildExited) == nil {
			return refusedArm(res, reasonChildExited)
		}
	case waitTimeout:
		if sup.markPending(repo, pr, gen) == nil {
			return unsettledArm(res, pr, OutcomePending, reasonUnconfirmed)
		}
	}
	rec, exists, err := sup.read(repo, pr)
	if err == nil && exists && rec.Generation == gen {
		switch {
		case rec.State == supStopped && rec.Owner.PID <= 0:
			// Stopped with no owner: the stop beat the child's confirmation, so
			// nothing ever supervised the PR. The record is already terminal.
			return refusedArm(res, reasonStoppedBeforeConfirm)
		case rec.State == supStopped || liveOwner(rec):
			res.Outcome, res.ownerPID = OutcomeConfirmed, rec.Owner.PID
			return res, nil
		case rec.State == supConfirmed:
			// Confirmed, but the recorded owner is gone or its pid belongs to another
			// process now: nothing is known to watch the PR.
			return unsettledArm(res, pr, OutcomeUnknown, reasonOwnerNotLive)
		}
	}
	return unsettledArm(res, pr, OutcomeUnknown, reasonRecordUnknown)
}

// run is Run's body. The arming branch reports its ArmResult (every non-confirmed
// outcome with the human error text); the supervisor paths return the zero one.
func run(o Options) (ArmResult, error) { return runWith(o, armStart{}) }

// runTarget is what prepareRun hands the steps after it: the options with the
// interval clamped, the repository and the supervision handoff. An arm also
// carries the launch target it resolved.
type runTarget struct {
	o       Options
	repo    string
	gen     int64
	handoff bool
	target  launchTarget
}

// prepareRun refuses a disabled agent or a non-numeric PR, clamps the interval and
// resolves the repository and the handoff, before anything is read or written.
func prepareRun(o Options, start armStart) (runTarget, error) {
	if reason := sandbox.AgentDisabledReason(o.Agent); reason != "" {
		return runTarget{}, fmt.Errorf("%s", reason)
	}
	if o.Interval < time.Minute {
		o.Interval = time.Minute
	}
	if o.Interval > time.Hour {
		o.Interval = time.Hour
	}
	if _, err := strconv.Atoi(o.PR); err != nil {
		return runTarget{}, fmt.Errorf("PR must be a number")
	}
	// A detached supervisor started with its generation and repo (#1739) skips the
	// gh lookup: it confirms its record before any gh call.
	gen, handoff, err := handoffEnv(o)
	if err != nil {
		return runTarget{}, err
	}
	repo := os.Getenv(envRepo)
	switch {
	case start.repo != "":
		repo = start.repo
	case !handoff:
		if repo, err = repository(); err != nil {
			return runTarget{}, err
		}
	}
	return runTarget{o: o, repo: repo, gen: gen, handoff: handoff}, nil
}

// takeForwardedArmEnv reads and unsets what the daemon set for the arming child of
// a forwarded arm: both names, on every path, so nothing started from here inherits
// them. With honor, a marked child takes its generation and repository from them
// (#2023, #2111); the returned reason refuses one whose marker or repository is
// unusable, the marker checked first, and it never falls back to a host arm or to
// a lookup. Without a marker, or without honor, they are ignored.
func takeForwardedArmEnv(start armStart, honor bool) (armStart, string) {
	marker, marked := os.LookupEnv(envArmGeneration)
	repo := os.Getenv(envArmRepo)
	_ = os.Unsetenv(envArmGeneration)
	_ = os.Unsetenv(envArmRepo)
	if !marked || !honor {
		return start, ""
	}
	gen, err := strconv.ParseInt(marker, 10, 64)
	if err != nil || gen < 1 {
		return start, reasonBadArmMarker
	}
	if !repoKeyPattern.MatchString(repo) {
		return start, reasonBadArmRepo
	}
	start.armed, start.repo = gen, repo
	return start, ""
}

// runWith is run with an explicit repository and, for recovery, an already-claimed
// generation. The zero armStart is run.
func runWith(o Options, start armStart) (ArmResult, error) {
	// Forward to the host daemon over the event socket instead of spawning a
	// local supervisor (#1094): CENCI_SANDBOX=1 marks a container-side
	// invocation, CENCI_BABYSIT_SUPERVISOR is only ever set on the detached
	// supervisor child itself (never the container's outer invocation), and
	// --once never forwards -- unchanged in and out of the container.
	arming := !o.Once && os.Getenv("CENCI_BABYSIT_SUPERVISOR") == ""
	sandboxed := os.Getenv("CENCI_SANDBOX") == "1"
	// Before any subprocess: a marked child's repository is never looked up, and a
	// refusal writes nothing. A recovery start and a sandbox ignore the marker.
	start, refusal := takeForwardedArmEnv(start, arming && !sandboxed && start.claimed == 0)
	if refusal != "" {
		return refusedArm(ArmResult{PR: prNumber(o.PR), Where: WhereHost}, refusal)
	}
	t, err := prepareRun(o, start)
	if err != nil {
		return ArmResult{}, err
	}
	o, repo := t.o, t.repo
	if arming && sandboxed {
		return forwardArm(o, repo)
	}
	if arming {
		// #1682: resolved before anything is written, so a refusal changes nothing.
		if t.target, err = resolveLaunchTarget(o); err != nil {
			return ArmResult{}, err
		}
	}
	dir, err := stateDir(o.StateDir)
	if err != nil {
		return ArmResult{}, err
	}
	// Before anything launches: `cenci run` must be able to find this state (#1802).
	if err := recordStateDir(dir); err != nil {
		return ArmResult{}, fmt.Errorf("record the babysit state directory: %w", err)
	}
	path := statePath(dir, repo, o.PR)
	lockPath := path + ".lock"
	if arming {
		res, sup, done, err := claimArm(t, start, dir, lockPath)
		if done {
			return res, err
		}
		res, cmd, done, err := spawnArm(t, start, dir, path, res, sup)
		if done {
			return res, err
		}
		return settleArm(res, sup, repo, o.PR, cmd)
	}
	return supervise(t, dir, path, lockPath)
}

// claimArm takes the supervision record for an arm: the request or adoption, its
// verdict and the stale-lock check. It returns true with the final result when the
// arm ends here, and otherwise the claimed result and the record store.
func claimArm(t runTarget, start armStart, dir, lockPath string) (ArmResult, *supervisionStore, bool, error) {
	o, repo := t.o, t.repo
	if err := os.MkdirAll(dir, 0700); err != nil {
		return ArmResult{}, nil, true, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return ArmResult{}, nil, true, err
	}
	// #1739: the supervision record decides who may start a supervisor. A live
	// confirmed owner is a duplicate and an arm in flight is pending, both
	// writing nothing; an unreadable record refuses the arm untouched. Only
	// then is a lock looked at, and a lock alone is never an owner.
	sup := openSupervision(dir)
	res := ArmResult{PR: prNumber(o.PR), Repo: repo, Where: WhereHost, recovery: start.claimed > 0}
	self := selfProc()
	// The record the daemon wrote for a forwarded arm is adopted here only when
	// the daemon is this process's parent and the record names this process as
	// the child the daemon started (#1786, #1888); a shell-run arm cannot adopt.
	// The daemon records its child right after the start, so a first read can
	// still see the parent's record with no child: it is read again every
	// supervisionPoll for at most adoptionChildWait. A record that names
	// another child, or one that is not the parent's launch-origin record, is
	// in flight at once and never waited on.
	// A recovery claim (#1848) already wrote its requested record at the claimed
	// generation, so it asks for nothing and adopts nothing.
	verdict, rec := verdictFresh, supervisionRecord{Generation: start.claimed}
	var err error
	if start.claimed == 0 {
		sup.armed = start.armed
		parent, origin := supervisionParent(), originOf(os.Getenv(sandbox.LaunchIDEnvName), self)
		verdict, rec, err = sup.requestAdopting(repo, o.PR, origin, self, parent)
		for deadline := time.Now().Add(adoptionChildWait); err == nil && verdict == verdictInFlight && awaitingDaemonChild(rec, parent); {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			time.Sleep(min(supervisionPoll, remaining))
			verdict, rec, err = sup.requestAdopting(repo, o.PR, origin, self, parent)
		}
	}
	if err != nil {
		res, err = refusedArm(res, err.Error())
		return res, sup, true, err
	}
	res.Generation = rec.Generation
	switch verdict {
	case verdictDuplicate:
		res.Outcome, res.ownerPID = OutcomeDuplicate, rec.Owner.PID
		return res, sup, true, fmt.Errorf("supervisor already running for PR #%s (%d)", o.PR, rec.Owner.PID)
	case verdictInFlight:
		res, err = unsettledArm(res, o.PR, OutcomePending, reasonArmInFlight)
		return res, sup, true, err
	case verdictStopped:
		res, err = refusedArm(res, reasonStoppedBeforeConfirm)
		return res, sup, true, err
	}
	if err := clearStaleLock(lockPath, o.PR); err != nil {
		if errors.Is(err, ErrSupervisorUnverified) {
			reason := fmt.Sprintf("supervisor already running for PR #%s with no confirmed supervision record; run `cenci babysit stop %s`, then arm again", o.PR, o.PR)
			_ = endFailedArm(res, sup, repo, o.PR, reason)
			res, err = refusedArm(res, reason)
			return res, sup, true, err
		}
		res, err = armFailed(res, sup, repo, o.PR, err, reasonLockUncleared)
		return res, sup, true, err
	}
	return res, sup, false, nil
}

// writeArmingState publishes the "arming" state before the supervisor is forked: the
// launch target, the PR's closing issues and the grant pin, with a failed gh read
// non-fatal. It returns whether a state file already existed, the state it wrote and
// the first refusal.
func writeArmingState(o Options, repo, path string, target launchTarget) (bool, State, error) {
	// Resolve the PR's closing issues and publish the close guard's
	// join key *before* forking the child (#924 D3): `cenci babysit`
	// returns as soon as it has detached its child, so the child's own
	// eager save (below) gives Phase 9 no happens-before edge. A failed
	// gh pr view here is non-fatal (AC 9) -- arming must still succeed
	// even when gh/the network is unavailable; the child's own first
	// tick will retry the same read.
	var pr prView
	ghErr := ghJSON(&pr, "pr", "view", o.PR, "--repo", repo, "--json", prViewFields)
	_, statErr := os.Stat(path)
	preexisting := statErr == nil
	// #1472: strict. An unreadable or undecodable state is never mistaken for an
	// empty one (the old fail-open load started from empty PendingKeys and
	// overwrote the file): arming refuses, names the path, leaves the file
	// byte-identical and starts no supervisor. `cenci babysit stop` removes the
	// file, which is the documented recovery.
	s, err := readStrictForRun(path)
	if err != nil {
		return preexisting, s, err
	}
	// A stopped state (and one an earlier supervisor cleared) records no agent:
	// any agent may adopt it, keeping its feedback bookkeeping.
	if s.Repo != "" && (s.Repo != repo || (s.Agent != "" && s.Agent != o.Agent)) {
		return preexisting, s, errors.New("existing supervisor state belongs to different repository or agent")
	}
	// Before the "arming" overwrite below, which would hide the old
	// needs-input status the derivation keys on.
	deriveLegacyCIPause(&s)
	// #1682: a Core re-arm ends launches on a tmux target, so say how to move back.
	if target.backend == refinerun.BackendHerdr && !stoppedFeedbackOnly(s) && usableTmuxTarget(&s) {
		back := "cenci babysit reset " + o.PR + " --session <name>"
		if s.LaunchSocket != "" {
			back += " --tmux-socket <path>"
		}
		fmt.Fprintf(os.Stderr, "cenci babysit: PR #%s moves to Herdr Core from %s; to move back, run %s\n", o.PR, describeTarget(s.LaunchSession, s.LaunchSocket), back)
	}
	s.PR = o.PR
	s.SchemaVersion = stateSchemaVersion
	s.Repo = repo
	s.Agent = o.Agent
	s.LocalModeSupport = false
	s.WakeSupport = false
	s.WaitReasonSupport = false
	s.Status = "arming"
	s.PID, s.PIDStart = 0, ""
	// #1682: the child reads the Core endpoint from here, and a Core arm is told
	// apart from a tmux claim before the child ever runs.
	target.record(&s)
	if ghErr == nil {
		s.ClosingIssues = nil
		for _, i := range pr.ClosingIssuesReferences {
			s.ClosingIssues = append(s.ClosingIssues, i.Number)
		}
		// #870: pin the automerge grant inputs before the save below, so the
		// state file carries the pin before the supervisor ever starts. An
		// existing pin (a re-arm) is never replaced.
		pinGrantIfAbsent(&s, pr)
		// Never downgrade an already-recorded verdict on a re-arm
		// (Decision, AC 12/13) -- only fill it in when nothing has
		// published one yet.
		if s.CIStatus == "" {
			s.CIStatus = ciStatusUnknown
		}
		// The settle clock must be maintained whenever the verdict being
		// published is ciStatusUnknown, whether freshly set above or
		// inherited as-is from the loaded state (#924 Q&A 16) -- a re-arm
		// over a state whose CIStatus was already "unknown" from a prior
		// episode still needs its clock restarted against the fresh
		// HeadRefOID just read, or a stale/already-elapsed clock would
		// carry forward untouched and BlocksClose would fail open
		// immediately after arming.
		if s.CIStatus == ciStatusUnknown {
			noteChecksUnknown(&s, pr.HeadRefOID)
		}
	} else {
		// Best-effort only (AC 9): the arm must still proceed even when
		// gh/the network is unavailable, but a silent failure here would
		// leave ClosingIssues/CIStatus unpublished until the detached
		// child's own first tick succeeds -- with zero operator-visible
		// signal in the exact window #924 exists to close (mirrors
		// resolveLaunchTarget's own best-effort stderr convention).
		fmt.Fprintf(os.Stderr, "cenci babysit: could not resolve closing issues yet (%v); the guard will pick them up on the first tick\n", ghErr)
	}
	s.UpdatedAt = time.Now().UTC()
	if err := save(path, s); err != nil {
		return preexisting, s, err
	}
	return preexisting, s, nil
}

// spawnArm writes the arming state, opens the supervisor log and starts the detached
// supervisor. It returns true with the final result when the arm ends here, and
// otherwise the result and the started command for settleArm.
func spawnArm(t runTarget, start armStart, dir, path string, res ArmResult, sup *supervisionStore) (ArmResult, *exec.Cmd, bool, error) {
	o, repo := t.o, t.repo
	preexisting, _, err := writeArmingState(o, repo, path, t.target)
	if err != nil {
		res, err = armFailed(res, sup, repo, o.PR, err, reasonStateRefused)
		return res, nil, true, err
	}
	lp := logPath(dir, repo, o.PR)
	logFile, err := openSupervisorLog(lp)
	if err != nil {
		res, err = armFailed(res, sup, repo, o.PR, fmt.Errorf("open supervisor log %s: %w", lp, err), reasonNotStarted)
		return res, nil, true, err
	}
	// The supervisor re-resolves its launch target from this argv. The backend is
	// always named (#1682), since the child inherits the parent's TMUX_PANE, and
	// the Core endpoint is never passed: the child reads it from the state.
	argv := []string{"babysit", o.PR, "--agent", o.Agent, "--interval", o.Interval.String(), "--state-dir", dir, "--backend", t.target.backend}
	if t.target.backend == refinerun.BackendTmux {
		argv = append(argv, "--session", t.target.session)
	}
	argv = append(argv, "--dir", t.target.dir)
	// The socket the session was found on rides along when one is known (#1431);
	// with none the child records no socket.
	if t.target.socket != "" {
		argv = append(argv, "--tmux-socket", t.target.socket)
	}
	cmd := exec.Command(cmp.Or(start.exe, os.Args[0]), argv...)
	// Every spawn is scrubbed (#1934): the inherited launch IDs and handoff values
	// never reach the child, which gets only the handoff appended here.
	cmd.Env = append(ScrubSupervisorEnv(os.Environ()), "CENCI_BABYSIT_SUPERVISOR=1", envGeneration+"="+strconv.FormatInt(res.Generation, 10), envRepo+"="+repo)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := startSupervisor(cmd); err != nil {
		_ = logFile.Close()
		if !preexisting {
			// Only a state file the parent itself created fresh is
			// removed on failure -- a pre-existing supervisor state
			// must never be wiped out by a failed re-arm (#924). The
			// `preexisting` stat, however, was taken before this
			// parent's own save/Start ran, so a concurrent `cenci
			// babysit` for the same PR can race in between: re-load the
			// file now and only remove it if it still looks like this
			// parent's own untouched arming write (Status "arming", PID
			// 0, same repo/PR) -- if some other arm's child has already
			// taken it over (e.g. a nonzero PID), leave it alone rather
			// than clobbering a supervisor that now owns it.
			if reloaded := load(path); reloaded.Status == "arming" && reloaded.PID == 0 && reloaded.Repo == repo && reloaded.PR == o.PR {
				_ = os.Remove(path)
			}
		}
		res, err = armFailed(res, sup, repo, o.PR, fmt.Errorf("start supervisor: %w", err), reasonNotStarted)
		return res, nil, true, err
	}
	// The parent's own fd is no longer needed once the child inherits it
	// across Start(); the child keeps writing to the same underlying file
	// via its own inherited descriptor.
	_ = logFile.Close()
	res.spawned = true
	if cmd.Process != nil {
		if err := sup.spawned(repo, o.PR, res.Generation, procOf(cmd.Process.Pid)); err != nil {
			fmt.Fprintf(os.Stderr, "cenci babysit: PR #%s: could not record the supervisor process: %v\n", o.PR, err)
		}
	}
	res.logPath = lp
	return res, cmd, false, nil
}

// supervise is the detached supervisor, or --once: it owns the PR's lock for the
// whole step, confirms its supervision record, then polls until the PR is over.
func supervise(t runTarget, dir, path, lockPath string) (ArmResult, error) {
	o, repo, gen, handoff := t.o, t.repo, t.gen, t.handoff
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if os.IsExist(err) {
			return ArmResult{}, fmt.Errorf("supervisor already owns PR #%s; stop it before using --once", o.PR)
		}
		return ArmResult{}, err
	}
	_, _ = fmt.Fprintf(lock, "%d\n", os.Getpid())
	_ = lock.Close()
	defer func() {
		_ = os.Remove(lockPath)
	}()
	// #1739: the detached child confirms its record as soon as it holds the lock,
	// before any gh call. A rejected confirmation (a stale generation, a refused or
	// stopped record, an unreadable one) ends it without supervising; the deferred
	// lock removal above runs.
	var sup *supervisionStore
	owner := selfProc()
	if handoff {
		sup = openSupervision(dir)
		if err := sup.confirm(repo, o.PR, gen, owner); err != nil {
			return ArmResult{}, fmt.Errorf("supervision handoff rejected: %w", err)
		}
	}
	s, err := readStrictForRun(path)
	if err != nil {
		return ArmResult{}, err
	}
	if s.Repo != "" && (s.Repo != repo || (s.Agent != "" && s.Agent != o.Agent)) {
		return ArmResult{}, errors.New("existing supervisor state belongs to different repository or agent")
	}
	// Before the startup status write below, which would hide the old
	// needs-input status the derivation keys on.
	deriveLegacyCIPause(&s)
	s.PR = o.PR
	s.SchemaVersion = stateSchemaVersion
	s.LocalModeSupport = true
	s.WakeSupport = true
	s.WaitReasonSupport = true
	s.Repo = repo
	s.Agent = o.Agent
	s.IntervalSeconds = int64(o.Interval.Seconds())
	if s.CurrentDelaySeconds == 0 {
		s.CurrentDelaySeconds = s.IntervalSeconds
	}
	// #1712: the host's backoff ceiling and PR probe interval, read once per
	// supervisor (a changed key takes effect on re-arm), with one log line per
	// fallback. A check that was scheduled by an earlier supervisor is not this
	// one's: the first tick runs now, and --once never schedules one.
	settings, settingsLines := loadHostSettings(o.Interval)
	for _, line := range settingsLines {
		fmt.Fprintf(os.Stderr, "babysit: PR #%s: %s\n", o.PR, line)
	}
	s.NextCheckAt, s.ProbeIntervalSeconds = time.Time{}, 0
	waits := &waiter{pr: o.PR, repo: repo, statePath: path, probe: settings.probe}
	s.PID, s.PIDStart = os.Getpid(), owner.Start
	if owner.Start == "" {
		fmt.Fprintf(os.Stderr, "babysit: PR #%s: own start time could not be read; pidStart not recorded\n", o.PR)
	}
	// A restarted supervisor over a CI-paused state stays needs-input until its
	// first tick, rather than briefly reading as running (#1456). So does one
	// over a recorded head-move hold (#1539), or an unsupported or exhausted
	// branch update (#1475), which only `cenci babysit reset` clears. A recorded
	// launch-target hold (#1711) also keeps it, until the first tick re-checks the
	// target.
	s.Status = "running"
	if s.CIRepairPaused || s.HeadMoveHold != nil || branchUpdateHeld(&s) || s.HoldReason != "" {
		s.Status = "needs-input"
	}
	// #1713: the wait recorded by an earlier supervisor is not this one's; a
	// restarted needs-input supervisor shows its cause before its first tick.
	clearWait(&s)
	recordNeedsInput(&s)
	s.RepoRoot = localRepoRoot()
	// #1682: a Core arm hands its endpoint to the child through the state.
	if o.CoreEndpoint == "" && s.LaunchBackend == refinerun.BackendHerdr {
		o.CoreEndpoint = s.LaunchEndpoint
	}
	target, err := resolveLaunchTarget(o)
	if err != nil {
		return ArmResult{}, err
	}
	target.record(&s)
	// Fill in a blocking verdict + settle clock only when nothing has
	// published one yet (#924 AC 13): a re-arm over an existing state file
	// (e.g. one the detaching parent already wrote, or a prior episode's
	// verdict) must never be downgraded, but a truly fresh state (no parent,
	// e.g. `--once`) needs *some* verdict recorded before the first tick, or
	// this eager save (below) publishes ClosingIssues with no CIStatus to
	// pair it with, and BlocksClose's closesIssue match finds an empty
	// verdict that (pre-#924) allowed the close outright.
	if s.CIStatus == "" {
		s.CIStatus = ciStatusUnknown
		noteChecksUnknown(&s, "")
	}
	// Persist once *before* the first poll: `cenci close` reads this file to
	// decide whether a supervisor still owns the ticket, and without an eager
	// save there is an arm-to-first-poll window (a full interval wide) in
	// which the supervisor is live but invisible to the guard (#787).
	s.UpdatedAt = time.Now().UTC()
	if err := save(path, s); err != nil {
		return ArmResult{}, err
	}
	// #1475: the branch update persists its attempt through this before the call,
	// so a supervisor that dies mid-call restarts to find the pair already tried.
	checkpoint := func() error {
		s.UpdatedAt = time.Now().UTC()
		return save(path, s)
	}
	for {
		// #1712 P32: a wake marker is served by the tick about to run.
		consumeWakeMarker(path)
		terminal, delay, err := tickWithSettings(&s, checkpoint, settings)
		s.UpdatedAt = time.Now().UTC()
		if err != nil {
			held := s.HoldReason != ""
			if held && errors.Is(err, errLaunchTargetGone) {
				// Held for a missing launch target (#1711) and failing because of it:
				// the supervisor stays needs-input and re-checks at the armed
				// interval, with no backoff, so it resumes within one interval of the
				// target returning.
				s.Status = "needs-input"
				s.CurrentDelaySeconds = s.IntervalSeconds
			} else {
				// Any other failure backs off, held or not: a gh outage on a held
				// supervisor must not poll at the armed interval. A held one keeps
				// its needs-input status and its hold.
				s.Status = "retrying"
				if held {
					s.Status = "needs-input"
				}
				s.CurrentDelaySeconds *= 2
				if s.CurrentDelaySeconds < 60 {
					s.CurrentDelaySeconds = 60
				}
				capDelay(&s, settings.ceiling)
			}
			// #1713: a held supervisor (needs-input) keeps its cause over the
			// failure's own record; any other status keeps the failing site's, and a
			// failure at a site that records none still names its status.
			recordNeedsInput(&s)
			recordFailedTick(&s)
			wait := time.Duration(s.CurrentDelaySeconds) * time.Second
			if !o.Once {
				recordNextCheck(&s, wait, settings)
			}
			if saveErr := save(path, s); saveErr != nil && held {
				// The hold and the launch-target switch live in this state file: a
				// failed write loses them on a restart, so it is never silent.
				fmt.Fprintf(os.Stderr, "babysit: PR #%s: could not persist state: %v\n", s.PR, saveErr)
			}
			if o.Once {
				s.PID, s.PIDStart = 0, ""
				return ArmResult{}, err
			}
			waits.waitForNextTick(wait)
			continue
		}
		if terminal {
			_ = os.Remove(path)
			// The PR is over: the owning child ends its own supervision record
			// (owner and generation checked); it stays, so generations only grow.
			if sup != nil {
				if err := sup.stop(repo, o.PR, gen, &owner); err != nil {
					fmt.Fprintf(os.Stderr, "babysit: PR #%s: the supervision record was not marked stopped: %v\n", o.PR, err)
				}
			}
			return ArmResult{}, nil
		}
		if !o.Once {
			recordNextCheck(&s, delay, settings)
		}
		if err := save(path, s); err != nil {
			return ArmResult{}, err
		}
		if o.Once {
			return ArmResult{}, nil
		}
		waits.waitForNextTick(delay)
	}
}
